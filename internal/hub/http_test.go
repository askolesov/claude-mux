package hub

import (
	"bytes"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"
)

const testKey = "K3YK3YK3YK3YK3YK3YK3YK3YK3"

// withKey is h's handler for requests that carry the hub's key, as the
// page's do.
func withKey(h *Hub) http.Handler {
	handler := h.Handler(testKey, nil)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(KeyHeader, testKey)
		handler.ServeHTTP(w, r)
	})
}

// routeRequests are requests for a route, its parameters filled in: one
// per method for a route that takes any.
func routeRequests(pattern string) (methods []string, path string) {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		path, method = pattern, ""
	}
	path = strings.NewReplacer("{id}", "local", "{kind}", "ssh", "{path...}", "api/state", "{$}", "").Replace(path)
	if method == "" {
		return []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions}, path
	}
	return []string{method}, path
}

// Every route but the page's own files refuses a request without the key,
// or with another, or with it in the query of a request that isn't a
// WebSocket; and a hub given no key refuses them all.
func TestKeyed(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	public := map[string]bool{"GET /{$}": true, "GET /app.js": true, "GET /style.css": true, "GET /vendor/": true}
	routes := handler{hub: h, key: testKey}.routes()
	if len(routes) < 20 {
		t.Fatalf("only %d routes", len(routes))
	}
	for _, key := range []string{testKey, ""} {
		handler := h.Handler(key, nil)
		for _, rt := range routes {
			if public[rt.pattern] {
				continue
			}
			methods, path := routeRequests(rt.pattern)
			for name, set := range map[string]func(*http.Request){
				"no key":           func(*http.Request) {},
				"another key":      func(r *http.Request) { r.Header.Set(KeyHeader, "K3Y") },
				"the key in query": func(r *http.Request) { r.URL.RawQuery = "key=" + testKey },
				"a WebSocket with another key": func(r *http.Request) {
					r.Header.Set("Connection", "Upgrade")
					r.Header.Set("Upgrade", "websocket")
					r.URL.RawQuery = "key=K3Y"
				},
			} {
				for _, method := range methods {
					req := httptest.NewRequest(method, "http://127.0.0.1:7777"+path, nil)
					set(req)
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, req)
					if rec.Code != http.StatusForbidden {
						t.Errorf("hub key %q: %s %s, %s: %d", key, method, path, name, rec.Code)
					}
				}
			}
		}
	}
	// With the key it goes through.
	handler := h.Handler(testKey, nil)
	for _, path := range []string{"/hub/info", "/hub/targets/ssh"} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777"+path, nil)
		req.Header.Set(KeyHeader, testKey)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s with the key: %d", path, rec.Code)
		}
	}
}

// The state stream, a WebSocket, takes the key in its query and refuses
// one without it, as a container reaching the port would send it.
func TestKeyedWebSocket(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h.Handler(testKey, nil))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/hub/ws"
	for _, c := range []struct {
		name, query string
		header      http.Header
		ok          bool
	}{
		{"no key", "", nil, false},
		{"another key", "?key=K3Y", nil, false},
		{"Host 127.0.0.1, no Origin, no key", "", http.Header{"Host": {"127.0.0.1:7777"}}, false},
		{"the key in the query", "?key=" + testKey, nil, true},
		{"the key in the header", "", http.Header{KeyHeader: {testKey}}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ws, res, err := websocket.DefaultDialer.Dial(url+c.query, c.header)
			if res != nil {
				_ = res.Body.Close()
			}
			if c.ok {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				var got struct {
					Desktop *bool `json:"desktop"`
				}
				if err := ws.ReadJSON(&got); err != nil || got.Desktop == nil || *got.Desktop {
					t.Errorf("state %+v, %v; want desktop false", got, err)
				}
				_ = ws.Close()
				return
			}
			if err == nil || res == nil || res.StatusCode != http.StatusForbidden {
				t.Errorf("got in: %v", err)
				if ws != nil {
					_ = ws.Close()
				}
			}
		})
	}
}

// The key goes no further than the hub: a backend gets neither the header
// nor the query. Nor does it get the browser's cookies (the page proxies'
// keys, the logins of the sites they show) or any other credential.
func TestKeyGoesNoFurther(t *testing.T) {
	var mu sync.Mutex
	var got []string
	a, b := net.Pipe()
	srv, err := yamux.Server(b, yamux.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = http.Serve(srv, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got = append(got, r.URL.String()+" "+r.Header.Get(KeyHeader)+r.Header.Get("Cookie")+r.Header.Get("Authorization"))
			mu.Unlock()
		}))
	}()
	client, err := yamux.Client(a, yamux.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close(); _ = srv.Close() }()
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(EnvConfig{ID: "d3v60x01", Name: "devbox", Kind: KindSSH}, nil, nil, func() {})
	e.session = client
	h.envs = append(h.envs, e)
	hub := httptest.NewServer(h.Handler(testKey, nil))
	defer hub.Close()
	send := func(path string, set func(*http.Request)) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hub.URL+path, nil)
		set(req)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
	}
	credentials := func(r *http.Request) {
		r.Header.Set("Cookie", "cmux-key-50123=s3cr3t; cmx0a1b2c3d~session=l0g1n")
		r.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
	}
	send("/env/d3v60x01/api/state?x=1", func(r *http.Request) { r.Header.Set(KeyHeader, testKey); credentials(r) })
	send("/env/d3v60x01/api/sessions/s1/term?key="+testKey, func(r *http.Request) {
		credentials(r)
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
	})
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("the backend got %q", got)
	}
	for _, g := range got {
		if strings.Contains(g, testKey) || strings.Contains(g, "s3cr3t") || strings.Contains(g, "l0g1n") || strings.Contains(g, "Basic") {
			t.Errorf("the backend got a credential: %q", g)
		}
	}
	if got[0] != "/api/state?x=1 " {
		t.Errorf("the backend got %q, want the rest of the request", got[0])
	}
}

// The window's own requests reach what it does for the page, with the key
// and from its own origin only; in the browser there is nothing to reach.
func TestDesktop(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	d := &Desktop{
		Notify:    func(title, body string) { calls = append(calls, "notify "+title+": "+body) },
		Open:      func(link string) error { calls = append(calls, "open "+link); return nil },
		Paths:     func(from string) []string { calls = append(calls, "paths "+from); return []string{"/tmp/a b.png"} },
		Badge:     func(label string) { calls = append(calls, "badge "+label) },
		NewWindow: func() { calls = append(calls, "window") },
		Raise:     func() { calls = append(calls, "raise") },
	}
	call := func(handler http.Handler, path, body, origin string, key bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7777/hub/desktop/"+path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if key {
			req.Header.Set(KeyHeader, testKey)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	handler := h.Handler(testKey, d)
	own := "http://127.0.0.1:7777"
	for _, c := range []struct{ path, body, want string }{
		{"notify", `{"title":"build","body":"needs you"}`, "notify build: needs you"},
		{"open", `{"url":"https://example.com/"}`, "open https://example.com/"},
		{"paths", `{"from":"drag"}`, "paths drag"},
		{"badge", `{"label":"2"}`, "badge 2"},
		{"window", "", "window"},
		{"raise", "", "raise"},
	} {
		calls = nil
		if rec := call(handler, c.path, c.body, own, true); rec.Code/100 != 2 || len(calls) != 1 || calls[0] != c.want {
			t.Errorf("%s: %d %s, calls %q", c.path, rec.Code, rec.Body, calls)
		}
	}
	if rec := call(handler, "paths", `{"from":"clipboard"}`, own, true); !strings.Contains(rec.Body.String(), `"paths":["/tmp/a b.png"]`) {
		t.Errorf("paths answered %s", rec.Body)
	}
	calls = nil
	if rec := call(handler, "paths", `{"from":"disk"}`, own, true); rec.Code != http.StatusBadRequest {
		t.Errorf("paths from anywhere: %d", rec.Code)
	}
	// A browser tab's page is a frame of another origin on 127.0.0.1.
	if rec := call(handler, "window", "", "http://127.0.0.1:49152", true); rec.Code != http.StatusForbidden {
		t.Errorf("from a page proxy's origin: %d", rec.Code)
	}
	if rec := call(handler, "window", "", "", false); rec.Code != http.StatusForbidden {
		t.Errorf("without the key: %d", rec.Code)
	}
	if len(calls) != 0 {
		t.Errorf("called %q", calls)
	}
	if rec := call(h.Handler(testKey, nil), "window", "", own, true); rec.Code != http.StatusNotFound {
		t.Errorf("in the browser: %d", rec.Code)
	}
}

// The key shows in nothing the hub writes: its own output and a request's
// on the way.
func TestKeyNotLogged(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	out := make(chan []byte)
	go func() { b, _ := io.ReadAll(r); out <- b }()

	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	stop, err := h.Start(addr, testKey, nil)
	if err != nil {
		os.Stderr = stderr
		t.Fatal(err)
	}
	for _, key := range []string{testKey, "K3Y"} {
		ws, res, err := websocket.DefaultDialer.Dial("ws://"+addr+"/hub/ws?key="+key, nil)
		if err == nil {
			_ = ws.Close()
		}
		if res != nil {
			_ = res.Body.Close()
		}
	}
	stop()
	os.Stderr = stderr
	_ = w.Close()
	all := append(<-out, logged.Bytes()...)
	if len(all) == 0 {
		t.Fatal("the hub wrote nothing: the test sees nothing")
	}
	if bytes.Contains(all, []byte(testKey)) {
		t.Errorf("the key in the output: %s", all)
	}
}

// No page may frame the hub's: not the page, not its API, not a backend's
// answer through it.
func TestNoFraming(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := withKey(h)
	for _, path := range []string{"/", "/app.js", "/hub/info", "/env/nowhere/api/state"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "127.0.0.1:7777"
		handler.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Security-Policy"); got != "frame-ancestors 'none'" {
			t.Errorf("%s: Content-Security-Policy %q", path, got)
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s: X-Frame-Options %q", path, got)
		}
	}
}

func TestLocalOnly(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := withKey(h)
	for _, c := range []struct {
		name, method, host, origin, ctype string
		want                              int
	}{
		{"the page", "GET", "127.0.0.1:7777", "", "", http.StatusOK},
		{"localhost", "GET", "localhost:7777", "", "", http.StatusOK},
		{"a rebound name", "GET", "evil.example:7777", "", "", http.StatusForbidden},
		{"another origin", "GET", "127.0.0.1:7777", "http://evil.example", "", http.StatusForbidden},
		{"its own origin", "GET", "127.0.0.1:7777", "http://127.0.0.1:7777", "", http.StatusOK},
		{"a form post", "POST", "127.0.0.1:7777", "", "application/x-www-form-urlencoded", http.StatusUnsupportedMediaType},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := strings.NewReader("")
			if c.ctype != "" {
				body = strings.NewReader("a=b")
			}
			req := httptest.NewRequest(c.method, "http://"+c.host+"/hub/info", body)
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			if c.ctype != "" {
				req.Header.Set("Content-Type", c.ctype)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("got %d, want %d", rec.Code, c.want)
			}
		})
	}
}

func TestPageFiles(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := h.Handler(testKey, nil) // the page's own files need no key
	for _, path := range []string{"/", "/app.js", "/style.css", "/vendor/xterm.js", "/vendor/xterm.css", "/vendor/inter.woff2"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777"+path, nil))
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("%s: %d, %d bytes", path, rec.Code, rec.Body.Len())
		}
	}
}

func TestPagePolicy(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.Handler(testKey, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777/", nil))
	page := rec.Body.String()
	csp := regexp.MustCompile(`<meta http-equiv="Content-Security-Policy" content="([^"]*)">`).FindStringSubmatch(page)
	if csp == nil {
		t.Fatal("no Content-Security-Policy")
	}
	for _, want := range []string{"default-src 'self'", "script-src 'self';", "frame-src http: https:;"} {
		if !strings.Contains(csp[1], want) {
			t.Errorf("the policy lacks %q: %s", want, csp[1])
		}
	}
	scripts := regexp.MustCompile(`<script(?:\s[^>]*)?>`).FindAllString(page, -1)
	if len(scripts) == 0 {
		t.Error("no scripts found")
	}
	for _, tag := range scripts {
		if !strings.Contains(tag, " src=") {
			t.Errorf("an inline script: %s", tag)
		}
	}
	if on := regexp.MustCompile(`<[^>]*\son[a-z]+=`).FindString(page); on != "" {
		t.Errorf("an inline handler: %s", on)
	}
}

func TestRoutesByID(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := connectedEnv(t)
	e.cfg.Kind = KindSSH
	h.envs = append(h.envs, e)
	srv := httptest.NewServer(withKey(h))
	defer srv.Close()
	call := func(method, path, body string) int {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	if got := call("GET", "/env/d3v60x01/api/state", ""); got != http.StatusOK {
		t.Fatalf("by id: %d", got)
	}
	if got := call("PUT", "/hub/environments/d3v60x01", `{"name":"build-box"}`); got != http.StatusNoContent {
		t.Fatalf("rename: %d", got)
	}
	if got := call("GET", "/env/d3v60x01/api/state", ""); got != http.StatusOK {
		t.Errorf("by id after the rename: %d", got)
	}
	for _, name := range []string{"devbox", "build-box"} {
		if got := call("GET", "/env/"+name+"/api/state", ""); got != http.StatusNotFound {
			t.Errorf("by name %s: %d", name, got)
		}
	}
	if got := call("PUT", "/hub/environments/order", `{"ids":["d3v60x01","local"]}`); got != http.StatusNoContent {
		t.Errorf("reorder: %d", got)
	}
}

func TestRespond(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := withKey(h)
	for _, c := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"a missing environment", "GET", "/env/nope/api/state", "", http.StatusNotFound},
		{"reconnecting a missing one", "POST", "/hub/environments/nope/reconnect", "", http.StatusNotFound},
		{"renaming local", "PUT", "/hub/environments/local", `{"name":"x"}`, http.StatusBadRequest},
		{"a body that isn't the request", "PUT", "/hub/settings", `{"everyDays":"often"}`, http.StatusBadRequest},
		{"settings out of range", "PUT", "/hub/settings", `{"everyDays":0}`, http.StatusBadRequest},
		{"settings", "PUT", "/hub/settings", `{"checkUpdates":true,"everyDays":3}`, http.StatusNoContent},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, "http://127.0.0.1:7777"+c.path, strings.NewReader(c.body))
			if c.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("got %d %s, want %d", rec.Code, rec.Body, c.want)
			}
		})
	}
}

func TestStateStream(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(withKey(h))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/hub/ws"
	ws, res, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	defer func() { _ = ws.Close() }()
	var got struct {
		Envs []EnvView `json:"envs"`
	}
	if err := ws.ReadJSON(&got); err != nil || len(got.Envs) != 1 || got.Envs[0].Name != "local" {
		t.Fatalf("first state %+v, %v", got, err)
	}
	// A change sends the state again.
	if err := h.SetSettings([]byte(`{"everyDays":2}`)); err != nil {
		t.Fatal(err)
	}
	var next struct {
		Settings Settings `json:"settings"`
	}
	if err := ws.ReadJSON(&next); err != nil || next.Settings.EveryDays != 2 {
		t.Errorf("after a change %+v, %v", next, err)
	}
	// Another site's page can't follow it.
	_, res, err = websocket.DefaultDialer.Dial(url, http.Header{"Origin": {"http://evil.example"}})
	if err == nil || res == nil || res.StatusCode != http.StatusForbidden {
		t.Errorf("a foreign origin got in: %v", err)
	}
	if res != nil {
		_ = res.Body.Close()
	}
}

// A known path with another method answers 405, an unknown one 404, both
// still unframeable; the page looks at nothing but the status and "error".
func TestWrongMethod(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := withKey(h)
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/hub/info", http.StatusMethodNotAllowed},
		{http.MethodGet, "/hub/environments", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/app.js", http.StatusMethodNotAllowed},
		{http.MethodGet, "/hub/nothing", http.StatusNotFound},
		{http.MethodGet, "/nothing", http.StatusNotFound},
		{http.MethodGet, "/vendor/nothing.js", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(c.method, "http://127.0.0.1:7777"+c.path, nil))
		if rec.Code != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.want)
		}
		if rec.Header().Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s %s: frameable", c.method, c.path)
		}
	}
}
