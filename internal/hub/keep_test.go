package hub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestKeptAndPrune(t *testing.T) {
	dir := t.TempDir()
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	u := newUpdater(st, dir, "v0.9.2", func() {})
	day := 24 * time.Hour
	now := time.Now()
	for i, v := range []string{"v0.8.0", "v0.9.0", "v0.9.1", "v0.9.2"} {
		d := filepath.Join(u.keepDir, v)
		_ = os.MkdirAll(d, 0o700)
		data, _ := json.Marshal(Kept{Version: v, Installed: now.Add(time.Duration(i-4) * day)})
		_ = os.WriteFile(filepath.Join(d, "kept.json"), data, 0o600)
	}
	got := u.kept()
	if len(got) != 3 || got[0].Version != "v0.9.1" || got[2].Version != "v0.8.0" {
		t.Fatalf("kept %+v", got)
	}
	u.prune("v0.9.3") // after updating to v0.9.3: the two newest stay
	got = u.keptAll()
	if len(got) != 2 || got[0].Version != "v0.9.2" || got[1].Version != "v0.9.1" {
		t.Errorf("after prune %+v", got)
	}
	if err := u.Install("v0.7.0", func(string) {}); err == nil {
		t.Error("went back to a version that isn't kept")
	}
}

func TestNotesLines(t *testing.T) {
	got := notesLines("## What's new\n\n- Browser tabs\n* Sidebar resize\n- third\n", 2)
	if len(got) != 2 || got[0] != "Browser tabs" || got[1] != "Sidebar resize" {
		t.Errorf("%q", got)
	}
}
