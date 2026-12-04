package migrate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUpgrade(t *testing.T) {
	var ran []int
	steps := []Step{
		func(d map[string]any) error { ran = append(ran, 0); d["a"] = 1; return nil },
		func(d map[string]any) error { ran = append(ran, 1); d["b"] = d["a"]; return nil },
	}
	out, changed, err := Upgrade([]byte(`{"x":true}`), steps)
	if err != nil || !changed {
		t.Fatal(err, changed)
	}
	var doc map[string]any
	_ = json.Unmarshal(out, &doc)
	if Version(doc) != 2 || doc["b"] != float64(1) || len(ran) != 2 {
		t.Errorf("doc %v, ran %v", doc, ran)
	}

	ran = nil
	if _, changed, _ := Upgrade([]byte(`{"version":1,"a":5}`), steps); !changed || len(ran) != 1 || ran[0] != 1 {
		t.Errorf("from 1 ran %v", ran)
	}
	if _, changed, _ := Upgrade([]byte(`{"version":2}`), steps); changed {
		t.Error("a current file changed")
	}
	if _, _, err := Upgrade([]byte(`{"version":3}`), steps); !errors.Is(err, ErrNewer) {
		t.Errorf("newer: %v", err)
	}
}

func TestSave(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Save(path, map[string]int{"version": 2}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "{\n  \"version\": 2\n}" {
		t.Errorf("got %q, %v", data, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("left behind: %v", entries)
	}
	if err := Save(path, func() {}); err == nil {
		t.Error("saved what JSON can't hold")
	}
}

func TestLoadNewerFallsBackToItsBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.json")
	steps := []Step{func(map[string]any) error { return nil }}
	_ = os.WriteFile(path, []byte(`{"version":2,"new":true}`), 0o600)
	if _, _, err := Load(path, steps); !errors.Is(err, ErrNewer) {
		t.Fatalf("no backup: %v", err)
	}
	_ = os.WriteFile(path+".v1.bak", []byte(`{"version":1,"old":true}`), 0o600)
	data, _, err := Load(path, steps)
	if err != nil || string(data) != `{"version":1,"old":true}` {
		t.Fatalf("%s %v", data, err)
	}
	if kept, _ := os.ReadFile(path + ".newer"); string(kept) != `{"version":2,"new":true}` {
		t.Errorf("newer file: %s", kept)
	}
}
