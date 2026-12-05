// Package migrate reads and writes claude-mux's state files and keeps them
// readable across versions. Each file carries a "version"; each change to
// its shape is a numbered step that upgrades the JSON from one version to
// the next. A file from v0.7.0 or later upgrades to the current version; an
// older one, and one from a newer release, is refused rather than
// overwritten.
package migrate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/askolesov/claude-mux/internal/fsutil"
)

// A Step upgrades a document by one version, in place.
type Step func(doc map[string]any) error

// Chain is how one kind of file upgrades: First is the version v0.7.0 wrote,
// the oldest still read, and Steps[i] upgrades version First+i to the next.
// The steps before First were dropped, which is why the numbering starts
// there. Never remove or change a step once released: add the next one.
type Chain struct {
	First int
	Steps []Step
}

// Version is the version the chain upgrades to, the current one.
func (c Chain) Version() int { return c.First + len(c.Steps) }

// ErrNewer is the error for a file a newer claude-mux wrote.
var ErrNewer = errors.New("written by a newer claude-mux; update this one")

// TooOldError is the error for a file written before v0.7.0, whose steps
// are gone. Path is "" for a document that isn't read from a file.
type TooOldError struct {
	Path    string
	Version int
}

func (e *TooOldError) Error() string {
	file := e.Path
	if file == "" {
		file = "the file"
	}
	return fmt.Sprintf("%s was written by a claude-mux older than v0.7.0 (version %d); start v0.7.x once first, which upgrades it, or delete %s",
		file, e.Version, file)
}

// Upgrade brings data up to c.Version() and returns it, and whether it
// changed. A document without a version is version 0.
func Upgrade(data []byte, c Chain) ([]byte, bool, error) {
	doc := map[string]any{}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, false, err
	}
	v := Version(doc)
	switch {
	case v > c.Version():
		return nil, false, fmt.Errorf("version %d: %w", v, ErrNewer)
	case v < c.First:
		return nil, false, &TooOldError{Version: v}
	case v == c.Version():
		return data, false, nil
	}
	for ; v < c.Version(); v++ {
		if err := c.Steps[v-c.First](doc); err != nil {
			return nil, false, fmt.Errorf("upgrading from version %d: %w", v, err)
		}
	}
	doc["version"] = c.Version()
	out, err := json.Marshal(doc)
	return out, true, err
}

// Version is a document's version, 0 for none.
func Version(doc map[string]any) int {
	v, _ := doc["version"].(float64)
	return int(v)
}

// Load reads path and upgrades it, saying whether it did; the caller then
// writes the upgraded file back. The old one is kept as path.v<version>.bak
// first, so a step that went wrong loses nothing. A missing file is nil.
//
// A file a newer claude-mux wrote, after going back to an earlier version
// (Settings › Updates), is read from the copy that newer one kept when it
// upgraded the file, path.v<c.Version()>.bak: what was there before the
// update. That copy takes the file's place at once, so a start that quits
// before its first save still finds it; the newer file is kept as
// path.newer.
func Load(path string, c Chain) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	out, changed, err := Upgrade(data, c)
	if errors.Is(err, ErrNewer) {
		if old, rerr := os.ReadFile(fmt.Sprintf("%s.v%d.bak", path, c.Version())); rerr == nil {
			out, changed, err = Upgrade(old, c)
			if err == nil {
				err = fsutil.WriteBytes(path+".newer", 0o600, data)
			}
			if err == nil {
				err = fsutil.WriteBytes(path, 0o600, out)
			}
			if err != nil {
				return nil, false, fmt.Errorf("%s: going back to the copy from before the update: %w", path, err)
			}
			return out, changed, nil
		}
	}
	var old *TooOldError
	if errors.As(err, &old) {
		old.Path = path
		return nil, false, old
	}
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", path, err)
	}
	if changed {
		var doc map[string]any
		_ = json.Unmarshal(data, &doc)
		if err := fsutil.WriteBytes(fmt.Sprintf("%s.v%d.bak", path, Version(doc)), 0o600, data); err != nil {
			return nil, false, err
		}
	}
	return out, changed, nil
}

// Save writes v to path as indented JSON, whole or not at all
// (fsutil.WriteFile).
func Save(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteBytes(path, 0o600, data)
}

// List reads doc[key] as a list of objects; a missing key is an empty list.
func List(doc map[string]any, key string) []map[string]any {
	raw, _ := doc[key].([]any)
	var out []map[string]any
	for _, x := range raw {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// SetList stores a list of objects as doc[key].
func SetList(doc map[string]any, key string, list []map[string]any) {
	raw := make([]any, len(list))
	for i, m := range list {
		raw[i] = m
	}
	doc[key] = raw
}
