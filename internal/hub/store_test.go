package hub

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/askolesov/claude-mux/internal/migrate"
)

// v0.7.0 to v0.7.15 wrote version 2, with the resume default kept apart
// for the backends' upgrade, which is gone now.
const hubV2 = `{
  "version": 2,
  "settings": {
    "checkUpdates": false,
    "everyDays": 3,
    "page": {"version": 1, "theme": "dark", "tabRows": "two",
      "lastCwd": {"devbox": "~/src", "local": "~/work", "gone": "/srv"},
      "lastUrl": {"devbox": "http://localhost:5173"}}
  },
  "environments": [
    {"name": "devbox", "kind": "ssh", "target": "devbox"},
    {"name": "local", "kind": "local"}
  ],
  "update": {"lastCheck": "2026-10-28T00:00:00Z"},
  "resumeDefault": {"enabled": true, "message": "restarted"}
}`

func TestStoreReadsV2(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), []byte(hubV2), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := st.get()
	if s.Version != 3 || s.Settings.CheckUpdates || s.Settings.EveryDays != 3 || !strings.Contains(string(s.Settings.Page), `"theme":"dark"`) {
		t.Errorf("version %d, settings %+v", s.Version, s.Settings)
	}
	if len(s.Environments) != 2 || s.Environments[0].Name != "devbox" || s.Update.LastCheck.IsZero() {
		t.Errorf("environments %+v, update %+v", s.Environments, s.Update)
	}
	// 2 → 3: every environment has an id, local "local", and the page's
	// last directory and address follow the names to the ids.
	devbox := s.Environments[0].ID
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(devbox) || s.Environments[1].ID != localID {
		t.Errorf("ids %+v", s.Environments)
	}
	var page struct {
		LastCwd map[string]string `json:"lastCwd"`
		LastURL map[string]string `json:"lastUrl"`
	}
	if err := json.Unmarshal(s.Settings.Page, &page); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(page.LastCwd, map[string]string{devbox: "~/src", localID: "~/work"}) ||
		!maps.Equal(page.LastURL, map[string]string{devbox: "http://localhost:5173"}) {
		t.Errorf("page %s", s.Settings.Page)
	}
	st.change(func(*hubState) {})
	if saved := mustReadFile(t, filepath.Join(dir, "hub.json")); strings.Contains(saved, "resumeDefault") {
		t.Errorf("hub.json %s", saved)
	}
}

// Before v0.7.0 (versions 0 and 1) the steps are gone: the hub refuses to
// start, says what to do, and leaves the file as it was.
func TestStoreRefusesTooOld(t *testing.T) {
	for _, data := range []string{
		`{"checkUpdates":false,"everyDays":3,"skip":"v0.3.1"}`,
		`{"version":1,"settings":{"checkUpdates":true,"everyDays":1,"resume":{"enabled":true,"message":"restarted"}},"environments":[{"name":"local","kind":"local"}],"update":{}}`,
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "hub.json")
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := openStore(dir)
		var old *migrate.TooOldError
		if !errors.As(err, &old) || !strings.Contains(err.Error(), "older than v0.7.0") || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: %v", data, err)
		}
		if mustReadFile(t, path) != data {
			t.Error("a refused file changed")
		}
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestStoreRefusesNewer(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), []byte(`{"version":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openStore(dir); err == nil {
		t.Error("opened a file from a newer version")
	}
}

func TestStoreAddsLocal(t *testing.T) {
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := st.get()
	if envs := s.Environments; len(envs) != 1 || envs[0].Kind != KindLocal {
		t.Errorf("environments %+v", envs)
	}
	if envs := s.Environments; envs[0].ID != localID || envs[0].Name != "local" {
		t.Errorf("local %+v", envs[0])
	}
	if !s.Settings.CheckUpdates || s.Settings.EveryDays != 1 || s.Version != 3 {
		t.Errorf("settings %+v", s.Settings)
	}
}

func TestStoreKeepsLocalWhereMoved(t *testing.T) {
	dir := t.TempDir()
	data := `{"version":2,"settings":{"checkUpdates":true,"everyDays":1},"environments":[{"name":"devbox","kind":"ssh","target":"devbox"},{"name":"local","kind":"local"}],"update":{}}`
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if envs := st.get().Environments; len(envs) != 2 || envs[1].Kind != KindLocal {
		t.Errorf("environments %+v", envs)
	}
}

func TestStoreWritesBack(t *testing.T) {
	dir := t.TempDir()
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 10, 27, 14, 20, 0, 0, time.UTC)
	st.change(func(s *hubState) { s.Update.LastCheck = when })
	again, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !again.get().Update.LastCheck.Equal(when) {
		t.Errorf("got %+v", again.get().Update)
	}
}
