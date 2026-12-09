package hub

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A browser tab shows a page as its environment sees it: in an SSH or
// Docker environment localhost is that machine's. The hub serves each page
// origin (scheme, host and port) a tab opens on a loopback port of its own,
// and forwards every connection through the environment's backend, which
// dials the address there (backend /api/dial). A port of its own gives the
// page an origin of its own, so its absolute paths and WebSockets work as on
// the real address.
//
// Cookies don't keep to a port (RFC 6265 §8.5): the browser sends every
// proxy all of 127.0.0.1's cookies. So each proxy renames the cookies its
// site sets with a prefix of its own, sends the site only the cookies with
// that prefix, without it, and the agent does the same for document.cookie.
// The prefix comes from the environment's id and the real origin, so a
// login outlives the proxy's port and a rename of the environment. And a page of another proxy can't write to
// this one: a request from another origin that changes something (not a
// GET or HEAD, or a WebSocket) is refused.
//
// Every request to a proxy needs its key, a cookie of its own (keyName)
// that only the window gets: any program on this machine can reach the
// port, a container (host.docker.internal) among them, and through it the
// environment's own localhost. The hub hands the window an entry address
// with a one-time key (enter) for the page, the proxy trades that for the
// cookie, HttpOnly, and sends the browser on to the page. The cookie goes to
// every port of 127.0.0.1 like the rest, so it is named after the proxy's
// port. No proxied site gets it, since a proxy sends a site only its own
// cookies, and no backend does, since the hub sends a backend no cookies
// (newEnv). But the browser also sends it to any other server on
// 127.0.0.1 that a page happens to request, a container's published port
// among them; a host per proxy would end that, and break the sites' logins
// (a web view blocks third-party cookies).

//go:embed web/page-agent.js
var pageAgent []byte

// agentPath is where a page's proxy serves the agent, which reports the
// page's address to the window and takes back, forward and reload from it.
const agentPath = "/__claude-mux/agent.js"

// enterPath is where the window enters a page proxy (enter).
const enterPath = "/__claude-mux/enter"

// enterFor is how long an entry address holds: the frame loads it at once,
// the default browser (Open in browser) within seconds.
const enterFor = 2 * time.Minute

// cookiePlaceholder is where page-agent.js gets its proxy's cookie prefix.
const cookiePlaceholder = "__CLAUDE_MUX_COOKIE_PREFIX__"

// versionPlaceholder is where page-agent.js gets the app's version, which
// a page reads as window.claudeMux.version: a JSON string in its place.
const versionPlaceholder = `"__CLAUDE_MUX_VERSION__"`

// proxyErrorHeader marks the proxy's own error page (startPage's
// ErrorHandler), so the page's retry (retryJS) can tell it from the site's
// answer.
const proxyErrorHeader = "X-Claude-Mux-Proxy-Error"

// retryJS is the proxy's error page trying its address again: it asks for
// it every 2, 4, 8… up to 30 seconds and reloads once the site answers. It
// asks in the background rather than reloading the page each time, so a
// tab whose site is down doesn't count as a page that loaded again
// (app.js's fresh) on every try, only once its page is there.
const retryJS = `<script>(()=>{let wait=2000;const again=()=>setTimeout(async()=>{` +
	`try{const r=await fetch(location.href,{cache:"no-store",credentials:"same-origin"});` +
	`if(!r.headers.has("` + proxyErrorHeader + `")){location.reload();return}}catch{}` +
	`wait=Math.min(wait*2,30000);again()},wait);again()})()</script>`

// pageIdle is how long a page proxy that no tab is at stays after its last
// request: a tab just opened may not be in its backend's state yet, and a
// page reloaded after a redirect to another origin is at that origin's.
const pageIdle = 10 * time.Minute

// page is one page origin of one environment, served on a loopback port.
type page struct {
	env     *Env
	target  *url.URL // scheme and host of the real address
	ln      net.Listener
	srv     *http.Server
	origin  string   // http://127.0.0.1:<port>
	origins []string // the origins its own pages send: origin, and by the name localhost
	cookies string   // the prefix of its cookies in the browser
	agent   []byte   // page-agent.js with that prefix
	key     string   // the value of its key cookie, a secret of its own
	keyName string   // the key cookie's name: cmux-key-<port>

	// conns are its connections to the site, through the backend (dial).
	conns *http.Transport

	// dialing is held while the proxy dials its site for the first time;
	// pinned is the IP and port that dial reached, which every later
	// connection dials (dial).
	dialing sync.Mutex
	pinned  string

	mu      sync.Mutex
	busy    int                  // requests in progress, a WebSocket among them
	last    time.Time            // when the last one ended
	entries map[string]time.Time // the one-time keys of entry addresses, and until when they hold
}

// pages are the page proxies the hub runs, by environment and origin, and
// the ones a hard reload replaced (open), which tabs may still be at.
type pages struct {
	version string // the app's, without the v: what pages read (window.claudeMux.version)

	mu      sync.Mutex
	all     map[string]*page
	retired []*page
}

// pageKey names an environment's origin among the page proxies.
func pageKey(e *Env, u *url.URL) string { return fmt.Sprintf("%p %s://%s", e, u.Scheme, u.Host) }

// open is the page proxy for an environment's address, started the first
// time a tab opens that origin (and stopped when no tab is at it any more,
// closeUnused); it answers the entry address that leads to the proxy's
// address for the real one (same path, query and fragment).
//
// fresh (a hard reload) starts a new proxy for the origin in place of the
// one there is: a new port is a new origin to the browser, so the page and
// everything it loads miss the browser's cache, which keeps answers by
// their whole address. The site's cookies carry on (startPage), the
// origin's storage (localStorage, service workers) doesn't. Tabs still on
// the old proxy keep it while they use it: it stops after idle without a
// request (closeUnused), and they come to the new one when they open the
// address again.
func (ps *pages) open(e *Env, raw string, fresh bool) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%q isn't a web address", raw)
	}
	key := pageKey(e, u)
	ps.mu.Lock()
	defer ps.mu.Unlock()
	p := ps.all[key]
	if p == nil || fresh {
		started, err := startPage(e, &url.URL{Scheme: u.Scheme, Host: u.Host}, ps.version)
		if err != nil {
			return "", err
		}
		if p != nil {
			ps.retired = append(ps.retired, p)
		}
		if ps.all == nil {
			ps.all = map[string]*page{}
		}
		ps.all[key], p = started, started
	}
	return p.entry(u), nil
}

// entry is an address that leads a browser to u on the proxy, with a
// one-time key that sets the proxy's key cookie (enter). The fragment stays
// on the entry address: a browser carries it over the redirect.
func (p *page) entry(u *url.URL) string {
	k := rand.Text()
	now := time.Now()
	p.mu.Lock()
	for old, until := range p.entries {
		if now.After(until) {
			delete(p.entries, old)
		}
	}
	p.entries[k] = now.Add(enterFor)
	p.mu.Unlock()
	addr := p.origin + enterPath + "?key=" + k + "&to=" + url.QueryEscape(u.RequestURI())
	if u.Fragment != "" {
		addr += "#" + u.EscapedFragment()
	}
	return addr
}

// enter takes an entry address's one-time key, once, and answers with the
// proxy's key cookie and a redirect to the page it leads to.
func (p *page) enter(w http.ResponseWriter, r *http.Request) {
	k := r.URL.Query().Get("key")
	p.mu.Lock()
	until, ok := p.entries[k]
	delete(p.entries, k)
	p.mu.Unlock()
	if !ok || time.Now().After(until) {
		http.Error(w, "forbidden: an entry address works once; open the page from claude-mux again", http.StatusForbidden)
		return
	}
	// Only a path on this proxy: "//host" and "/\host" are other hosts to a browser.
	to := r.URL.Query().Get("to")
	if !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") || strings.HasPrefix(to, "/\\") {
		to = "/"
	}
	http.SetCookie(w, &http.Cookie{Name: p.keyName, Value: p.key, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusSeeOther)
}

// hasKey says whether a request carries the proxy's key cookie.
func (p *page) hasKey(r *http.Request) bool {
	c, err := r.Cookie(p.keyName)
	return err == nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(p.key)) == 1
}

// closeUnused stops the page proxies that no tab is at any more: their
// key isn't in used (pageKey), and they have served nothing for idle. A
// replaced proxy stops after idle whether or not a tab is at its origin:
// the tabs there go to the new one.
func (ps *pages) closeUnused(used map[string]bool, idle time.Duration) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	for k, p := range ps.all {
		if !used[k] && p.idleFor() >= idle {
			p.close()
			delete(ps.all, k)
		}
	}
	ps.retired = slices.DeleteFunc(ps.retired, func(p *page) bool {
		if p.idleFor() < idle {
			return false
		}
		p.close()
		return true
	})
}

// close stops the page proxies of an environment, or every one for nil.
func (ps *pages) close(e *Env) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	for k, p := range ps.all {
		if e == nil || p.env == e {
			p.close()
			delete(ps.all, k)
		}
	}
	ps.retired = slices.DeleteFunc(ps.retired, func(p *page) bool {
		if e != nil && p.env != e {
			return false
		}
		p.close()
		return true
	})
}

// close stops the proxy, with its connections to the site.
func (p *page) close() {
	_ = p.srv.Close()
	p.conns.CloseIdleConnections()
}

// idleFor is how long the proxy has served nothing: 0 while it serves.
func (p *page) idleFor() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.busy > 0 {
		return 0
	}
	return time.Since(p.last)
}

// serving counts a request in progress: +1 as it starts, -1 as it ends.
func (p *page) serving(n int) {
	p.mu.Lock()
	p.busy += n
	p.last = time.Now()
	p.mu.Unlock()
}

// closeUnusedPages stops, every minute until done is closed, the page
// proxies that no tab needs any more (pages.closeUnused).
func (h *Hub) closeUnusedPages(done <-chan struct{}) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			h.pages.closeUnused(h.pagesInUse(), pageIdle)
		}
	}
}

// pagesInUse are the keys (pageKey) of the origins the environments' tabs
// are at, as their backends last told.
func (h *Hub) pagesInUse() map[string]bool {
	used := map[string]bool{}
	for _, e := range h.list() {
		var st struct {
			Sessions []struct {
				URL string `json:"url"`
			} `json:"sessions"`
		}
		_ = json.Unmarshal(e.View().Backend, &st) // none before the backend's first state
		for _, s := range st.Sessions {
			if u, err := url.Parse(s.URL); err == nil && u.Host != "" {
				used[pageKey(e, u)] = true
			}
		}
	}
	return used
}

// agentFor is page-agent.js for a proxy: its cookie prefix and the app's
// version in place of their placeholders.
func agentFor(cookies, version string) []byte {
	v, _ := json.Marshal(version) // a string always marshals
	agent := bytes.Replace(pageAgent, []byte(cookiePlaceholder), []byte(cookies), 1)
	return bytes.Replace(agent, []byte(versionPlaceholder), v, 1)
}

func startPage(e *Env, target *url.URL, version string) (*page, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	sum := sha256.Sum256([]byte(e.Config().ID + " " + target.Scheme + "://" + target.Host))
	p := &page{env: e, target: target, ln: ln, origin: "http://" + ln.Addr().String(),
		cookies: "cmx" + hex.EncodeToString(sum[:4]) + "~", last: time.Now(),
		key: rand.Text(), keyName: "cmux-key-" + port, entries: map[string]time.Time{}}
	p.origins = []string{p.origin, "http://localhost:" + port}
	p.conns = &http.Transport{
		DialContext:         func(ctx context.Context, _, addr string) (net.Conn, error) { return p.dial(ctx, addr) },
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   false,
	}
	p.agent = agentFor(p.cookies, version)
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = target.Host            // a dev server checks it (Vite's allowedHosts)
			r.Out.Header.Del("Accept-Encoding") // plain HTML, to add the agent to
			r.Out.Header.Del("Cookie")
			if c := siteCookies(r.In.Header.Values("Cookie"), p.cookies); c != "" {
				r.Out.Header.Set("Cookie", c)
			}
			if slices.Contains(p.origins, r.In.Header.Get("Origin")) {
				r.Out.Header.Set("Origin", target.Scheme+"://"+target.Host)
			}
			if rest, ok := cutOrigin(r.In.Header.Get("Referer"), p.origin); ok {
				r.Out.Header.Set("Referer", target.Scheme+"://"+target.Host+rest)
			}
		},
		Transport:      p.conns,
		ModifyResponse: p.modify,
		// The error shows in the tab's frame, which is white like a page
		// with no colours of its own: dark text, the light theme's
		// (style.css), as app.js's own error page in the frame.
		//
		// A page that couldn't be opened tries again by itself (retryJS):
		// a browser tab's page runs in the background from the window's
		// start, often before its site is up (a bot's panel), and nobody
		// would reload it.
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set(proxyErrorHeader, "1")
			w.WriteHeader(http.StatusBadGateway)
			retry, again := "", ""
			if r.Method == http.MethodGet {
				retry, again = retryJS, "<p>Trying again…</p>"
			}
			_, _ = fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><script src="%s"></script>`+
				`<body style="font:14px system-ui;margin:0;padding:32px;color:#626A7A;background:#FFFFFF">`+
				`<p style="color:#1D2129">Can't open %s from %s.</p><p>%s</p>%s%s`, agentPath,
				htmlEscape(target.Host), htmlEscape(e.Config().Name), htmlEscape(err.Error()), again, retry)
		},
		FlushInterval: -1,
	}
	p.srv = &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only this port's own address: another name for it (DNS
		// rebinding) would let a web site read the page.
		if r.Host != ln.Addr().String() && r.Host != "localhost:"+port {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if !p.sameOrigin(r) {
			http.Error(w, "forbidden: a request from another origin", http.StatusForbidden)
			return
		}
		if r.URL.Path == enterPath {
			p.enter(w, r)
			return
		}
		if !p.hasKey(r) {
			http.Error(w, "forbidden: this page opens from a browser tab in claude-mux", http.StatusForbidden)
			return
		}
		if r.URL.Path == agentPath {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(p.agent)
			return
		}
		p.serving(1)
		defer p.serving(-1)
		proxy.ServeHTTP(w, r)
	})}
	go func() {
		if err := p.srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "page %s: %v\n", target, err)
		}
	}()
	return p, nil
}

// dial connects to the site the way the first connection did: the backend
// resolves the site's name once, and every later connection goes to the IP
// that first one reached. Otherwise a site could answer once, point its name
// at 127.0.0.1 or another address inside the environment (DNS rebinding),
// and read what is there with its pages' same-origin requests. https is
// still checked against the name: the transport takes the TLS server name
// from the request's host, not from the address dialled. A new proxy, after
// 10 idle minutes, resolves the name again.
func (p *page) dial(ctx context.Context, addr string) (net.Conn, error) {
	p.dialing.Lock()
	if pinned := p.pinned; pinned != "" {
		p.dialing.Unlock()
		conn, _, err := p.env.dial(ctx, pinned)
		return conn, err
	}
	defer p.dialing.Unlock()
	conn, dialed, err := p.env.dial(ctx, addr)
	if err == nil {
		p.pinned = dialed
	}
	return conn, err
}

// sameOrigin says whether a request may go to the site: a read (GET or
// HEAD), or a write or a WebSocket that the proxy's own pages send. Every
// proxy is 127.0.0.1, one site to the browser, so SameSite doesn't stop
// another proxy's page from posting here with this one's cookies.
func (p *page) sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" || slices.Contains(p.origins, o) {
		return true
	}
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Header.Get("Upgrade") == ""
}

// modify lets the window show the answer: no frame bans (the tab is a
// frame), redirects to the real address come back to the proxy, cookies
// get the proxy's prefix, and HTML gets the agent.
func (p *page) modify(res *http.Response) error {
	h := res.Header
	h.Del("X-Frame-Options")
	h.Del("Content-Security-Policy") // frame-ancestors, and it would block the agent
	h.Del("Content-Security-Policy-Report-Only")
	if rest, ok := cutOrigin(h.Get("Location"), p.target.Scheme+"://"+p.target.Host); ok {
		h.Set("Location", p.origin+rest)
	}
	if cookies := h.Values("Set-Cookie"); len(cookies) > 0 {
		h.Del("Set-Cookie")
		for _, c := range cookies {
			h.Add("Set-Cookie", p.cookies+strings.TrimLeft(localCookie(c), " \t"))
		}
	}
	if !strings.HasPrefix(h.Get("Content-Type"), "text/html") || h.Get("Content-Encoding") != "" || !hasBody(res) {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	_ = res.Body.Close()
	if err != nil {
		return err
	}
	body = withAgent(body)
	res.Body = io.NopCloser(bytes.NewReader(body))
	res.ContentLength = int64(len(body))
	h.Set("Content-Length", strconv.Itoa(len(body)))
	return nil
}

// cutOrigin is what follows origin in addr (a path, a query, a fragment, or
// nothing), and whether addr is on origin at all: http://localhost:3000 is
// not on http://localhost:300, nor https://example.com.cdn.net on
// https://example.com.
func cutOrigin(addr, origin string) (string, bool) {
	rest, ok := strings.CutPrefix(addr, origin)
	if !ok || (rest != "" && !strings.ContainsAny(rest[:1], "/?#")) {
		return "", false
	}
	return rest, true
}

// hasBody says whether an answer has a body to add the agent to: not one
// to HEAD, nor a 1xx, 204 or 304.
func hasBody(res *http.Response) bool {
	if res.Request != nil && res.Request.Method == http.MethodHead {
		return false
	}
	c := res.StatusCode
	return c >= 200 && c != http.StatusNoContent && c != http.StatusNotModified
}

// withAgent puts the agent's script first in an HTML page's head.
func withAgent(body []byte) []byte {
	tag := []byte(`<script src="` + agentPath + `"></script>`)
	insert := func(at int) []byte { return append(append(append([]byte{}, body[:at]...), tag...), body[at:]...) }
	// ASCII only: bytes.ToLower changes the length of non-UTF-8 text
	// (windows-1251 pages), and the offsets below go back into body.
	lower := make([]byte, len(body))
	for i, c := range body {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		lower[i] = c
	}
	// Only before the page's first script: "<head" inside one (a "<header"
	// in a template) would put the agent's </script> in it and end it there.
	if s := bytes.Index(lower, []byte("<script")); s >= 0 {
		lower = lower[:s]
	}
	for i := 0; ; {
		k := bytes.Index(lower[i:], []byte("<head"))
		if k < 0 {
			break
		}
		i += k + len("<head")
		if i < len(lower) && bytes.IndexByte([]byte("> \t\n\r\f/"), lower[i]) >= 0 {
			if j := bytes.IndexByte(lower[i:], '>'); j >= 0 {
				return insert(i + j + 1)
			}
		}
	}
	// No head tag (it is optional): after the doctype, or the page would
	// fall into quirks mode.
	if t := bytes.TrimLeft(bytes.TrimPrefix(lower, []byte("\xef\xbb\xbf")), " \t\r\n\f"); bytes.HasPrefix(t, []byte("<!doctype")) {
		if j := bytes.IndexByte(t, '>'); j >= 0 {
			return insert(len(lower) - len(t) + j + 1)
		}
	}
	return append(tag, body...)
}

// localCookie drops what keeps a cookie from the proxy's address: a Domain
// (the real host's) and, on http, Secure, with SameSite=None, which needs
// it.
func localCookie(c string) string {
	parts := strings.Split(c, ";")
	out := parts[:1]
	for _, a := range parts[1:] {
		k, v, _ := strings.Cut(a, "=")
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "domain" || k == "secure" || (k == "samesite" && strings.EqualFold(strings.TrimSpace(v), "none")) {
			continue
		}
		out = append(out, a)
	}
	return strings.Join(out, ";")
}

// siteCookies are the cookies of a request's Cookie headers that carry
// prefix, the proxy's, without it: the ones its site set.
func siteCookies(headers []string, prefix string) string {
	var out []string
	for _, h := range headers {
		for c := range strings.SplitSeq(h, ";") {
			if c, ok := strings.CutPrefix(strings.TrimSpace(c), prefix); ok {
				out = append(out, c)
			}
		}
	}
	return strings.Join(out, "; ")
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

// dial opens a TCP connection to addr as the environment sees it, through
// its backend: a stream of the pipe that, after the backend's 101, carries
// the connection's bytes. It answers the IP and port the backend connected
// to as well.
func (e *Env) dial(ctx context.Context, addr string) (net.Conn, string, error) {
	conn, err := e.open()
	if err != nil {
		return nil, "", err
	}
	if d, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(d)
	}
	req := "GET /api/dial?addr=" + url.QueryEscape(addr) + " HTTP/1.1\r\nHost: backend\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		_ = conn.Close()
		return nil, "", err
	}
	r := bufio.NewReader(conn)
	res, err := http.ReadResponse(r, nil)
	if err != nil {
		_ = conn.Close()
		return nil, "", err
	}
	if res.StatusCode != http.StatusSwitchingProtocols {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		_ = res.Body.Close()
		_ = conn.Close()
		return nil, "", fmt.Errorf("%s: %s", addr, backendError(msg, res.Status))
	}
	dialed := res.Header.Get("X-Dialed")
	if _, _, err := net.SplitHostPort(dialed); err != nil {
		_ = conn.Close()
		return nil, "", fmt.Errorf("%s: the backend didn't say which address it connected to", addr)
	}
	_ = conn.SetDeadline(time.Time{})
	return &bufConn{Conn: conn, r: r}, dialed, nil
}

// backendError is the error a backend answered with ({"error": …}), or
// status.
func backendError(body []byte, status string) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil || e.Error == "" {
		return status
	}
	return e.Error
}

// bufConn is a connection whose first bytes were read into r.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(b []byte) (int, error) { return c.r.Read(b) }
