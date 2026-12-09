package hub

import (
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/askolesov/claude-mux/internal/backend"
	"github.com/hashicorp/yamux"
)

// connectedEnv is an environment whose backend serves its API over an
// in-memory pipe, as a real one does over its stdio.
func connectedEnv(t *testing.T) *Env {
	t.Helper()
	return envServedBy(t, backend.NewHandler(&backend.Manager{}))
}

// envServedBy is an environment whose backend is h, over an in-memory pipe.
func envServedBy(t *testing.T, h http.Handler) *Env {
	t.Helper()
	a, b := net.Pipe()
	srv, err := yamux.Server(b, yamux.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = http.Serve(srv, h) }()
	client, err := yamux.Client(a, yamux.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(); _ = srv.Close() })
	e := newEnv(EnvConfig{ID: "d3v60x01", Name: "devbox", Kind: KindLocal}, nil, nil, func() {})
	e.session = client
	return e
}

// browser is an HTTP client with a cookie jar like a browser's: one for
// every port of a host.
func browser() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

// origin is the scheme and host of an address.
func origin(addr string) string {
	u, _ := url.Parse(addr)
	return u.Scheme + "://" + u.Host
}

func TestBrowseThroughTheBackend(t *testing.T) {
	var gotHost string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		switch r.URL.Path {
		case "/login":
			http.Redirect(w, r, "http://"+r.Host+"/home", http.StatusFound)
		default:
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Set-Cookie", "s=1; Domain=example.com; Secure; Path=/")
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><head><title>x</title></head><body>hi</body></html>")
		}
	}))
	defer site.Close()
	e := connectedEnv(t)
	var ps pages
	defer ps.close(nil)

	local, err := ps.open(e, site.URL+"/home?q=1#top", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(local, "http://127.0.0.1:") || !strings.Contains(local, enterPath+"?key=") ||
		!strings.HasSuffix(local, "&to=%2Fhome%3Fq%3D1#top") {
		t.Fatalf("entry address %q", local)
	}
	if again, _ := ps.open(e, site.URL+"/other", false); origin(again) != origin(local) {
		t.Errorf("same origin, another port: %q", again)
	}

	b := browser()
	res, err := b.Get(strings.TrimSuffix(local, "#top"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if gotHost != strings.TrimPrefix(site.URL, "http://") {
		t.Errorf("the site got Host %q", gotHost)
	}
	if !strings.Contains(string(body), `<head><script src="`+agentPath+`"></script><title>`) {
		t.Errorf("no agent: %s", body)
	}
	if res.Header.Get("X-Frame-Options") != "" {
		t.Error("frame ban kept")
	}
	if c := res.Header.Get("Set-Cookie"); strings.Contains(c, "Domain") || strings.Contains(c, "Secure") {
		t.Errorf("cookie %q", c)
	}

	client := &http.Client{Jar: b.Jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	base := origin(local)
	res, err = client.Get(base + "/login")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if loc := res.Header.Get("Location"); loc != base+"/home" {
		t.Errorf("redirect to %q, want the proxy's", loc)
	}

	// Another name for the port (DNS rebinding) is refused.
	req, _ := http.NewRequest(http.MethodGet, base+"/home", nil)
	req.Host = "evil.example:80"
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("another Host: %d", res.StatusCode)
	}
}

func TestBrowseNothingListening(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	_ = ln.Close()
	e := connectedEnv(t)
	var ps pages
	defer ps.close(nil)
	local, err := ps.open(e, "http://"+addr+"/", false)
	if err != nil {
		t.Fatal(err)
	}
	res, err := browser().Get(local)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "from devbox") {
		t.Errorf("%d %s", res.StatusCode, body)
	}
}

// A page whose site isn't up yet (a bot's panel when the window starts)
// tries again by itself: the error page carries the retry and the header
// it waits to stop seeing, and the same address gives the site's page once
// the site is up. A write isn't sent again.
func TestBrowseErrorPageRetries(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	_ = ln.Close()
	e := connectedEnv(t)
	var ps pages
	defer ps.close(nil)
	local, err := ps.open(e, "http://"+addr+"/panel?k=1", false)
	if err != nil {
		t.Fatal(err)
	}
	c := browser()
	res, err := c.Get(local)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadGateway || res.Header.Get(proxyErrorHeader) == "" || !strings.Contains(string(body), retryJS) {
		t.Fatalf("down: %d %q %s", res.StatusCode, res.Header.Get(proxyErrorHeader), body)
	}
	page := res.Request.URL.String() // where the entry address led

	post, err := c.Post(page, "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(post.Body)
	_ = post.Body.Close()
	if post.StatusCode != http.StatusBadGateway || strings.Contains(string(body), retryJS) {
		t.Errorf("a write's error page retries: %d %s", post.StatusCode, body)
	}

	ln, err = net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("the port was taken meanwhile: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><head></head><body>panel</body></html>")
	})}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()
	res, err = c.Get(page)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get(proxyErrorHeader) != "" || !strings.Contains(string(body), "panel") {
		t.Errorf("up: %d %q %s", res.StatusCode, res.Header.Get(proxyErrorHeader), body)
	}
}

// A site's name is resolved once per proxy: a site that points its name at
// another address after the first connection (DNS rebinding) still gets
// every later connection at the first one's.
func TestBrowsePinsTheFirstAddress(t *testing.T) {
	site := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Connection", "close") // every request a new connection
			_, _ = io.WriteString(w, name)
		}))
	}
	first, second := site("first"), site("second")
	defer first.Close()
	defer second.Close()
	// The backend resolves rebind.test to the first site once, then to the
	// second; it dials an IP as it is, and says where it connected.
	var mu sync.Mutex
	var asked []string
	lookups := 0
	dialer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addr := r.URL.Query().Get("addr")
		mu.Lock()
		asked = append(asked, addr)
		if host, _, _ := net.SplitHostPort(addr); net.ParseIP(host) == nil {
			addr = first.Listener.Addr().String()
			if lookups > 0 {
				addr = second.Listener.Addr().String()
			}
			lookups++
		}
		mu.Unlock()
		target, err := net.Dial("tcp", addr)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			_ = target.Close()
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nX-Dialed: "+target.RemoteAddr().String()+"\r\n\r\n")
		go func() { _, _ = io.Copy(target, conn); _ = target.Close() }()
		_, _ = io.Copy(conn, target)
		_ = conn.Close()
	})
	e := envServedBy(t, dialer)
	var ps pages
	defer ps.close(nil)
	local, err := ps.open(e, "http://rebind.test:8080/", false)
	if err != nil {
		t.Fatal(err)
	}
	b := browser()
	for i := range 3 {
		res, err := b.Get(local)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if string(body) != "first" {
			t.Errorf("request %d reached %q", i, body)
		}
		local = origin(local) + "/"
	}
	mu.Lock()
	defer mu.Unlock()
	pinned := first.Listener.Addr().String()
	if len(asked) != 3 || asked[0] != "rebind.test:8080" || asked[1] != pinned || asked[2] != pinned {
		t.Errorf("dialled %q, want the name once, then %s", asked, pinned)
	}
}

func TestBrowseRefusesOtherSchemes(t *testing.T) {
	var ps pages
	if _, err := ps.open(nil, "file:///etc/passwd", false); err == nil {
		t.Error("took a file address")
	}
}

func TestWithAgentNoHead(t *testing.T) {
	if got := string(withAgent([]byte("<p>x"))); !strings.HasPrefix(got, "<script") {
		t.Errorf("%q", got)
	}
}

func TestWithAgentPlacement(t *testing.T) {
	tag := `<script src="` + agentPath + `"></script>`
	for in, want := range map[string]string{
		"<html><head><title>x</title>":                       "<html><head>" + tag + "<title>x</title>",
		"<HEAD lang=en>x":                                    "<HEAD lang=en>" + tag + "x",
		"<!doctype html><html><p>x":                          "<!doctype html>" + tag + "<html><p>x",
		"<!doctype html><script>`<header class=a>`</script>": "<!doctype html>" + tag + "<script>`<header class=a>`</script>",
		"<header>x":                       tag + "<header>x",
		"<html><head/><title>x</title>":   "<html><head/>" + tag + "<title>x</title>",
		"\xef\xbb\xbf<!DOCTYPE html><p>x": "\xef\xbb\xbf<!DOCTYPE html>" + tag + "<p>x",
		"<!-- \xc3\xc0 --><head>x":        "<!-- \xc3\xc0 --><head>" + tag + "x",
	} {
		if got := string(withAgent([]byte(in))); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}

// Two sites on two proxies share the browser's cookies for 127.0.0.1: each
// site still gets only its own.
func TestBrowseCookiesKeepToTheirSite(t *testing.T) {
	got := map[string]string{} // site: the Cookie header it got last
	var mu sync.Mutex
	site := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got[name] = r.Header.Get("Cookie")
			mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: name, Path: "/", HttpOnly: true})
			_, _ = io.WriteString(w, "ok")
		}))
	}
	a, b := site("a"), site("b")
	defer a.Close()
	defer b.Close()
	e := connectedEnv(t)
	var ps pages
	defer ps.close(nil)
	jar, _ := cookiejar.New(nil) // like a browser's: one for every port of a host
	client := &http.Client{Jar: jar}
	get := func(raw string) {
		t.Helper()
		local, err := ps.open(e, raw, false)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Get(local)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
	}
	last := func(name string) string {
		mu.Lock()
		defer mu.Unlock()
		return got[name]
	}
	get(a.URL + "/")
	get(b.URL + "/")
	if c := last("b"); c != "" {
		t.Errorf("site b got %q, site a's cookie", c)
	}
	get(a.URL + "/")
	if c := last("a"); c != "sid=a" {
		t.Errorf("site a got %q, want its own cookie as it set it", c)
	}
	get(b.URL + "/")
	if c := last("b"); c != "sid=b" {
		t.Errorf("site b got %q", c)
	}

	// The agent reads and writes document.cookie with the same prefix.
	local, _ := ps.open(e, a.URL+"/", false)
	res, err := client.Get(origin(local) + agentPath)
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if strings.Contains(string(agent), cookiePlaceholder) || !strings.Contains(string(agent), `"cmx`) {
		t.Errorf("the agent has no prefix")
	}
}

// The agent tells the page the app's version (window.claudeMux.version) as
// a JS string, whatever the version holds.
func TestAgentVersion(t *testing.T) {
	for version, want := range map[string]string{
		"0.8.0-rc.14":   `version: "0.8.0-rc.14",`,
		"dev":           `version: "dev",`,
		`a"</script>\b`: `version: "a\"\u003c/script\u003e\\b",`,
	} {
		agent := string(agentFor("cmxab~", version))
		if strings.Contains(agent, "__CLAUDE_MUX_") || !strings.Contains(agent, want) {
			t.Errorf("%q: no %s in the agent", version, want)
		}
	}
	// What the hub serves: its version without the v.
	h, err := New(t.TempDir(), Backends{Version: "v0.8.0-rc.14"}, Connectors{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if h.pages.version != "0.8.0-rc.14" {
		t.Errorf("pages get version %q", h.pages.version)
	}
}

// A site's cookies are kept by the environment's id: a login outlives a
// rename of the environment and a new proxy port, and another environment's
// proxy for the same origin doesn't get it.
func TestBrowseLoginOutlivesRename(t *testing.T) {
	var got string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Cookie")
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "in", Path: "/"})
		_, _ = io.WriteString(w, "ok")
	}))
	defer site.Close()
	e := connectedEnv(t)
	var ps pages
	defer ps.close(nil)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	get := func(e *Env) string {
		t.Helper()
		local, err := ps.open(e, site.URL+"/", false)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Get(local)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		ps.close(nil) // the next one is a new proxy, on a new port
		return got
	}
	get(e)
	e.rename("build-box")
	if c := get(e); c != "sid=in" {
		t.Errorf("after a rename the site got %q", c)
	}
	other := connectedEnv(t)
	other.cfg.ID = "0th3r001"
	if c := get(other); c != "" {
		t.Errorf("another environment's proxy got %q", c)
	}
}

// Another proxy's page can read through this one (CORS still applies) but
// not write to it or open a WebSocket.
func TestBrowseRefusesWritesFromOtherOrigins(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	defer site.Close()
	e := connectedEnv(t)
	var ps pages
	defer ps.close(nil)
	local, err := ps.open(e, site.URL+"/", false)
	if err != nil {
		t.Fatal(err)
	}
	b := browser()
	if res, err := b.Get(local); err != nil {
		t.Fatal(err)
	} else {
		_ = res.Body.Close()
	}
	own := origin(local)
	for _, c := range []struct {
		name, method, origin string
		upgrade              bool
		want                 int
	}{
		{"a post from its own page", "POST", own, false, http.StatusOK},
		{"a post without an origin", "POST", "", false, http.StatusOK},
		{"a post from another proxy", "POST", "http://127.0.0.1:1", false, http.StatusForbidden},
		{"a delete from a web site", "DELETE", "https://evil.example", false, http.StatusForbidden},
		{"a read from another proxy", "GET", "http://127.0.0.1:1", false, http.StatusOK},
		{"a WebSocket from another proxy", "GET", "http://127.0.0.1:1", true, http.StatusForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			req, _ := http.NewRequest(c.method, own+"/", nil)
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			if c.upgrade {
				req.Header.Set("Connection", "Upgrade")
				req.Header.Set("Upgrade", "websocket")
			}
			res, err := b.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.StatusCode != c.want {
				t.Errorf("got %d, want %d", res.StatusCode, c.want)
			}
		})
	}
}

// A proxy serves only a browser that came in through an entry address: one
// without its key cookie gets nothing, the site never sees the cookie, and
// an entry address works once, for a while, and leads only to the proxy.
func TestBrowseNeedsTheKey(t *testing.T) {
	var gotCookie []string
	var mu sync.Mutex
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotCookie = append(gotCookie, r.Header.Get("Cookie"))
		mu.Unlock()
		_, _ = io.WriteString(w, "secret page")
	}))
	defer site.Close()
	e := connectedEnv(t)
	var ps pages
	defer ps.close(nil)
	local, err := ps.open(e, site.URL+"/docs?q=1", false)
	if err != nil {
		t.Fatal(err)
	}
	own := origin(local)
	get := func(c *http.Client, addr string, set func(*http.Request)) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, addr, nil)
		if set != nil {
			set(req)
		}
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		return res.StatusCode, string(body)
	}
	// What a container reaching the port sends: the right Host, no key.
	for _, path := range []string{"/docs", agentPath, "/ws"} {
		code, _ := get(http.DefaultClient, own+path, func(r *http.Request) {
			if path == "/ws" {
				r.Header.Set("Connection", "Upgrade")
				r.Header.Set("Upgrade", "websocket")
			}
		})
		if code != http.StatusForbidden {
			t.Errorf("%s without the key: %d", path, code)
		}
	}
	if code, _ := get(http.DefaultClient, own+"/docs", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "cmux-key-" + strings.TrimPrefix(own, "http://127.0.0.1:"), Value: "K3Y"})
	}); code != http.StatusForbidden {
		t.Errorf("with another key: %d", code)
	}

	// The entry address sets the cookie and leads to the page.
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest(http.MethodGet, local, nil)
	res, err := noFollow.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	cookies := res.Cookies()
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/docs?q=1" || len(cookies) != 1 {
		t.Fatalf("entry: %d to %q, cookies %v", res.StatusCode, res.Header.Get("Location"), cookies)
	}
	if c := cookies[0]; !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" ||
		c.Name != "cmux-key-"+strings.TrimPrefix(own, "http://127.0.0.1:") {
		t.Errorf("key cookie %+v", c)
	}
	if code, body := get(http.DefaultClient, own+"/docs", func(r *http.Request) { r.AddCookie(cookies[0]) }); code != http.StatusOK || body != "secret page" {
		t.Errorf("with the key: %d %q", code, body)
	}
	// Nor does the site get it on a WebSocket.
	get(http.DefaultClient, own+"/ws", func(r *http.Request) {
		r.AddCookie(cookies[0])
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
	})
	mu.Lock()
	if len(gotCookie) != 2 || gotCookie[0] != "" || gotCookie[1] != "" {
		t.Errorf("the site got cookies %q", gotCookie)
	}
	mu.Unlock()

	// Once only.
	if code, _ := get(browser(), local, nil); code != http.StatusForbidden {
		t.Errorf("an entry address again: %d", code)
	}
	// Not after a while.
	stale, _ := ps.open(e, site.URL+"/", false)
	p := ps.all[pageKey(e, &url.URL{Scheme: "http", Host: strings.TrimPrefix(site.URL, "http://")})]
	p.mu.Lock()
	for k := range p.entries {
		p.entries[k] = time.Now().Add(-time.Second)
	}
	p.mu.Unlock()
	if code, _ := get(browser(), stale, nil); code != http.StatusForbidden {
		t.Errorf("a stale entry address: %d", code)
	}
	// Only to the proxy itself.
	for _, to := range []string{"//evil.example/x", "/\\evil.example", "https://evil.example/"} {
		entry, _ := ps.open(e, site.URL+"/", false)
		entry, _, _ = strings.Cut(entry, "&to=")
		entry += "&to=" + url.QueryEscape(to)
		req, _ := http.NewRequest(http.MethodGet, entry, nil)
		res, err := noFollow.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if loc := res.Header.Get("Location"); loc != "/" {
			t.Errorf("to %q led to %q", to, loc)
		}
	}
}

// Only an answer with a body gets the agent.
func TestBrowseAgentOnlyInABody(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/same":
			w.WriteHeader(http.StatusNotModified)
		case "/none":
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = io.WriteString(w, "<head></head>")
		}
	}))
	defer site.Close()
	e := connectedEnv(t)
	var ps pages
	defer ps.close(nil)
	local, err := ps.open(e, site.URL+"/", false)
	if err != nil {
		t.Fatal(err)
	}
	b := browser()
	if res, err := b.Get(local); err != nil {
		t.Fatal(err)
	} else {
		_ = res.Body.Close()
	}
	base := origin(local)
	for _, c := range []struct{ method, path string }{{"HEAD", "/"}, {"GET", "/same"}, {"GET", "/none"}} {
		req, _ := http.NewRequest(c.method, base+c.path, nil)
		res, err := b.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if c.method == "HEAD" {
			if res.ContentLength != int64(len("<head></head>")) {
				t.Errorf("HEAD: length %d, not the page's own", res.ContentLength)
			}
			continue
		}
		if len(body) > 0 || res.ContentLength > 0 {
			t.Errorf("%s: %d %q, length %d", c.path, res.StatusCode, body, res.ContentLength)
		}
	}
}

// A proxy stops once no tab is at its origin and it has been idle a while.
func TestBrowseClosesUnusedPages(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	defer site.Close()
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := connectedEnv(t)
	h.envs = []*Env{e}
	defer h.pages.close(nil)
	local, err := h.pages.open(e, site.URL+"/", false)
	if err != nil {
		t.Fatal(err)
	}
	e.backend = []byte(`{"sessions":[{"kind":"browser","url":"` + site.URL + `/docs"}]}`)
	h.pages.closeUnused(h.pagesInUse(), 0)
	if res, err := http.Get(local); err != nil {
		t.Fatalf("closed while a tab is at it: %v", err)
	} else {
		_ = res.Body.Close()
	}
	e.backend = []byte(`{"sessions":[]}`)
	h.pages.closeUnused(h.pagesInUse(), time.Hour)
	if len(h.pages.all) != 1 {
		t.Fatal("closed before it was idle")
	}
	h.pages.closeUnused(h.pagesInUse(), 0)
	if len(h.pages.all) != 0 {
		t.Fatal("still open with no tab at it")
	}
	if res, err := http.Get(local); err == nil {
		_ = res.Body.Close()
		t.Error("still serving")
	}
}

// A hard reload (fresh) opens the origin on a new proxy, a new port, which
// still sends the site the cookies it set through the old one. The old proxy
// serves the tabs still at it until it has been idle a while, even with a
// tab at its origin, and finishes what it is serving.
func TestBrowseFreshProxy(t *testing.T) {
	slow, release := make(chan struct{}), make(chan struct{})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			w.Header().Set("Set-Cookie", "sid=1; Path=/")
		case "/slow":
			close(slow)
			<-release
		}
		_, _ = io.WriteString(w, "cookie: "+r.Header.Get("Cookie"))
	}))
	defer site.Close()
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := connectedEnv(t)
	h.envs = []*Env{e}
	e.backend = []byte(`{"sessions":[{"kind":"browser","url":"` + site.URL + `/"}]}`)
	defer h.pages.close(nil)
	b := browser()
	get := func(addr string) string {
		t.Helper()
		res, err := b.Get(addr)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		return string(body)
	}

	old, err := h.pages.open(e, site.URL+"/login", false)
	if err != nil {
		t.Fatal(err)
	}
	get(old)
	inFlight := make(chan string)
	go func() {
		res, err := b.Get(origin(old) + "/slow")
		if err != nil {
			inFlight <- err.Error()
			return
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		inFlight <- string(body)
	}()
	<-slow

	fresh, err := h.pages.open(e, site.URL+"/me", true)
	if err != nil {
		t.Fatal(err)
	}
	if origin(fresh) == origin(old) {
		t.Fatalf("a hard reload on the same port: %s", fresh)
	}
	if got := get(fresh); got != "cookie: sid=1" {
		t.Errorf("the new proxy sent the site %q", got)
	}
	if got := get(origin(old) + "/me"); got != "cookie: sid=1" {
		t.Errorf("the old proxy, still open: %q", got)
	}

	// Idle for a nanosecond is enough to close it, but not while it serves
	// (idleFor), and the proxy counts a request done just after its answer.
	h.pages.closeUnused(h.pagesInUse(), time.Nanosecond)
	if len(h.pages.retired) != 1 {
		t.Fatal("the old proxy closed while it served")
	}
	close(release)
	if got := <-inFlight; got != "cookie: sid=1" {
		t.Errorf("the request in flight: %q", got)
	}
	for end := time.Now().Add(5 * time.Second); len(h.pages.retired) > 0 && time.Now().Before(end); {
		h.pages.closeUnused(h.pagesInUse(), time.Nanosecond)
	}
	if len(h.pages.retired) != 0 || len(h.pages.all) != 1 {
		t.Fatalf("after its last request: %d replaced, %d current", len(h.pages.retired), len(h.pages.all))
	}
	if res, err := http.Get(origin(old) + "/me"); err == nil {
		_ = res.Body.Close()
		t.Error("the old proxy still serves")
	}
	if got := get(origin(fresh) + "/me"); got != "cookie: sid=1" {
		t.Errorf("the new proxy, after the old one closed: %q", got)
	}
}

func TestCutOrigin(t *testing.T) {
	for _, c := range []struct {
		addr, origin, rest string
		ok                 bool
	}{
		{"http://localhost:3000", "http://localhost:3000", "", true},
		{"http://localhost:3000/a?b#c", "http://localhost:3000", "/a?b#c", true},
		{"http://localhost:3000?b", "http://localhost:3000", "?b", true},
		{"http://localhost:3000#c", "http://localhost:3000", "#c", true},
		{"http://localhost:30001/a", "http://localhost:3000", "", false},
		{"https://example.com.cdn.net/a", "https://example.com", "", false},
		{"https://example.com@evil.net/", "https://example.com", "", false},
		{"/relative", "http://localhost:3000", "", false},
		{"", "http://localhost:3000", "", false},
	} {
		if rest, ok := cutOrigin(c.addr, c.origin); rest != c.rest || ok != c.ok {
			t.Errorf("cutOrigin(%q, %q) = %q, %v; want %q, %v", c.addr, c.origin, rest, ok, c.rest, c.ok)
		}
	}
}

func TestLocalCookie(t *testing.T) {
	for in, want := range map[string]string{
		"s=1; Domain=example.com; Secure; Path=/": "s=1; Path=/",
		"s=1; SameSite=None; HttpOnly":            "s=1; HttpOnly",
		"s=1; SameSite; Path=/":                   "s=1; SameSite; Path=/", // a bare attribute
		"s=1; SameSite=Lax":                       "s=1; SameSite=Lax",
	} {
		if got := localCookie(in); got != want {
			t.Errorf("localCookie(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSiteCookies(t *testing.T) {
	got := siteCookies([]string{"cmxa~sid=1; other=2; cmxb~sid=3", "cmxa~theme=dark"}, "cmxa~")
	if got != "sid=1; theme=dark" {
		t.Errorf("%q", got)
	}
}

func TestBackendError(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{`{"error":"dial tcp: refused"}`, "dial tcp: refused"},
		{`{"error":"a \"quoted\" name"}`, `a "quoted" name`},
		{`{"note":"x","error":""}`, "502 Bad Gateway"},
		{`<html>"error":"x"</html>`, "502 Bad Gateway"},
	} {
		if got := backendError([]byte(c.body), "502 Bad Gateway"); got != c.want {
			t.Errorf("backendError(%s) = %q, want %q", c.body, got, c.want)
		}
	}
}
