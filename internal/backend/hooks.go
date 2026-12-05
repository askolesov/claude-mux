package backend

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/askolesov/claude-mux/internal/fsutil"
)

// hookEvents are the Claude Code hook events that move a session's status.
var hookEvents = []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Notification", "Stop", "SessionEnd"}

// writeHookSettings writes the settings file passed to every claude the
// manager starts: each hook event runs this backend's binary as `hook`,
// which posts the payload back to the backend (see Hook).
func writeHookSettings(path, exe string) error {
	// Claude runs hooks with sh, Git Bash on Windows, which takes C:/… paths.
	cmd := shellQuote(filepath.ToSlash(exe)) + " hook"
	hooks := map[string]any{}
	for _, e := range hookEvents {
		hooks[e] = []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": cmd}}}}
	}
	data, err := json.MarshalIndent(map[string]any{"hooks": hooks}, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteBytes(path, 0o600, data)
}

// shellQuote wraps s in single quotes. A quote inside becomes '\” (close,
// escaped quote, reopen), which sh, zsh and fish all read the same way.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Hook is the hook command: it posts the hook's payload, read on stdin, to
// the address its backend gave the session in CLAUDE_MUX_HOOK. It never
// fails the hook: a backend that is gone just misses the event.
func Hook() {
	url := os.Getenv("CLAUDE_MUX_HOOK")
	payload, err := io.ReadAll(os.Stdin)
	if url == "" || err != nil {
		return
	}
	client := &http.Client{Timeout: 2 * time.Second}
	if res, err := client.Post(url, "application/json", bytes.NewReader(payload)); err == nil {
		_ = res.Body.Close()
	}
}

// HookPayload is the part of a hook's stdin the backend reads.
type HookPayload struct {
	Event            string `json:"hook_event_name"`
	SessionID        string `json:"session_id"`
	Source           string `json:"source"` // SessionStart's: startup, resume, clear…
	NotificationType string `json:"notification_type"`
}

// ApplyHook moves a session's status for one hook event. The hook address
// is inherited, so a claude the tab's own claude runs (or one typed into
// it) posts here too: once the tab has its session, events of another one
// are ignored. The first SessionStart after a start names the session (a
// resumed one may come back under a new id), and so does a later one that
// isn't a fresh start: /clear, /resume or a fork inside the tab. A nested
// claude starts fresh ("startup").
//
// In a terminal the same holds for a claude typed there (inshell.go): its
// events make the tab Claude's, and its SessionEnd gives the tab back to the
// shell, after which the next claude typed there is the tab's.
func (m *Manager) ApplyHook(id string, p HookPayload) error {
	s, err := m.Get(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.Kind == KindBrowser {
		s.mu.Unlock()
		return nil
	}
	changedID := false
	if p.Event == "SessionStart" && (!s.started || p.Source != "startup") {
		s.started = true
		changedID = p.SessionID != "" && s.AgentSessionID != p.SessionID
		if changedID {
			s.AgentSessionID = p.SessionID
		}
	} else if s.AgentSessionID != "" && p.SessionID != "" && p.SessionID != s.AgentSessionID {
		s.mu.Unlock()
		return nil
	}
	if s.Kind == KindTerminal {
		if p.Event == "SessionEnd" {
			s.runsClaude, s.hooked, s.started, s.AgentSessionID = false, false, false, ""
			s.mu.Unlock()
			if s.setStatus(StatusIdle) {
				m.changes.Notify()
			}
			return nil
		}
		s.runsClaude, s.hooked = true, true
	}
	s.mu.Unlock()
	if changedID {
		m.save()
	}
	st := hookStatus(p)
	if st != "" && s.setStatus(st) {
		m.changes.Notify()
	}
	if st == StatusReady {
		m.sendRename(s)
	}
	return nil
}

// hookStatus is the status a hook event moves a Claude tab to, or "" for
// none.
func hookStatus(p HookPayload) Status {
	switch p.Event {
	case "SessionStart", "Stop":
		return StatusReady
	case "UserPromptSubmit", "PreToolUse", "PostToolUse":
		return StatusWorking
	case "Notification":
		if p.NotificationType == "permission_prompt" || p.NotificationType == "elicitation_dialog" {
			return StatusNeedsYou
		}
	case "SessionEnd":
		return StatusExited
	}
	return ""
}
