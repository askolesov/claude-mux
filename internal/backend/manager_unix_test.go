//go:build !windows

package backend

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// Starts that race (Enter twice on a dead tab, two windows) run one process:
// the others are told it is running.
func TestStartAtOnceRunsOneProcess(t *testing.T) {
	dir := t.TempDir()
	launches := filepath.Join(dir, "launches")
	shellOverride = filepath.Join(dir, "sh")
	if err := os.WriteFile(shellOverride, []byte("#!/bin/sh\necho x >> "+launches+"\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shellOverride = "" })
	m := newTestManager(t)
	s, err := m.Create(KindTerminal, "sh", "", "", Options{})
	if err != nil {
		t.Fatal(err)
	}
	s.kill()
	waitFor(t, "the exit", func() bool { return !s.running() })
	_ = os.Remove(launches)

	errs := make([]error, 8)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = m.Start(s.ID) })
	}
	wg.Wait()
	started := 0
	for _, err := range errs {
		switch {
		case err == nil:
			started++
		case !errors.Is(err, errRunning):
			t.Errorf("a Start failed: %v", err)
		}
	}
	if started != 1 {
		t.Errorf("%d Starts ran a process, want 1", started)
	}
	count := func() int {
		out, _ := os.ReadFile(launches)
		return strings.Count(string(out), "x")
	}
	waitFor(t, "the process", func() bool { return count() > 0 })
	time.Sleep(500 * time.Millisecond) // time for a second one to show up
	if n := count(); n != 1 {
		t.Errorf("%d processes ran, want 1", n)
	}
}

// A Restart whose process takes a moment to exit, then a Shutdown (the hub
// quitting): the old process exiting must not start a new one that Shutdown
// would wait on forever.
func TestShutdownDuringRestart(t *testing.T) {
	dir := t.TempDir()
	shellOverride = filepath.Join(dir, "sh")
	t.Cleanup(func() { shellOverride = "" })
	// It takes a second to exit after the hangup, like a busy program.
	script := "#!/bin/sh\ntrap 'sleep 1; exit 0' HUP\nwhile :; do sleep 0.1; done\n"
	if err := os.WriteFile(shellOverride, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	m := newTestManager(t)
	s, err := m.Create(KindTerminal, "sh", "", "", Options{})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // the trap is set
	if err := m.Restart(s.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { m.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		s.mu.Lock()
		if s.proc != nil {
			s.proc.Kill()
		}
		s.mu.Unlock()
		t.Fatal("Shutdown still waiting after 10 s")
	}
	if s.running() {
		t.Error("a process runs after Shutdown")
	}
	// Nothing starts any more: not the tab, not a new one.
	if err := m.Start(s.ID); !errors.Is(err, errClosing) {
		t.Errorf("Start after Shutdown: %v", err)
	}
	if _, err := m.Create(KindTerminal, "sh2", "", "", Options{}); !errors.Is(err, errClosing) {
		t.Errorf("Create after Shutdown: %v", err)
	}
	if n := len(m.List()); n != 1 {
		t.Errorf("%d tabs after a refused Create", n)
	}
}
