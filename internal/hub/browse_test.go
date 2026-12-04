package hub

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	e := newEnv(EnvConfig{Name: "devbox", Kind: KindLocal}, nil, nil, func() {})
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
