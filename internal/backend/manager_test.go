package backend

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newTestManager is a manager with no saved state, its tabs in dir.
func newTestManager(t *testing.T) *Manager {
	t.Helper()
	dir := t.TempDir()
	m := &Manager{stateFile: dir + "/backend.json", defaultCwd: dir, hookURL: "http://127.0.0.1:1/hook/t"}
	t.Cleanup(m.Shutdown)
	return m
}

func TestCreateRejectsUnknownKind(t *testing.T) {
	m := &Manager{defaultCwd: t.TempDir()}
	if _, err := m.Create("shell", "x", "", "", Options{}); err == nil {
		t.Error("made a tab of an unknown kind")
	}
	if len(m.sessions) != 0 {
		t.Errorf("sessions %+v", m.sessions)
	}
}

// A new tab's name follows the same rule as a renamed one's (checkName).
func TestCreateChecksTheName(t *testing.T) {
	m := newTestManager(t)
	if _, err := m.Create(KindBrowser, "two\nlines", "", "", Options{URL: "example.com"}); err == nil {
		t.Error("took a name of two lines")
	}
	s, err := m.Create(KindBrowser, "  docs  ", "", "", Options{URL: "example.com"})
	if err != nil || s.View().Name != "docs" {
		t.Errorf("%v %+v", err, s)
	}
	if s, err := m.Create(KindBrowser, " ", "", "", Options{URL: "example.com"}); err != nil || s.View().Name != "example.com" {
		t.Errorf("no name: %v %+v", err, s)
	}
}

func TestBrowserTabKeepsItsAddressOnly(t *testing.T) {
	m := newTestManager(t)
	s, err := m.Create(KindBrowser, "", "", "", Options{URL: "localhost:3000/app", Cwd: "/nope", Args: []string{"-x"}})
	if err != nil {
		t.Fatal(err)
	}
	v := s.View()
	if v.URL != "http://localhost:3000/app" || v.Name != "localhost:3000" || v.Cwd != "" || v.Args != nil || v.Status != StatusIdle {
		t.Errorf("%+v", v)
	}
	if _, err := m.Create(KindBrowser, "", "", "", Options{URL: "ftp://x"}); err == nil {
		t.Error("took an ftp address")
	}
	if err := m.Configure(s.ID, Options{URL: "https://example.com"}); err != nil || s.View().URL != "https://example.com" {
		t.Errorf("%v %q", err, s.View().URL)
	}
}

// A name claude reports for another tab's process leaves this tab's pending
// rename alone, even when it is the same name.
func TestFollowNameKeepsAnotherTabsPendingName(t *testing.T) {
	s := &Session{SavedTab: SavedTab{ID: "t", Kind: KindClaude, Name: "builder"}, pendingName: "builder"}
	m := &Manager{sessions: []*Session{s}}
	m.followName(4242, "builder")
	if s.pendingName != "builder" {
		t.Errorf("pending name %q, want builder", s.pendingName)
	}
}

// Claude keeps its transcripts under $CLAUDE_CONFIG_DIR when that is set.
func TestHasConversationFollowsClaudeConfigDir(t *testing.T) {
	home, config := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	write := func(dir, sid string) {
		t.Helper()
		project := filepath.Join(dir, "projects", "-work")
		if err := os.MkdirAll(project, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(project, sid+".jsonl"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(home, ".claude"), "in-home")
	write(config, "in-config")

	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if !hasConversation("in-home") || hasConversation("in-config") {
		t.Error("without CLAUDE_CONFIG_DIR: want ~/.claude's transcripts only")
	}
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	if !hasConversation("in-config") || hasConversation("in-home") {
		t.Error("with CLAUDE_CONFIG_DIR: want its transcripts only")
	}
}

// Shutdown stops waiting on a tab that never finishes: the backend must
// still exit and free its lock.
func TestShutdownGivesUp(t *testing.T) {
	shutdownGrace = 100 * time.Millisecond
	t.Cleanup(func() { shutdownGrace = 6 * time.Second })
	m := newTestManager(t)
	s, err := m.Create(KindBrowser, "", "", "", Options{URL: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.starting = true // a Start that never ends
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { m.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown still waiting after 5 s")
	}
}
