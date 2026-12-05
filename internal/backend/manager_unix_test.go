//go:build !windows

package backend

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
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

// holderShell makes terminal tabs run a shell that leaves a process holding
// its terminal in a session of its own (`setsid … &`, a server started with
// `&` and disown), then runs rest. On Linux the terminal's output never ends
// while that process lives, so only the shell's own exit can say it ended.
func holderShell(t *testing.T, rest string) {
	t.Helper()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "holder.pid")
	shellOverride = filepath.Join(dir, "sh")
	script := "#!/bin/sh\nsetsid sleep 600 &\necho $! > " + pidFile + "\n" + rest + "\n"
	if err := os.WriteFile(shellOverride, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		shellOverride = ""
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
}

// A tab whose shell exited is exited, even while a process it left behind
// still holds its terminal; and a Restart brings it back.
func TestExitWhileTerminalHeld(t *testing.T) {
	// The sleep lets the holder leave the shell's session first: the
	// shell's exit hangs up whatever is still in it.
	holderShell(t, "sleep 0.5; echo bye; exit 3")
	m := newTestManager(t)
	s, err := m.Create(KindTerminal, "sh", "", "", Options{})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the exit", func() bool { return !s.running() && s.View().Status == StatusExited })
	s.mu.Lock()
	out := string(s.scrollback)
	s.mu.Unlock()
	if !strings.Contains(out, "bye") {
		t.Errorf("the shell's last output %q is lost", out)
	}
	if err := m.Start(s.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the exit after a start", func() bool { return !s.running() && s.View().Status == StatusExited })
}

// Shutdown (the hub quitting, or its connection dropping) returns while a
// process a tab left behind still holds its terminal: else the backend
// never exits and keeps its lock, and the next connect is refused.
func TestShutdownWhileTerminalHeld(t *testing.T) {
	holderShell(t, "exec sleep 600")
	m := newTestManager(t)
	s, err := m.Create(KindTerminal, "sh", "", "", Options{})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // the holder is up
	done := make(chan struct{})
	go func() { m.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown still waiting after 5 s")
	}
	if s.running() {
		t.Error("the tab's process runs after Shutdown")
	}
}
