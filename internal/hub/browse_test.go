package hub

import (
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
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
	a, b := net.Pipe()
	srv, err := yamux.Server(b, yamux.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = http.Serve(srv, backend.NewHandler(&backend.Manager{})) }()
	client, err := yamux.Client(a, yamux.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(); _ = srv.Close() })
	e := newEnv(EnvConfig{ID: "d3v60x01", Name: "devbox", Kind: KindLocal}, nil, nil, func() {})
	e.session = client
	return e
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

	local, err := ps.open(e, site.URL+"/home?q=1#top")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(local, "http://127.0.0.1:") || !strings.HasSuffix(local, "/home?q=1#top") {
		t.Fatalf("local address %q", local)
	}
	if again, _ := ps.open(e, site.URL+"/other"); !strings.HasPrefix(again, strings.TrimSuffix(local, "/home?q=1#top")) {
		t.Errorf("same origin, another port: %q", again)
	}

	res, err := http.Get(strings.TrimSuffix(local, "#top"))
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

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	base := strings.TrimSuffix(local, "/home?q=1#top")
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
	local, err := ps.open(e, "http://"+addr+"/")
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(local)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "from devbox") {
		t.Errorf("%d %s", res.StatusCode, body)
	}
}

func TestBrowseRefusesOtherSchemes(t *testing.T) {
	var ps pages
	if _, err := ps.open(nil, "file:///etc/passwd"); err == nil {
		t.Error("took a file address")
	}
}

func TestWithAgentNoHead(t *testing.T) {
	if got := string(withAgent([]byte("<p>x"))); !strings.HasPrefix(got, "<script") {
		t.Errorf("%q", got)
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
		local, err := ps.open(e, raw)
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
	local, _ := ps.open(e, a.URL+"/")
	res, err := http.Get(strings.TrimSuffix(local, "/") + agentPath)
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if strings.Contains(string(agent), cookiePlaceholder) || !strings.Contains(string(agent), `"cmx`) {
		t.Errorf("the agent has no prefix")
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
		local, err := ps.open(e, site.URL+"/")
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
	local, err := ps.open(e, site.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	own := strings.TrimSuffix(local, "/")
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
			req, _ := http.NewRequest(c.method, local, nil)
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			if c.upgrade {
				req.Header.Set("Connection", "Upgrade")
				req.Header.Set("Upgrade", "websocket")
			}
			res, err := http.DefaultClient.Do(req)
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
	local, err := ps.open(e, site.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	base := strings.TrimSuffix(local, "/")
	for _, c := range []struct{ method, path string }{{"HEAD", "/"}, {"GET", "/same"}, {"GET", "/none"}} {
		req, _ := http.NewRequest(c.method, base+c.path, nil)
		res, err := http.DefaultClient.Do(req)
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
	local, err := h.pages.open(e, site.URL+"/")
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
