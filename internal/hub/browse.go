package hub

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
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
// page an origin of its own, so its absolute paths, cookies and WebSockets
// work as on the real address.

//go:embed web/page-agent.js
var pageAgent []byte

// agentPath is where a page's proxy serves the agent, which reports the
// page's address to the window and takes back, forward and reload from it.
const agentPath = "/__claude-mux/agent.js"

// page is one page origin of one environment, served on a loopback port.
type page struct {
	env    *Env
	target *url.URL // scheme and host of the real address
	ln     net.Listener
	srv    *http.Server
	origin string // http://127.0.0.1:<port>
}

// pages are the page proxies the hub runs, by environment and origin.
type pages struct {
	mu  sync.Mutex
	all map[string]*page
}

// open is the page proxy for an environment's address, started the first
// time a tab opens that origin; it answers the proxy's address for the
// real one (same path, query and fragment).
func (ps *pages) open(e *Env, raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%q isn't a web address", raw)
	}
	key := fmt.Sprintf("%p %s://%s", e, u.Scheme, u.Host)
	ps.mu.Lock()
	defer ps.mu.Unlock()
	p := ps.all[key]
	if p == nil {
		if p, err = startPage(e, &url.URL{Scheme: u.Scheme, Host: u.Host}); err != nil {
			return "", err
		}
		if ps.all == nil {
			ps.all = map[string]*page{}
		}
		ps.all[key] = p
	}
	local := *u
	local.Scheme, local.Host = "http", strings.TrimPrefix(p.origin, "http://")
	return local.String(), nil
}

// close stops the page proxies of an environment, or every one for nil.
func (ps *pages) close(e *Env) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	for k, p := range ps.all {
		if e == nil || p.env == e {
			_ = p.srv.Close()
			delete(ps.all, k)
		}
	}
}

func startPage(e *Env, target *url.URL) (*page, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &page{env: e, target: target, ln: ln, origin: "http://" + ln.Addr().String()}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = target.Host            // a dev server checks it (Vite's allowedHosts)
			r.Out.Header.Del("Accept-Encoding") // plain HTML, to add the agent to
			if o := r.In.Header.Get("Origin"); o == p.origin {
				r.Out.Header.Set("Origin", target.Scheme+"://"+target.Host)
			}
			if ref := r.In.Header.Get("Referer"); strings.HasPrefix(ref, p.origin) {
				r.Out.Header.Set("Referer", target.Scheme+"://"+target.Host+strings.TrimPrefix(ref, p.origin))
			}
		},
		Transport: &http.Transport{
			DialContext:         func(ctx context.Context, _, addr string) (net.Conn, error) { return e.dial(ctx, addr) },
			TLSHandshakeTimeout: 10 * time.Second,
			ForceAttemptHTTP2:   false,
		},
		ModifyResponse: p.modify,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><script src="%s"></script>`+
				`<body style="font:14px system-ui;padding:32px;color:#8A92A2;background:transparent">`+
				`<p style="color:#E6E8EC">Can't open %s from %s.</p><p>%s</p>`, agentPath,
				htmlEscape(target.Host), htmlEscape(e.Config().Name), htmlEscape(err.Error()))
		},
		FlushInterval: -1,
	}
	p.srv = &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only this port's own address: another name for it (DNS
		// rebinding) would let a web site read the page.
		if r.Host != ln.Addr().String() && r.Host != "localhost:"+strconv.Itoa(ln.Addr().(*net.TCPAddr).Port) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.URL.Path == agentPath {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(pageAgent)
			return
		}
		proxy.ServeHTTP(w, r)
	})}
	go func() {
		if err := p.srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "page %s: %v\n", target, err)
		}
	}()
	return p, nil
}

// modify lets the window show the answer: no frame bans (the tab is a
// frame), redirects to the real address come back to the proxy, and HTML
// gets the agent.
func (p *page) modify(res *http.Response) error {
	h := res.Header
	h.Del("X-Frame-Options")
	h.Del("Content-Security-Policy") // frame-ancestors, and it would block the agent
	h.Del("Content-Security-Policy-Report-Only")
	real := p.target.Scheme + "://" + p.target.Host
	if loc := h.Get("Location"); strings.HasPrefix(loc, real) {
		h.Set("Location", p.origin+strings.TrimPrefix(loc, real))
	}
	if cookies := h.Values("Set-Cookie"); len(cookies) > 0 {
		h.Del("Set-Cookie")
		for _, c := range cookies {
			h.Add("Set-Cookie", localCookie(c))
		}
	}
	if !strings.HasPrefix(h.Get("Content-Type"), "text/html") || h.Get("Content-Encoding") != "" || res.StatusCode == http.StatusSwitchingProtocols {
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

// withAgent puts the agent's script first in an HTML page's head.
func withAgent(body []byte) []byte {
	tag := []byte(`<script src="` + agentPath + `"></script>`)
	lower := bytes.ToLower(body)
	if i := bytes.Index(lower, []byte("<head")); i >= 0 {
		if j := bytes.IndexByte(body[i:], '>'); j >= 0 {
			at := i + j + 1
			return append(append(append([]byte{}, body[:at]...), tag...), body[at:]...)
		}
	}
	return append(tag, body...)
}

// localCookie drops what keeps a cookie from the proxy's address: a Domain
// (the real host's) and, on http, Secure.
func localCookie(c string) string {
	parts := strings.Split(c, ";")
	out := parts[:1]
	for _, a := range parts[1:] {
		k := strings.ToLower(strings.TrimSpace(strings.SplitN(a, "=", 2)[0]))
		if k == "domain" || k == "secure" || (k == "samesite" && strings.EqualFold(strings.TrimSpace(strings.SplitN(a, "=", 2)[1]), "none")) {
			continue
		}
		out = append(out, a)
	}
	return strings.Join(out, ";")
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

// dial opens a TCP connection to addr as the environment sees it, through
// its backend: a stream of the pipe that, after the backend's 101, carries
// the connection's bytes.
func (e *Env) dial(ctx context.Context, addr string) (net.Conn, error) {
	conn, err := e.open()
	if err != nil {
		return nil, err
	}
	if d, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(d)
	}
	req := "GET /api/dial?addr=" + url.QueryEscape(addr) + " HTTP/1.1\r\nHost: backend\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		_ = conn.Close()
		return nil, err
	}
	r := bufio.NewReader(conn)
	res, err := http.ReadResponse(r, nil)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if res.StatusCode != http.StatusSwitchingProtocols {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		_ = res.Body.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("%s: %s", addr, backendError(msg, res.Status))
	}
	_ = conn.SetDeadline(time.Time{})
	return &bufConn{Conn: conn, r: r}, nil
}

// backendError is the error a backend answered with, as JSON, or status.
func backendError(body []byte, status string) string {
	s := string(body)
	if i := strings.Index(s, `"error":"`); i >= 0 {
		s = s[i+9:]
		if j := strings.IndexByte(s, '"'); j >= 0 {
			return s[:j]
		}
	}
	return status
}

// bufConn is a connection whose first bytes were read into r.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(b []byte) (int, error) { return c.r.Read(b) }
