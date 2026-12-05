//go:build !windows

package backend

import (
	"strings"
	"testing"
	"time"
)

// waitFor polls cond for up to 5 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestStartTerminal(t *testing.T) {
	shellOverride = "/bin/sh"
	t.Cleanup(func() { shellOverride = "" })
	m := newTestManager(t)
	s, err := m.Create(KindTerminal, "sh", "", "", Options{StartupMessage: StartupMessage{Enabled: true, Message: "ignored"}, Args: []string{"--x"}})
	if err != nil {
		t.Fatal(err)
	}
	if v := s.View(); v.Status != StatusIdle || v.Args != nil || v.StartupMessage != (StartupMessage{}) {
		t.Errorf("a new terminal: %+v", v)
	}
	// A claude typed there reaches the tab (inshell.go).
	s.write([]byte("echo hook=[$CLAUDE_MUX_HOOK]\n"))
	waitFor(t, "the echo", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return strings.Contains(string(s.scrollback), "hook=[http://127.0.0.1:1/hook/t/"+s.ID+"]")
	})
}

// A rename typed by a tab whose process is ours is cleared once claude
// reports the name back.
func TestFollowNameClearsOurPendingName(t *testing.T) {
	m, s := catTab(t, KindClaude, StatusWorking)
	s.mu.Lock()
	s.pendingName, s.Name = "new", "new"
	pid := s.proc.Pid()
	s.mu.Unlock()
	m.followName(pid, "new")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pendingName != "" {
		t.Errorf("pending name %q after claude reported it", s.pendingName)
	}
}
