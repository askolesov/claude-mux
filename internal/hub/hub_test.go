package hub

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/askolesov/claude-mux/internal/backend"
	"github.com/gorilla/websocket"
)

func TestLocalOnly(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := h.Handler()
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

func TestReorder(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.envs = append(h.envs, newEnv(EnvConfig{Name: "devbox", Kind: KindSSH, Target: "devbox"}, nil, nil, func() {}))
	if err := h.Reorder([]string{"local"}); err == nil {
		t.Error("a missing environment was accepted")
	}
	if err := h.Reorder([]string{"devbox", "local"}); err != nil {
		t.Fatal(err)
	}
	if envs := h.st.get().Environments; len(envs) != 2 || envs[0].Name != "devbox" {
		t.Errorf("saved %+v", envs)
	}
}

func TestPageFiles(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := h.Handler()
	for _, path := range []string{"/", "/app.js", "/style.css", "/vendor/xterm.js", "/vendor/xterm.css", "/vendor/inter.woff2"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777"+path, nil))
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("%s: %d, %d bytes", path, rec.Code, rec.Body.Len())
		}
	}
}

// TestPagePolicy checks that the page carries its Content Security Policy,
// and has nothing the policy would block: no inline script or handler.
func TestPagePolicy(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7777/", nil))
	page := rec.Body.String()
	csp := regexp.MustCompile(`<meta http-equiv="Content-Security-Policy" content="([^"]*)">`).FindStringSubmatch(page)
	if csp == nil {
		t.Fatal("no Content-Security-Policy")
	}
	for _, want := range []string{"default-src 'self'", "script-src 'self';", "frame-src http://127.0.0.1:*"} {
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

func TestRename(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.envs = append(h.envs, newEnv(EnvConfig{Name: "devbox", Kind: KindSSH, Target: "devbox"}, nil, nil, func() {}))
	if err := h.Rename("local", "here"); err == nil {
		t.Error("renamed local")
	}
	if err := h.Rename("devbox", "local"); err == nil {
		t.Error("took a name in use")
	}
	if err := h.Rename("devbox", "build-box"); err != nil {
		t.Fatal(err)
	}
	if envs := h.st.get().Environments; envs[1].Name != "build-box" || envs[1].Target != "devbox" {
		t.Errorf("saved %+v", envs)
	}
}

func TestRespond(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := h.Handler()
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
	srv := httptest.NewServer(h.Handler())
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
	if err := h.SetSettings(Settings{CheckUpdates: false, EveryDays: 2}); err != nil {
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

func TestStartupMessageLimit(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	long := Settings{CheckUpdates: true, EveryDays: 1, StartupMessage: backend.StartupMessage{Enabled: true, Message: strings.Repeat("x", maxStartupMessage+1)}}
	if err := h.SetSettings(long); err == nil {
		t.Error("took a startup message over the limit")
	}
	long.StartupMessage.Message = "you were restarted"
	if err := h.SetSettings(long); err != nil {
		t.Fatal(err)
	}
	if got := h.st.get().Settings.StartupMessage; got != long.StartupMessage {
		t.Errorf("stored %+v", got)
	}
}
