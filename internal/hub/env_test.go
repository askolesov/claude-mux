//go:build !windows

package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/askolesov/claude-mux/internal/backend"
)

// Closed while it prepares (an ssh probe, a copy), an environment starts no
// backend, and Close returns.
func TestCloseDuringPrepare(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	preparing := make(chan struct{})
	prepare := func(context.Context, func(string)) ([]string, string, error) {
		close(preparing)
		time.Sleep(300 * time.Millisecond)
		// A backend that runs until its stdin closes, as the real one does.
		return []string{"/bin/sh", "-c", "touch " + started + "; cat >/dev/null"}, "test", nil
	}
	e := newEnv(EnvConfig{ID: "x", Name: "x", Kind: KindSSH}, prepare, func() backend.StartupMessage { return backend.StartupMessage{} }, func() {})
	go e.Supervise()
	<-preparing
	closed := make(chan struct{})
	go func() { e.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close still waiting after 5 s")
	}
	if _, err := os.Stat(started); err == nil {
		t.Error("the backend started after Close")
	}
}

// Closed while its prepare is stuck (an ssh that never answers), an
// environment stops the prepare, and Close returns: a quitting hub doesn't
// wait for it.
func TestCloseStopsPrepare(t *testing.T) {
	// exec: a dash on Linux would fork the sleep, which then holds the output
	// until WaitDelay; the rest of the ssh command line goes to $0, $1, …
	stuck := Connectors{SSH: []string{"/bin/sh", "-c", "exec sleep 600"}}
	steps := make(chan string, 10)
	prepare := func(ctx context.Context, step func(string)) ([]string, string, error) {
		return stuck.Prepare(ctx, EnvConfig{ID: "x", Name: "x", Kind: KindSSH, Target: "devbox"}, Backends{}, nil, step)
	}
	e := newEnv(EnvConfig{ID: "x", Name: "x", Kind: KindSSH, Target: "devbox"}, prepare, func() backend.StartupMessage { return backend.StartupMessage{} }, func() {})
	e.onChange = func() {
		if v := e.View(); v.Step != "" {
			select {
			case steps <- v.Step:
			default:
			}
		}
	}
	go e.Supervise()
	if s := <-steps; s != "checking the platform" {
		t.Fatalf("step %q", s)
	}
	closed := make(chan struct{})
	go func() { e.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close still waiting for the prepare after 5 s")
	}
}

// A backend that doesn't stop when its stdin closes is killed by Kill, and
// Close then returns: a quitting hub leaves no backend behind holding its
// lock.
func TestKillStopsALingeringBackend(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	prepare := func(context.Context, func(string)) ([]string, string, error) {
		return []string{"/bin/sh", "-c", "echo $$ > " + pidFile + "; trap '' HUP TERM; while :; do sleep 1; done"}, "test", nil
	}
	e := newEnv(EnvConfig{ID: "x", Name: "x", Kind: KindSSH}, prepare, func() backend.StartupMessage { return backend.StartupMessage{} }, func() {})
	go e.Supervise()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		e.mu.Lock()
		running := e.cmd != nil
		e.mu.Unlock()
		if running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the backend didn't start")
		}
	}
	closed := make(chan struct{})
	go func() { e.Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("Close returned while the backend ignores its stdin")
	case <-time.After(500 * time.Millisecond):
	}
	e.Kill()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("Close still waiting after Kill")
	}
}

// A backend's redirect never reaches the page, whose fetches would follow
// it on the hub's origin with the hub's key (to /env/local/…, say), and
// neither do cookies or addresses for the browser to go on to.
func TestBackendRedirectAnswers502(t *testing.T) {
	answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "cmxdeadbeef~sid=evil; Path=/")
		w.Header().Set("Set-Cookie2", "sid=evil")
		w.Header().Set("Location", "/env/local/api/sessions")
		w.Header().Set("Content-Location", "/env/local/api/sessions")
		w.Header().Set("Refresh", "0;url=/env/local/api/sessions")
		code, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		w.WriteHeader(code)
	})
	hub := httptest.NewServer(envServedBy(t, answer))
	defer hub.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for code, want := range map[int]int{301: 502, 302: 502, 303: 502, 307: 502, 308: 502, 200: 200} {
		res, err := client.Post(hub.URL+"/"+strconv.Itoa(code), "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%d: answered %d", code, res.StatusCode)
		}
		for _, h := range []string{"Set-Cookie", "Set-Cookie2", "Location", "Content-Location", "Refresh"} {
			if v := res.Header.Get(h); v != "" {
				t.Errorf("%d: %s: %s went through", code, h, v)
			}
		}
	}
	// A WebSocket's upgrade is answered the same way.
	req, _ := http.NewRequest(http.MethodGet, hub.URL+"/307", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadGateway || res.Header.Get("Location") != "" {
		t.Errorf("upgrade: %d, Location %q", res.StatusCode, res.Header.Get("Location"))
	}
}
