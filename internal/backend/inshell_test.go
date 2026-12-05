package backend

import (
	"strings"
	"testing"
	"time"
)

func TestIsClaude(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"claude"}, true},
		{[]string{"/Users/a/.local/bin/claude", "--resume"}, true},
		{[]string{"/bin/sh", "/home/a/bin/claude", "-c"}, true},
		{[]string{"node", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, true},
		{[]string{"vim", "claude"}, false}, // only the program or its script
		{[]string{"make", "test", "claude"}, false},
		{nil, false},
	} {
		if got := isClaude(c.args); got != c.want {
			t.Errorf("%q: %v", c.args, got)
		}
	}
}

func TestClaudeInTerminalWithoutHooks(t *testing.T) {
	s := &Session{SavedTab: SavedTab{ID: "t", Kind: KindTerminal}, status: StatusIdle, startedAt: time.Now().Add(-time.Minute)}
	m := &Manager{sessions: []*Session{s}}
	s.fgPgid, s.fgClaude = 42, true // read once for pgid 42
	s.lastOutput = time.Now()
	m.followForeground(s, fgRunning, 42)
	if v := s.View(); !v.RunsClaude || v.Status != StatusWorking {
		t.Fatalf("printing: %+v", v)
	}
	s.lastOutput = time.Now().Add(-time.Minute)
	m.followForeground(s, fgRunning, 42)
	if v := s.View(); v.Status != StatusReady || !v.Unseen {
		t.Fatalf("quiet: %+v", v)
	}
	m.followForeground(s, fgPrompt, 0)
	if v := s.View(); v.RunsClaude || v.Status != StatusIdle {
		t.Fatalf("back at the prompt: %+v", v)
	}
}

func TestClaudeInTerminalHooksWin(t *testing.T) {
	s := &Session{SavedTab: SavedTab{ID: "t", Kind: KindTerminal}, status: StatusNeedsYou, runsClaude: true, hooked: true, fgPgid: 42}
	m := &Manager{sessions: []*Session{s}}
	m.followForeground(s, fgRunning, 42)
	if v := s.View(); v.Status != StatusNeedsYou {
		t.Errorf("output guessing overrode the hooks: %+v", v)
	}
}

func TestTabEnv(t *testing.T) {
	m := &Manager{hookURL: "http://h", hooksFile: "/s/hooks.json", exe: "/b/claude-mux-backend", plugin: "/s/plugin"}
	env := strings.Join(m.tabEnv("t1"), "\n")
	for _, want := range []string{"CLAUDE_MUX_ID=t1", "CLAUDE_MUX_HOOK=http://h/t1", "CLAUDE_MUX_HOOKS=/s/hooks.json", "CLAUDE_MUX_BIN=/b/claude-mux-backend", "CLAUDE_MUX_PLUGIN=/s/plugin"} {
		if !strings.Contains(env, want) {
			t.Errorf("no %s in %s", want, env)
		}
	}
	if strings.Contains(env, "PATH") || strings.Contains(env, "ZDOTDIR") {
		t.Errorf("the shell's own setup changed: %s", env)
	}
}
