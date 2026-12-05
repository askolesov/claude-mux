package backend

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/askolesov/claude-mux/internal/migrate"
)

// loadState writes backend.json into a fresh state directory and loads it.
func loadState(t *testing.T, data string) (*Manager, string, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "backend.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &Manager{stateFile: filepath.Join(dir, "backend.json")}
	return m, dir, m.load()
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// v0.7.0 to v0.7.15: version 2, every tab runs claude, its conversation is
// claudeSessionId, and its startup message is resume and resumeMessage. As
// v0.7.0 wrote it.
const stateV2 = `{
  "version": 2,
  "sessions": [
    {
      "id": "a",
      "name": "ops",
      "parent": "g1",
      "order": "V",
      "cwd": "/w",
      "args": ["--chrome"],
      "claudeSessionId": "abc",
      "resume": "custom",
      "resumeMessage": "restart the watcher"
    },
    {
      "id": "b",
      "name": "notes",
      "order": "k",
      "cwd": "/w",
      "resume": "off",
      "resumeMessage": "kept"
    }
  ],
  "groups": [
    {
      "id": "g1",
      "name": "watch",
      "order": "V"
    }
  ]
}`

func TestMigrateV2(t *testing.T) {
	m, dir, err := loadState(t, stateV2)
	if err != nil {
		t.Fatal(err)
	}
	a, b := m.sessions[0], m.sessions[1]
	if a.Kind != KindClaude || b.Kind != KindClaude {
		t.Errorf("kinds %q %q, want claude", a.Kind, b.Kind)
	}
	if a.AgentSessionID != "abc" || b.AgentSessionID != "" || a.Parent != "g1" || len(a.Args) != 1 {
		t.Errorf("tabs %+v %+v", a.SavedTab, b.SavedTab)
	}
	if a.StartupMessage != (StartupMessage{Enabled: true, Message: "restart the watcher"}) || b.StartupMessage != (StartupMessage{Message: "kept"}) {
		t.Errorf("startup messages %+v %+v", a.StartupMessage, b.StartupMessage)
	}
	if len(m.groups) != 1 || m.groups[0].Name != "watch" {
		t.Errorf("groups %+v", m.groups)
	}
	if _, err := os.Stat(filepath.Join(dir, "backend.json.v2.bak")); err != nil {
		t.Errorf("no backup: %v", err)
	}
	saved := mustRead(t, filepath.Join(dir, "backend.json"))
	if !strings.Contains(saved, `"version": 4`) || strings.Contains(saved, "claudeSessionId") || strings.Contains(saved, `"resume"`) {
		t.Errorf("saved %s", saved)
	}
}

// v0.8.0-rc.1 and rc.2: version 3, tabs of kinds, the startup message still
// resume and resumeMessage.
const stateV3 = `{"version":3,"sessions":[
	{"id":"a","kind":"claude","name":"ops","order":"V","cwd":"/w","agentSessionId":"abc","resume":"custom","resumeMessage":"go on"},
	{"id":"b","kind":"terminal","name":"sh","order":"k","cwd":"/w","resume":"off"},
	{"id":"c","kind":"browser","name":"docs","order":"s","cwd":"","url":"http://localhost:3000/"}],"groups":[]}`

func TestMigrateV3(t *testing.T) {
	m, _, err := loadState(t, stateV3)
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := m.sessions[0], m.sessions[1], m.sessions[2]
	if a.StartupMessage != (StartupMessage{Enabled: true, Message: "go on"}) || a.AgentSessionID != "abc" {
		t.Errorf("claude %+v", a.SavedTab)
	}
	if b.StartupMessage != (StartupMessage{}) || c.StartupMessage != (StartupMessage{}) || c.URL != "http://localhost:3000/" {
		t.Errorf("terminal %+v, browser %+v", b.SavedTab, c.SavedTab)
	}
}

// Before v0.7.0 (versions 0 and 1) the steps are gone: the backend refuses
// the file, says what to do, and leaves it as it was.
func TestRefuseTooOld(t *testing.T) {
	for _, data := range []string{
		`{"sessions":[{"id":"a","name":"ops","cwd":"/w","group":"watch"}]}`,
		`{"version":1,"sessions":[{"id":"a","name":"ops","cwd":"/w","order":"V"}],"groups":[]}`,
	} {
		_, dir, err := loadState(t, data)
		var old *migrate.TooOldError
		if !errors.As(err, &old) || !strings.Contains(err.Error(), "older than v0.7.0") {
			t.Errorf("%s: %v", data, err)
		}
		if mustRead(t, filepath.Join(dir, "backend.json")) != data {
			t.Error("a refused file changed")
		}
	}
}

func TestRefuseNewer(t *testing.T) {
	if _, _, err := loadState(t, `{"version":99,"sessions":[]}`); !errors.Is(err, migrate.ErrNewer) {
		t.Errorf("loaded a file from a newer version: %v", err)
	}
}

// After going back from a newer version, the copy from before the update is
// backend.json again, even if the backend quits before it saves anything.
func TestLoadAfterGoingBack(t *testing.T) {
	cur := `{"version":4,"sessions":[{"id":"a","kind":"claude","name":"ops","order":"V","cwd":"/w"}],"groups":[]}`
	m, dir, err := loadState(t, `{"version":99,"sessions":[]}`)
	if !errors.Is(err, migrate.ErrNewer) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "backend.json.v4.bak"), []byte(cur), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.load(); err != nil || len(m.sessions) != 1 {
		t.Fatalf("%v %+v", err, m.sessions)
	}
	again := &Manager{stateFile: m.stateFile}
	if err := again.load(); err != nil || len(again.sessions) != 1 || again.sessions[0].Name != "ops" {
		t.Errorf("the next start: %v %+v", err, again.sessions)
	}
}
