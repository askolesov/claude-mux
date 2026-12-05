package migrate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpgrade(t *testing.T) {
	var ran []int
	// The chain starts at version 2: the steps before it were dropped.
	c := Chain{First: 2, Steps: []Step{
		func(d map[string]any) error { ran = append(ran, 2); d["a"] = 1; return nil },
		func(d map[string]any) error { ran = append(ran, 3); d["b"] = d["a"]; return nil },
	}}
	out, changed, err := Upgrade([]byte(`{"version":2,"x":true}`), c)
	if err != nil || !changed {
		t.Fatal(err, changed)
	}
	var doc map[string]any
	_ = json.Unmarshal(out, &doc)
	if Version(doc) != 4 || doc["b"] != float64(1) || len(ran) != 2 {
		t.Errorf("doc %v, ran %v", doc, ran)
	}

	ran = nil
	if _, changed, _ := Upgrade([]byte(`{"version":3,"a":5}`), c); !changed || len(ran) != 1 || ran[0] != 3 {
		t.Errorf("from 3 ran %v", ran)
	}
	if _, changed, _ := Upgrade([]byte(`{"version":4}`), c); changed {
		t.Error("a current file changed")
	}
	if _, _, err := Upgrade([]byte(`{"version":5}`), c); !errors.Is(err, ErrNewer) {
		t.Errorf("newer: %v", err)
	}
	var old *TooOldError
	for _, data := range []string{`{"version":1}`, `{}`} {
		if _, _, err := Upgrade([]byte(data), c); !errors.As(err, &old) {
			t.Errorf("%s: %v", data, err)
		}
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

func TestLoadKeepsABackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.json")
	c := Chain{First: 1, Steps: []Step{func(d map[string]any) error { d["new"] = true; return nil }}}
	_ = os.WriteFile(path, []byte(`{"version":1}`), 0o600)
	if _, changed, err := Load(path, c); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if kept, _ := os.ReadFile(path + ".v1.bak"); string(kept) != `{"version":1}` {
		t.Errorf("backup %q", kept)
	}
}

func TestLoadNewerFallsBackToItsBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.json")
	c := Chain{First: 1}
	_ = os.WriteFile(path, []byte(`{"version":2,"new":true}`), 0o600)
	if _, _, err := Load(path, c); !errors.Is(err, ErrNewer) {
		t.Fatalf("no backup: %v", err)
	}
	_ = os.WriteFile(path+".v1.bak", []byte(`{"version":1,"old":true}`), 0o600)
	data, _, err := Load(path, c)
	if err != nil || string(data) != `{"version":1,"old":true}` {
		t.Fatalf("%s %v", data, err)
	}
	if kept, _ := os.ReadFile(path + ".newer"); string(kept) != `{"version":2,"new":true}` {
		t.Errorf("newer file: %s", kept)
	}
	// The copy is the file now, even if nothing saves it before the next
	// start: that start reads it, not nothing.
	if now, _ := os.ReadFile(path); string(now) != `{"version":1,"old":true}` {
		t.Errorf("the file after going back: %q", now)
	}
	again, _, err := Load(path, c)
	if err != nil || string(again) != `{"version":1,"old":true}` {
		t.Errorf("the next start: %s %v", again, err)
	}
}

func TestLoadRefusesTooOld(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.json")
	_ = os.WriteFile(path, []byte(`{"version":1}`), 0o600)
	_, _, err := Load(path, Chain{First: 2})
	var old *TooOldError
	if !errors.As(err, &old) || old.Path != path || old.Version != 1 {
		t.Fatalf("%v", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "older than v0.7.0") || !strings.Contains(msg, "delete "+path) {
		t.Errorf("message %q", msg)
	}
	if data, _ := os.ReadFile(path); string(data) != `{"version":1}` {
		t.Errorf("a refused file changed: %q", data)
	}
}
