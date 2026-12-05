//go:build !windows

package hub

import (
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
	prepare := func(func(string)) ([]string, string, error) {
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
