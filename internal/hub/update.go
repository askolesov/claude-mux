package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/askolesov/claude-mux/internal/fsutil"
)

// releasesURL lists the releases, newest first, pre-releases (RCs) too.
const releasesURL = "https://api.github.com/repos/askolesov/claude-mux/releases?per_page=50"

// UpdateView is what the page sees of updates.
type UpdateView struct {
	Dev       bool      `json:"dev"`     // a development build, which doesn't update
	Current   string    `json:"current"` // this version
	Channel   string    `json:"channel"` // stable or rc (channels.go)
	LastCheck time.Time `json:"lastCheck,omitzero"`
	Latest    string    `json:"latest,omitempty"` // the newest release on the channel, when newer than this one
	// Releases are the channel's, newest first, this one among them.
	Releases []ReleaseView `json:"releases"`
	Listed   bool          `json:"listed"`          // the releases were fetched since this hub started
	Notes    []string      `json:"notes,omitempty"` // the first lines of its release notes
	NotesURL string        `json:"notesUrl,omitempty"`
	Error    string        `json:"error,omitempty"` // why the last check failed
	Step     string        `json:"step,omitempty"`  // while updating
	Updating bool          `json:"updating,omitempty"`
	Kept     []Kept        `json:"kept"` // earlier versions to go back to (keep.go)
	// What's new in this version (whatsnew.go), and whether to show it now:
	// the first window after an update to it.
	WhatsNew     *Notes    `json:"whatsNew,omitempty"`
	ShowWhatsNew bool      `json:"showWhatsNew,omitempty"`
	UpdatedFrom  string    `json:"updatedFrom,omitempty"`
	UpdatedAt    time.Time `json:"updatedAt,omitzero"`
}

// updater checks GitHub for a newer release, every few days if the
// settings say so, and installs it in place of the running hub.
type updater struct {
	st       *store
	dir      string // downloads
	keepDir  string // earlier versions, to go back to (keep.go)
	current  string
	onChange func()

	mu       sync.Mutex
	releases []release // what the last check listed
	listed   bool      // a check succeeded since start
	err      string
	step     string
	updating bool
	relaunch []string      // once an update is installed: the command that starts it
	restart  chan struct{} // closed then
}

func newUpdater(st *store, stateDir, current string, onChange func()) *updater {
	return &updater{st: st, dir: filepath.Join(stateDir, "update"), keepDir: filepath.Join(stateDir, "versions"),
		current: current, onChange: onChange, restart: make(chan struct{})}
}

// Relaunch is the command that starts the installed update, once restart
// is closed; nil before.
func (u *updater) Relaunch() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.relaunch
}

func (u *updater) dev() bool { _, ok := parseVersion(u.current); return !ok }

// channel is the channel the settings name; Stable unless set.
func channelOf(s Settings) string {
	if s.Channel == ChannelRC {
		return ChannelRC
	}
	return ChannelStable
}

func (u *updater) View() UpdateView {
	kept := u.st.get()
	keptVersions := u.kept()
	u.mu.Lock()
	defer u.mu.Unlock()
	ch := channelOf(kept.Settings)
	v := UpdateView{Dev: u.dev(), Current: u.current, Channel: ch, LastCheck: kept.Update.LastCheck,
		Error: u.err, Step: u.step, Updating: u.updating, Kept: keptVersions, WhatsNew: notesFor(u.current),
		Releases: []ReleaseView{}, Listed: u.listed}
	if !v.Dev {
		v.Releases = channelReleases(u.releases, ch, u.current, keptVersions)
	}
	if len(v.Releases) > 0 && newer(v.Releases[0].Version, u.current) {
		top := v.Releases[0]
		v.Latest, v.NotesURL = top.Version, top.URL
		for _, r := range u.releases {
			if r.Tag == top.Version {
				v.Notes = notesLines(r.Body, 2)
			}
		}
	}
	if up := kept.Update.Updated; up != nil && up.To == u.current {
		v.UpdatedFrom, v.UpdatedAt, v.ShowWhatsNew = up.From, up.At, !up.Seen && v.WhatsNew != nil
	}
	return v
}

// loop checks when a check is due: on start, then every hour. A check that
// fails shows in the page (UpdateView.Error) and is tried again next hour.
func (u *updater) loop() {
	for {
		kept := u.st.get()
		due := kept.Settings.CheckUpdates && time.Since(kept.Update.LastCheck) >= time.Duration(kept.Settings.EveryDays)*24*time.Hour
		if due && !u.dev() {
			_ = u.Check(context.Background())
		}
		time.Sleep(time.Hour)
	}
}

// Check asks GitHub for the releases; each channel's list comes from them.
func (u *updater) Check(ctx context.Context) error {
	if u.dev() {
		return errors.New("this is a development build, which doesn't update")
	}
	rels, err := fetchReleases(ctx)
	u.mu.Lock()
	u.err = ""
	if err != nil {
		u.err = err.Error()
	} else {
		u.releases, u.listed = rels, true
	}
	u.mu.Unlock()
	if err == nil {
		u.st.change(func(h *hubState) { h.Update.LastCheck = time.Now() })
	}
	u.onChange()
	return err
}

// release is what the update check reads of a GitHub release.
type release struct {
	Tag        string `json:"tag_name"`
	Body       string `json:"body"`
	URL        string `json:"html_url"`
	Prerelease bool   `json:"prerelease"`
	Draft      bool   `json:"draft"`
}

// notesLines are the first n lines of a release's notes that say
// something: no headings, no blank lines, list marks taken off.
func notesLines(body string, n int) []string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*•"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if out = append(out, line); len(out) == n {
			break
		}
	}
	return out
}

// fetchReleases lists the releases.
func fetchReleases(ctx context.Context) ([]release, error) {
	var rels []release
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releasesURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub: %s", res.Status)
	}
	err = json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&rels)
	return rels, err
}

func (u *updater) setStep(step string) {
	u.mu.Lock()
	u.step = step
	u.mu.Unlock()
	u.onChange()
}

// Apply installs the newest release on the channel (Install).
func (u *updater) Apply(step func(string)) error {
	latest := u.View().Latest
	if latest == "" {
		return errors.New("no newer version to update to")
	}
	return u.Install(latest, step)
}

// Install puts release ver in place of the running hub, telling step how it
// goes: a newer one is an update, an older one going back. A version kept
// here (keep.go) goes back without a download. The running version is kept
// first. Restart then fires: the hub closes its backends, which hang up
// their tabs, and Relaunch starts the new one, which resumes them. Going
// back pauses automatic updates, so the version left isn't installed again
// behind the user's back; an update is noted for What's new.
func (u *updater) Install(ver string, step func(string)) error {
	switch {
	case u.dev():
		return errors.New("this is a development build, which doesn't update")
	case ver == u.current:
		return fmt.Errorf("%s is the version running", ver)
	}
	if _, ok := parseVersion(ver); !ok {
		return fmt.Errorf("%q isn't a release", ver)
	}
	keptDir := filepath.Join(u.keepDir, ver)
	isKept := slices.ContainsFunc(u.kept(), func(k Kept) bool { return k.Version == ver })
	u.mu.Lock()
	busy := u.updating
	listed := slices.ContainsFunc(u.releases, func(r release) bool { return r.Tag == ver && !r.Draft })
	u.updating = !busy
	u.mu.Unlock()
	if busy {
		return errors.New("already updating")
	}
	if !isKept && !listed {
		u.mu.Lock()
		u.updating = false
		u.mu.Unlock()
		return fmt.Errorf("%s isn't a release here: check for updates first", ver)
	}
	back := newer(u.current, ver)
	report := func(s string) { u.setStep(s); step(s) }
	report("keeping " + u.current)
	if err := u.keepCurrent(); err != nil {
		// Not a reason to stay on this version: going back just won't offer it.
		fmt.Fprintln(os.Stderr, "keeping", u.current, ":", err)
	}
	var relaunch []string
	var err error
	if isKept {
		report("installing " + ver + " (kept here)")
		relaunch, err = u.putBack(keptDir)
	} else {
		relaunch, err = installRelease(ver, u.dir, report)
	}
	if err == nil {
		from := u.current
		u.st.change(func(h *hubState) {
			if back {
				h.Settings.CheckUpdates, h.Update.Updated = false, nil
			} else {
				h.Update.Updated = &updated{From: from, To: ver, At: time.Now()}
			}
		})
	}
	return u.finish(ver, relaunch, err)
}

// finish ends an update or a going back to ver: on success it notes when
// ver was installed, keeps the two newest earlier versions and restarts
// into ver.
func (u *updater) finish(ver string, relaunch []string, err error) error {
	u.mu.Lock()
	u.updating, u.step = false, ""
	if err == nil {
		u.relaunch = relaunch
	}
	u.mu.Unlock()
	u.onChange()
	if err != nil {
		return err
	}
	u.st.change(func(h *hubState) {
		if h.Update.Installed == nil {
			h.Update.Installed = map[string]time.Time{}
		}
		h.Update.Installed[ver] = time.Now()
	})
	u.prune(ver)
	close(u.restart)
	return nil
}

// installRelease downloads release ver for this machine and puts it where the
// running hub is, returning the command that starts it.
func installRelease(ver, dir string, step func(string)) ([]string, error) {
	exe, bundle, err := runningBuild()
	if err != nil {
		return nil, err
	}
	asset := "claude-mux-" + runtime.GOOS + "-" + runtime.GOARCH
	switch runtime.GOOS {
	case "darwin":
		asset = "claude-mux-mac.zip"
	case "windows":
		asset += ".exe"
	}
	file := filepath.Join(dir, ver, asset)
	err = download(ver, asset, file, func(done, total int64) {
		step("downloading " + ver + " " + progress(done, total))
	})
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", ver, err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	step("installing " + ver)
	args := os.Args[1:]
	if runtime.GOOS != "darwin" {
		return append([]string{exe}, args...), replaceFile(file, exe)
	}

	// The Mac release is the app, zipped.
	unpacked, err := os.MkdirTemp(dir, "app")
	if err != nil {
		return nil, err
	}
	if out, err := exec.Command("ditto", "-x", "-k", file, unpacked).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("unzipping: %s", strings.TrimSpace(string(out)))
	}
	app := filepath.Join(unpacked, "claude-mux.app")
	if bundle == "" { // a bare binary: take the one in the app
		return append([]string{exe}, args...), replaceFile(filepath.Join(app, "Contents", "MacOS", "claude-mux"), exe)
	}
	if err := replaceDir(app, bundle); err != nil {
		return nil, err
	}
	return append([]string{"open", "-n", bundle, "--args"}, args...), nil
}

// replaceFile puts src at dst, the running program. Windows won't overwrite
// a running program but lets it be renamed: it moves aside to dst.old,
// which the next start removes, and back if the copy fails.
func replaceFile(src, dst string) error {
	if runtime.GOOS == "windows" {
		_ = os.Remove(dst + ".old")
		if err := os.Rename(dst, dst+".old"); err != nil {
			return writable(dst, err)
		}
	}
	err := fsutil.CopyFile(src, dst, 0o755)
	if err != nil && runtime.GOOS == "windows" {
		_ = os.Rename(dst+".old", dst)
	}
	return writable(dst, err)
}

// replaceDir swaps the app bundle dst for src. The running hub keeps
// running from the old one, which is gone once it exits.
func replaceDir(src, dst string) error {
	staged := dst + ".new"
	_ = os.RemoveAll(staged)
	if out, err := exec.Command("ditto", src, staged).CombinedOutput(); err != nil {
		return writable(dst, fmt.Errorf("%s", strings.TrimSpace(string(out))))
	}
	old := dst + ".old"
	_ = os.RemoveAll(old)
	if err := os.Rename(dst, old); err != nil {
		_ = os.RemoveAll(staged)
		return writable(dst, err)
	}
	if err := os.Rename(staged, dst); err != nil {
		_ = os.Rename(old, dst)
		return writable(dst, err)
	}
	return os.RemoveAll(old)
}

func writable(path string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("can't replace %s (%w): put claude-mux somewhere you can write, or update it by hand", path, err)
}
