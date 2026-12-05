package backend

import (
	"testing"
	"time"
)

// hookTab is a manager with one tab of kind, as if its process had just
// started, with status st and session id sid.
func hookTab(kind Kind, st Status, sid string) (*Manager, *Session) {
	s := &Session{SavedTab: SavedTab{ID: "t", Kind: kind, AgentSessionID: sid}, status: st}
	return &Manager{sessions: []*Session{s}}, s
}

func TestApplyHookStatuses(t *testing.T) {
	for _, c := range []struct {
		event, note string
		want        Status
	}{
		{"SessionStart", "", StatusReady},
		{"UserPromptSubmit", "", StatusWorking},
		{"PreToolUse", "", StatusWorking},
		{"PostToolUse", "", StatusWorking},
		{"Notification", "permission_prompt", StatusNeedsYou},
		{"Notification", "idle_prompt", StatusWorking}, // unchanged
		{"Stop", "", StatusReady},
		{"SessionEnd", "", StatusExited},
	} {
		m, s := hookTab(KindClaude, StatusWorking, "")
		if err := m.ApplyHook("t", HookPayload{Event: c.event, SessionID: "u1", Source: "startup", NotificationType: c.note}); err != nil {
			t.Fatal(err)
		}
		if got := s.View().Status; got != c.want {
			t.Errorf("%s %s: %s, want %s", c.event, c.note, got, c.want)
		}
	}
}

func TestApplyHookFirstStartTakesAnyID(t *testing.T) {
	m, s := hookTab(KindClaude, StatusStarting, "old")
	_ = m.ApplyHook("t", HookPayload{Event: "SessionStart", SessionID: "new", Source: "resume"})
	if s.AgentSessionID != "new" {
		t.Errorf("id %q, want new", s.AgentSessionID)
	}
}

func TestApplyHookIgnoresOtherSession(t *testing.T) {
	m, s := hookTab(KindClaude, StatusStarting, "")
	_ = m.ApplyHook("t", HookPayload{Event: "SessionStart", SessionID: "a", Source: "startup"})
	_ = m.ApplyHook("t", HookPayload{Event: "UserPromptSubmit", SessionID: "a"})
	// A claude run inside the tab inherits its address.
	_ = m.ApplyHook("t", HookPayload{Event: "SessionStart", SessionID: "b", Source: "startup"})
	_ = m.ApplyHook("t", HookPayload{Event: "Stop", SessionID: "b"})
	if s.AgentSessionID != "a" || s.View().Status != StatusWorking {
		t.Errorf("another session moved the tab: id %q, %s", s.AgentSessionID, s.View().Status)
	}
	_ = m.ApplyHook("t", HookPayload{Event: "SessionStart", SessionID: "c", Source: "clear"})
	if s.AgentSessionID != "c" {
		t.Errorf("/clear's fresh session: id %q, want c", s.AgentSessionID)
	}
}

func TestApplyHookTerminalTakesClaude(t *testing.T) {
	m, s := hookTab(KindTerminal, StatusWorking, "")
	_ = m.ApplyHook("t", HookPayload{Event: "SessionStart", SessionID: "x", Source: "startup"})
	if v := s.View(); !v.RunsClaude || !v.Hooked || v.Status != StatusReady || v.AgentSessionID != "x" {
		t.Errorf("a claude typed in the terminal: %+v", v)
	}
	_ = m.ApplyHook("t", HookPayload{Event: "PreToolUse", SessionID: "x"})
	if s.View().Status != StatusWorking {
		t.Errorf("status %s", s.View().Status)
	}
	_ = m.ApplyHook("t", HookPayload{Event: "SessionEnd", SessionID: "x"})
	if v := s.View(); v.RunsClaude || v.Hooked || v.Status != StatusIdle || v.AgentSessionID != "" {
		t.Errorf("after claude ended: %+v", v)
	}
}

// A claude the terminal's claude runs (claude -p) inherits the tab's hook
// address: its events, its end above all, leave the tab to the outer one.
func TestApplyHookTerminalIgnoresNestedClaude(t *testing.T) {
	m, s := hookTab(KindTerminal, StatusIdle, "")
	_ = m.ApplyHook("t", HookPayload{Event: "SessionStart", SessionID: "outer", Source: "startup"})
	_ = m.ApplyHook("t", HookPayload{Event: "UserPromptSubmit", SessionID: "outer"})
	_ = m.ApplyHook("t", HookPayload{Event: "SessionStart", SessionID: "nested", Source: "startup"})
	_ = m.ApplyHook("t", HookPayload{Event: "Stop", SessionID: "nested"})
	_ = m.ApplyHook("t", HookPayload{Event: "SessionEnd", SessionID: "nested"})
	if v := s.View(); !v.RunsClaude || !v.Hooked || v.Status != StatusWorking || v.AgentSessionID != "outer" {
		t.Errorf("the nested claude moved the tab: %+v", v)
	}
	// The outer one ends; the next claude typed there is the tab's.
	_ = m.ApplyHook("t", HookPayload{Event: "SessionEnd", SessionID: "outer"})
	if v := s.View(); v.RunsClaude || v.Status != StatusIdle || v.AgentSessionID != "" {
		t.Errorf("after the outer claude ended: %+v", v)
	}
	_ = m.ApplyHook("t", HookPayload{Event: "SessionStart", SessionID: "second", Source: "startup"})
	if v := s.View(); !v.RunsClaude || v.Status != StatusReady || v.AgentSessionID != "second" {
		t.Errorf("a second claude: %+v", v)
	}
}

func TestApplyHookBrowserIgnored(t *testing.T) {
	m, s := hookTab(KindBrowser, StatusIdle, "")
	_ = m.ApplyHook("t", HookPayload{Event: "Stop", SessionID: "x"})
	if s.View().Status != StatusIdle {
		t.Errorf("a browser tab took a hook: %+v", s.View())
	}
}

// /resume inside a running tab switches it to another conversation: the tab
// follows it.
func TestApplyHookFollowsInSessionResume(t *testing.T) {
	m, s := hookTab(KindClaude, StatusStarting, "")
	_ = m.ApplyHook("t", HookPayload{Event: "SessionStart", SessionID: "a", Source: "startup"})
	_ = m.ApplyHook("t", HookPayload{Event: "SessionStart", SessionID: "b", Source: "resume"})
	_ = m.ApplyHook("t", HookPayload{Event: "UserPromptSubmit", SessionID: "b"})
	if s.AgentSessionID != "b" || s.View().Status != StatusWorking {
		t.Errorf("after /resume: id %q, %s", s.AgentSessionID, s.View().Status)
	}
}

func TestTerminalCommandFinishedIsUnseen(t *testing.T) {
	s := &Session{SavedTab: SavedTab{ID: "t", Kind: KindTerminal}, status: StatusIdle, startedAt: time.Now().Add(-time.Minute)}
	s.setStatus(StatusWorking)
	if s.View().Unseen {
		t.Fatal("unseen while the command runs")
	}
	s.setStatus(StatusIdle)
	if !s.View().Unseen {
		t.Error("a finished command isn't unseen")
	}
}
