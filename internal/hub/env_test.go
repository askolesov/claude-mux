//go:build !windows

package hub

import (
	"context"
	"os"
	"path/filepath"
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
