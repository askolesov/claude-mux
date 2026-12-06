package hub

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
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

func TestReorder(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.envs = append(h.envs, newEnv(EnvConfig{ID: "d3v60x01", Name: "devbox", Kind: KindSSH, Target: "devbox"}, nil, nil, func() {}))
	if err := h.Reorder([]string{"local"}); err == nil {
		t.Error("a missing environment was accepted")
	}
	if err := h.Reorder([]string{"devbox", "local"}); err == nil {
		t.Error("ordered by name")
	}
	if err := h.Reorder([]string{"d3v60x01", "local"}); err != nil {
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
	handler := h.Handler(testKey, nil) // the page's own files need no key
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

func TestRename(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.envs = append(h.envs, newEnv(EnvConfig{ID: "d3v60x01", Name: "devbox", Kind: KindSSH, Target: "devbox"}, nil, nil, func() {}))
	if err := h.Rename("local", "here"); err == nil {
		t.Error("renamed local")
	}
	if err := h.Rename("devbox", "build-box"); !errors.Is(err, errNoEnv) {
		t.Errorf("renamed by name: %v", err)
	}
	// A name follows a tab's rule: one line, not empty; and it fits the row.
	for _, bad := range []string{"", "  ", "build\nbox", "build\rbox", strings.Repeat("ж", maxNameLen+1)} {
		if err := h.Rename("d3v60x01", bad); err == nil {
			t.Errorf("took the name %q", bad)
		}
	}
	for _, good := range []string{"alex@devbox", "build box", "сборка 🚀", strings.Repeat("ж", maxNameLen)} {
		if err := h.Rename("d3v60x01", good); err != nil {
			t.Errorf("refused the name %q: %v", good, err)
		}
	}
	if err := h.Rename("d3v60x01", "  padded  "); err != nil || h.env("d3v60x01").Config().Name != "padded" {
		t.Errorf("a padded name: %v, %q", err, h.env("d3v60x01").Config().Name)
	}
	// A name is a label: another environment may have it too.
	if err := h.Rename("d3v60x01", "local"); err != nil {
		t.Fatal(err)
	}
	if err := h.Rename("d3v60x01", "build-box"); err != nil {
		t.Fatal(err)
	}
	if envs := h.st.get().Environments; envs[1].ID != "d3v60x01" || envs[1].Name != "build-box" || envs[1].Target != "devbox" {
		t.Errorf("saved %+v", envs)
	}
}

// Every environment added gets an id of its own, whatever its name.
func TestAddGivesIDs(t *testing.T) {
	c := Connectors{SSH: []string{"false"}} // found, and fails to connect
	if !slices.Contains(c.Kinds(), KindSSH) {
		t.Skip("no false to stand in for ssh")
	}
	h, err := New(t.TempDir(), Backends{}, c, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.Add("devbox", KindSSH, "devbox"); err != nil {
			t.Fatal(err)
		}
	}
	// Without a name, the target is the name, as the Connect dialog says.
	if err := h.Add("", KindSSH, "alex@devbox"); err != nil {
		t.Fatal(err)
	}
	envs := h.st.get().Environments
	if len(envs) != 4 || envs[1].ID == "" || envs[1].ID == envs[2].ID || envs[1].ID == localID || envs[3].Name != "alex@devbox" {
		t.Errorf("saved %+v", envs)
	}
	for _, e := range envs[1:] {
		if err := h.Remove(e.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// An environment is routed by its id: a rename changes nothing for its
// backend's API, its terminals' WebSockets among them.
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

func TestStartupMessageLimit(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	long := `{"startupMessage":{"enabled":true,"message":"` + strings.Repeat("x", backend.MaxStartupMessage+1) + `"}}`
	if err := h.SetSettings([]byte(long)); err == nil {
		t.Error("took a startup message over the limit")
	}
	if err := h.SetSettings([]byte(`{"startupMessage":{"enabled":true,"message":"you were restarted"}}`)); err != nil {
		t.Fatal(err)
	}
	want := backend.StartupMessage{Enabled: true, Message: "you were restarted"}
	if got := h.st.get().Settings.StartupMessage; got != want {
		t.Errorf("stored %+v", got)
	}
}

// A window saves only what it changed: what another window or the hub
// changed meanwhile stays.
func TestSetSettingsMerges(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	set := func(patch string) {
		t.Helper()
		if err := h.SetSettings([]byte(patch)); err != nil {
			t.Fatal(err)
		}
	}
	set(`{"channel":"rc","everyDays":7,"startupMessage":{"enabled":true,"message":"hi"},"page":{"theme":"dark","termSize":14}}`)
	h.st.change(func(st *hubState) { st.Settings.CheckUpdates = false }) // going back
	held := h.st.get().Settings.Page                                     // a copy of the state, as a window's view has
	set(`{"page":{"theme":"light"}}`)
	set(`{"startupMessage":{"enabled":false}}`)
	got := h.st.get().Settings
	want := Settings{CheckUpdates: false, EveryDays: 7, Channel: ChannelRC,
		StartupMessage: backend.StartupMessage{Enabled: false, Message: "hi"}}
	if got.CheckUpdates != want.CheckUpdates || got.EveryDays != want.EveryDays || got.Channel != want.Channel || got.StartupMessage != want.StartupMessage {
		t.Errorf("settings %+v, want %+v", got, want)
	}
	if string(got.Page) != `{"theme":"light"}` {
		t.Errorf("page %s: the page's settings are replaced whole", got.Page)
	}
	if string(held) != `{"theme":"dark","termSize":14}` {
		t.Errorf("an earlier copy changed to %s", held)
	}
	for _, bad := range []string{`{"everyDays":0}`, `{"channel":"nightly"}`, `{"everyDays":"7"}`, ``} {
		if err := h.SetSettings([]byte(bad)); err == nil {
			t.Errorf("took %q", bad)
		}
	}
	if h.st.get().Settings.EveryDays != 7 {
		t.Error("a refused change was kept")
	}
}
