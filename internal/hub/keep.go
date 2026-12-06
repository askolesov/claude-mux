package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/askolesov/claude-mux/internal/fsutil"
)

// Going back to an earlier version (Settings › Updates): an update keeps the
// version it replaces in <state>/versions/<version>/, with kept.json, and
// the two newest kept ones stay. Going back puts a kept one in place of the
// running hub the way an update does, and restarts into it: never a
// download. It keeps the version it leaves too, so the way forward stays,
// and pauses automatic updates, so the version left isn't installed again
// behind the user's back. State files an earlier version can't read are
// read from the copies kept before the update (migrate.Load).

// keepCount is how many earlier versions are kept.
const keepCount = 2

// Kept is an earlier version to go back to.
type Kept struct {
	Version   string    `json:"version"`
	Installed time.Time `json:"installed,omitzero"` // when it was installed, if known
}

// runningBuild is where the running hub is: its executable, and the app
// bundle around it on a Mac ("" for a bare binary).
func runningBuild() (exe, bundle string, err error) {
	exe, err = os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return "", "", err
	}
	if strings.Contains(exe, "/AppTranslocation/") {
		return "", "", errors.New("claude-mux is running from the read-only copy macOS makes of a downloaded app: " +
			"move claude-mux.app to Applications, open it from there and try again")
	}
	if runtime.GOOS == "darwin" {
		if i := strings.Index(exe, ".app/Contents/MacOS/"); i >= 0 {
			bundle = exe[:i+len(".app")]
		}
	}
	return exe, bundle, nil
}

// keepCurrent copies the running version to the kept ones.
func (u *updater) keepCurrent() error {
	if u.dev() {
		return nil
	}
	exe, bundle, err := runningBuild()
	if err != nil {
		return err
	}
	dir := filepath.Join(u.keepDir, u.current)
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if bundle != "" {
		if out, err := exec.Command("ditto", bundle, filepath.Join(dir, "claude-mux.app")).CombinedOutput(); err != nil {
			_ = os.RemoveAll(dir)
			return fmt.Errorf("%s", strings.TrimSpace(string(out)))
		}
	} else if err := fsutil.CopyFile(exe, filepath.Join(dir, filepath.Base(exe)), 0o755); err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	installed := u.st.get().Update.Installed[u.current]
	if installed.IsZero() {
		if st, err := os.Stat(exe); err == nil {
			installed = st.ModTime()
		}
	}
	return fsutil.WriteFile(filepath.Join(dir, "kept.json"), 0o600, func(w io.Writer) error {
		return json.NewEncoder(w).Encode(Kept{Version: u.current, Installed: installed})
	})
}

// keptAll lists the kept versions, the most recently installed first.
func (u *updater) keptAll() []Kept {
	entries, _ := os.ReadDir(u.keepDir)
	var out []Kept
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(u.keepDir, e.Name(), "kept.json"))
		var k Kept
		if err != nil || json.Unmarshal(data, &k) != nil || k.Version != e.Name() {
			continue
		}
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b Kept) int { return b.Installed.Compare(a.Installed) })
	return out
}

// kept lists the versions to go back to: the kept ones but the running one.
func (u *updater) kept() []Kept {
	if u.dev() {
		return []Kept{}
	}
	out := []Kept{}
	for _, k := range u.keptAll() {
		if k.Version != u.current {
			out = append(out, k)
		}
	}
	return out
}

// prune keeps the keepCount most recently installed versions but running,
// the one about to run, which needs no copy. When each was installed is
// kept for those and running only.
func (u *updater) prune(running string) {
	keep := map[string]bool{running: true}
	n := 0
	for _, k := range u.keptAll() {
		if k.Version != running && n < keepCount {
			n++
			keep[k.Version] = true
			continue
		}
		_ = os.RemoveAll(filepath.Join(u.keepDir, k.Version))
	}
	u.st.change(func(h *hubState) {
		maps.DeleteFunc(h.Update.Installed, func(v string, _ time.Time) bool { return !keep[v] })
	})
}

// putBack puts the kept build in dir where the running hub is, returning
// the command that starts it.
func (u *updater) putBack(dir string) ([]string, error) {
	exe, bundle, err := runningBuild()
	if err != nil {
		return nil, err
	}
	args := os.Args[1:]
	if app := filepath.Join(dir, "claude-mux.app"); bundle != "" {
		if _, err := os.Stat(app); err != nil {
			return nil, fmt.Errorf("the kept copy is gone: %w", err)
		}
		if err := replaceDir(app, bundle); err != nil {
			return nil, err
		}
		return append([]string{"open", "-n", bundle, "--args"}, args...), nil
	}
	return append([]string{exe}, args...), replaceFile(filepath.Join(dir, filepath.Base(exe)), exe)
}
