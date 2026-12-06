package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/askolesov/claude-mux/internal/hub"
	"github.com/askolesov/claude-mux/internal/lockfile"
)

func TestStartedByOS(t *testing.T) {
	for _, c := range []struct {
		name string
		term string
		ppid int
		told string
		want bool
	}{
		{"Finder or Explorer", "", 1, "", true},
		{"open in a terminal", "xterm-256color", 1, "", true},
		{"a terminal", "xterm-256color", 4242, "", false},
		// An update's relaunch, detached or opened by open: ppid 1.
		{"relaunched for a hub started in a terminal", "xterm-256color", 1, "0", false},
		{"relaunched by open for a hub started in a terminal", "", 1, "0", false},
		{"relaunched for a hub started from Finder", "xterm-256color", 4242, "1", true},
	} {
		if got := startedByOS(c.term, c.ppid, c.told); got != c.want {
			t.Errorf("%s: startedByOS = %v, want %v", c.name, got, c.want)
		}
	}
}

// An update's relaunch is told how the hub it replaces was started, and
// where new tabs start: `open` would start it in /, and both it and a
// detached child look started by the OS.
func TestRelaunch(t *testing.T) {
	argv := []string{"open", "-n", "/Applications/claude-mux.app", "--args", "-headless"}
	for _, gui := range []bool{false, true} {
		cmd := relaunch(argv, "/Users/me/src", gui)
		if got := strings.Join(cmd.Args, " "); got != "open -n /Applications/claude-mux.app --args -headless -cwd /Users/me/src" {
			t.Errorf("args %q", got)
		}
		told := cmd.Env[len(cmd.Env)-1]
		if want := map[bool]string{false: "0", true: "1"}[gui]; told != startedByOSEnv+"="+want {
			t.Errorf("gui %v: told %q", gui, told)
		}
		if startedByOS("xterm-256color", 1, strings.TrimPrefix(told, startedByOSEnv+"=")) != gui {
			t.Errorf("gui %v: the relaunch doesn't decide the same", gui)
		}
	}
}

// A second start finds the running hub in its lock file, address and key,
// and opens its page with the key; with another key the hub doesn't answer.
func TestSecondStart(t *testing.T) {
	h, err := hub.New(t.TempDir(), hub.Backends{}, hub.Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key := rand.Text()
	srv := httptest.NewServer(h.Handler(key, nil))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	path := filepath.Join(t.TempDir(), "hub.lock")
	lock, err := lockfile.Acquire(path, fmt.Sprintf("%d %s %s", os.Getpid(), addr, key))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()

	_, err = lockfile.Acquire(path, "4242 127.0.0.1:1 other")
	holder, held := lockfile.IsHeld(err)
	if !held {
		t.Fatalf("not held: %v", err)
	}
	pid, other, otherKey := parseHolder(holder)
	if pid != strconv.Itoa(os.Getpid()) || other != addr || otherKey != key {
		t.Fatalf("parsed %q %q %q from %q", pid, other, otherKey, holder)
	}
	if hasDesktop, ok := running("http://"+other, otherKey); !ok || hasDesktop {
		t.Errorf("the running headless hub: ok %v, desktop %v", ok, hasDesktop)
	}
	if _, ok := running("http://"+other, ""); ok {
		t.Error("the running hub answers without its key")
	}
	if _, ok := running("http://"+other, rand.Text()); ok {
		t.Error("the running hub answers another key")
	}
	windowed := httptest.NewServer(h.Handler(key, &hub.Desktop{}))
	defer windowed.Close()
	if hasDesktop, ok := running(windowed.URL, key); !ok || !hasDesktop {
		t.Errorf("a running hub with a window: ok %v, desktop %v", ok, hasDesktop)
	}
	if got := pageURL("http://"+other, otherKey); got != "http://"+addr+"/#key="+key {
		t.Errorf("page address %q", got)
	}
	// A hub older than the key wrote only its pid and address.
	if _, a, k := parseHolder("4242 127.0.0.1:7777"); a != "127.0.0.1:7777" || k != "" || pageURL("http://"+a, k) != "http://127.0.0.1:7777" {
		t.Errorf("an older hub's lock: %q %q", a, k)
	}
}

// A second start shows the page in a window of its own only on a hub that
// has one to serve the window's requests, and in a build that can; else in
// the browser.
func TestInWindow(t *testing.T) {
	for _, c := range []struct {
		name                            string
		headless, canWindow, hubDesktop bool
		want                            bool
	}{
		{"the app on the app", false, true, true, true},
		{"the app on a headless hub", false, true, false, false},
		{"a build without a window", false, false, true, false},
		{"-headless -open", true, true, true, false},
	} {
		if got := inWindow(c.headless, c.canWindow, c.hubDesktop); got != c.want {
			t.Errorf("%s: inWindow = %v, want %v", c.name, got, c.want)
		}
	}
}

// The page opens in the browser from a file only this user can read, which
// leads to the address with the key: the opener's command line has only the
// file's path, and the file goes after a while, or at the next start.
func TestOpenInBrowser(t *testing.T) {
	defer func(d time.Duration) { pageFileFor = d }(pageFileFor)
	pageFileFor = 100 * time.Millisecond
	dir := t.TempDir()
	const key = "K3YK3YK3YK3YK3YK3YK3YK3YK3"
	page := pageURL("http://127.0.0.1:7777", key)
	var opened, content string
	var mode os.FileMode
	gone, err := openInBrowser(dir, page, func(target string) error {
		opened = target
		st, err := os.Stat(target)
		if err != nil {
			return err
		}
		mode = st.Mode().Perm()
		b, err := os.ReadFile(target)
		content = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(opened, key) || filepath.Dir(opened) != dir {
		t.Errorf("opened %q", opened)
	}
	if runtime.GOOS != "windows" && mode != 0o600 {
		t.Errorf("the file's mode is %v", mode)
	}
	if want := `location.replace("` + page + `")`; !strings.Contains(content, want) {
		t.Errorf("the file has %q, want %q", content, want)
	}
	<-gone
	if _, err := os.Stat(opened); !os.IsNotExist(err) {
		t.Errorf("the file is still there: %v", err)
	}

	// An opener that fails leaves no file.
	if _, err := openInBrowser(dir, page, func(string) error { return errors.New("no browser") }); err == nil {
		t.Error("no error from an opener that failed")
	}
	// What a hub that ended early left goes at the next start.
	left := filepath.Join(dir, "open-123.html")
	if err := os.WriteFile(left, []byte(page), 0o600); err != nil {
		t.Fatal(err)
	}
	removePageFiles(dir)
	if files, _ := os.ReadDir(dir); len(files) != 0 {
		t.Errorf("left in the state directory: %v", files)
	}
}

func TestCreateLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "hub.log")
	for _, run := range []string{"first", "second", "third"} {
		f, err := createLog(path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(run)
		_ = f.Close()
	}
	for file, want := range map[string]string{path: "third", path + ".1": "second"} {
		if b, _ := os.ReadFile(file); string(b) != want {
			t.Errorf("%s has %q, want %q", filepath.Base(file), b, want)
		}
	}
}

// TestLogToFile crashes a copy of the test binary after logToFile and looks
// for the crash in the log: the runtime writes it to fd 2, not os.Stderr.
func TestLogToFile(t *testing.T) {
	if path := os.Getenv("CLAUDE_MUX_TEST_LOG"); path != "" {
		logToFile(path)
		go panic("the hub crashed")
		select {}
	}
	path := filepath.Join(t.TempDir(), "hub.log")
	cmd := exec.Command(os.Args[0], "-test.run=^TestLogToFile$")
	cmd.Env = append(os.Environ(), "CLAUDE_MUX_TEST_LOG="+path)
	if err := cmd.Run(); err == nil {
		t.Fatal("the crash didn't end the process")
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "panic: the hub crashed") {
		t.Errorf("the log has %q, not the crash", b)
	}
}
