// claude-mux runs Claude Code sessions behind one web page: tabs on the left,
// the terminal on the right, and a dot that says which session waits for you.
// The sessions live in backends (claude-mux-backend), one per environment,
// which it runs as children: on this machine, over SSH, in Docker containers
// and in WSL. The page shows in a window of its own, or with -headless in the
// browser.
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/askolesov/claude-mux/internal/hub"
	"github.com/askolesov/claude-mux/internal/lockfile"
	"github.com/askolesov/claude-mux/internal/sysproc"
	"github.com/gin-gonic/gin"
)

// version is the release tag, set by the release build; a release hub
// installs the backends of the same release.
var version = "dev"

// gui is whether the hub was started from Finder or Explorer rather than a
// terminal (startedByOS), decided first thing in main.
var gui bool

// startedByOSEnv tells an update's relaunch how the hub it replaces was
// started: "1" from Finder or Explorer, "0" from a terminal. The relaunch is
// that hub's detached child, or the app opened by `open`, and would look
// started by the OS either way.
const startedByOSEnv = "CLAUDE_MUX_STARTED_BY_OS"

func main() {
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	gui = startedByOS(os.Getenv("TERM"), os.Getppid(), os.Getenv(startedByOSEnv))
	_ = os.Unsetenv(startedByOSEnv) // for this start only, not the tabs
	// Started from Finder or Explorer rather than a terminal, the directory
	// is / or the program's own.
	if gui {
		cwd = home
	}
	stateDir := filepath.Join(home, ".claude-mux")
	addr := flag.String("addr", "127.0.0.1:7777", "listen address; keep it on loopback, the page can start processes")
	backendDir := flag.String("backend-dir", "", "take the backend builds, claude-mux-backend-<os>-<arch>, from this directory instead of the release")
	defaultCwd := flag.String("cwd", cwd, "default directory for new local tabs")
	ssh := flag.String("ssh", "ssh", "the ssh command, with any options of its own")
	docker := flag.String("docker", "docker", "the docker command")
	wsl := flag.String("wsl", "wsl.exe", "the WSL command")
	flag.StringVar(&stateDir, "state", stateDir, "where hub.json and the local backend's files are kept")
	headless := flag.Bool("headless", false, "no window: serve the page until interrupted")
	open := flag.Bool("open", false, "with -headless, open the page in the browser")
	printVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *printVersion {
		fmt.Println(version)
		return
	}
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".old") // what an update on Windows moved aside
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	// The hub's key, a secret of this start: every request but the page's
	// own files needs it, and only the page's address carries it (pageURL).
	// The lock file, which only this user can read, keeps it for a second
	// start and for scripts.
	key := rand.Text()
	url := "http://" + *addr
	// One hub per state directory: a second would run every environment's
	// backends again, which their locks refuse, and race on hub.json.
	lock, err := lockfile.Acquire(filepath.Join(stateDir, "hub.lock"), fmt.Sprintf("%d %s %s", os.Getpid(), *addr, key))
	if holder, held := lockfile.IsHeld(err); held {
		pid, other, otherKey := parseHolder(holder)
		if other != "" && (!*headless || *open) {
			if hasDesktop, ok := running("http://"+other, otherKey); ok {
				// The running hub's page, in a window or the browser.
				page := pageURL("http://"+other, otherKey)
				if inWindow(*headless, desktop() != nil, hasDesktop) {
					window(ctx, page)
					return
				}
				if !*headless && !hasDesktop {
					log.Print("claude-mux: the running hub has no window of its own (it was started with -headless), " +
						"so links, notifications and New window would do nothing in one: opening its page in the browser")
				}
				gone, err := openInBrowser(stateDir, page, sysproc.Open)
				if err != nil {
					fail(err)
				}
				<-gone
				return
			}
		}
		fail(fmt.Errorf("claude-mux is already running for %s (pid %s, http://%s)", stateDir, pid, other))
	}
	// Only the hub logs, so another window (above) doesn't empty its log.
	if gui {
		logToFile(filepath.Join(stateDir, "hub.log"))
		loginShellEnv()
	}
	if err != nil {
		fail(err)
	}
	removePageFiles(stateDir) // what a hub that ended early left
	backends := hub.Backends{Dir: *backendDir, Version: version, Cache: filepath.Join(stateDir, "cache")}
	connectors := hub.Connectors{SSH: strings.Fields(*ssh), Docker: strings.Fields(*docker), WSL: strings.Fields(*wsl)}
	h, err := hub.New(stateDir, backends, connectors, *defaultCwd)
	if err != nil {
		fail(err)
	}
	var desk *hub.Desktop
	if !*headless {
		desk = desktop()
	}
	stop, err := h.Start(*addr, key, desk)
	if err != nil {
		// The port is taken, and not by this state directory's hub (the
		// lock above): whatever answers there isn't known to be claude-mux,
		// and the window would show it the key.
		fail(fmt.Errorf("can't serve on %s, which another program (or a claude-mux with another -state) may hold: %w; give another -addr", *addr, err))
	}
	go func() { <-h.Restart(); cancel() }() // an update is installed
	switch {
	case desk != nil:
		window(ctx, pageURL(url, key)) // until the last window closes
	case !*headless || *open: // a build without a window has the browser
		if _, err := openInBrowser(stateDir, pageURL(url, key), sysproc.Open); err != nil {
			log.Print("claude-mux: ", err)
		}
		fallthrough
	default:
		<-ctx.Done()
	}
	stop()
	removePageFiles(stateDir)
	_ = lock.Close() // the update starting next takes it
	if argv := h.Relaunch(); argv != nil {
		cmd := sysproc.Detach(relaunch(argv, *defaultCwd, gui))
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Start(); err != nil {
			fail(fmt.Errorf("starting the update: %w", err))
		}
	}
}

// relaunch is the command that starts the installed update (argv, from
// Hub.Relaunch) as this hub was started: from a terminal or by the OS (gui),
// and with cwd for new tabs, since `open` starts the app in /.
func relaunch(argv []string, cwd string, gui bool) *exec.Cmd {
	argv = append(argv[:len(argv):len(argv)], "-cwd", cwd)
	told := "0"
	if gui {
		told = "1"
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), startedByOSEnv+"="+told)
	return cmd
}

// fail says why the hub can't go on, and exits. Started from Finder or
// Explorer it also says so in a dialog (alert): its log is a file nobody
// opens, and the app would just not start.
func fail(err error) {
	log.Print("claude-mux: ", err)
	if gui {
		alert(err.Error())
	}
	os.Exit(1)
}

// parseHolder reads what a running hub wrote in its lock file: its pid,
// its address and its key ("" from a hub older than the key).
func parseHolder(holder string) (pid, addr, key string) {
	f := append(strings.Fields(holder), "", "", "")
	return f[0], f[1], f[2]
}

// pageURL is the address of a hub's page that carries its key: in the
// fragment, which no request sends, and which the page takes out of the
// address bar.
func pageURL(url, key string) string {
	if key == "" {
		return url
	}
	return url + "/#key=" + key
}

// running says whether a hub is serving url and takes key (ok), and
// whether it has a window of its own to serve its page's desktop requests
// (/hub/info).
func running(url, key string) (hasDesktop, ok bool) {
	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequest(http.MethodGet, url+"/hub/info", nil)
	if err != nil {
		return false, false
	}
	req.Header.Set(hub.KeyHeader, key)
	res, err := client.Do(req)
	if err != nil {
		return false, false
	}
	defer func() { _ = res.Body.Close() }()
	var info struct {
		Desktop bool `json:"desktop"`
	}
	_ = json.NewDecoder(res.Body).Decode(&info) // a hub older than desktop has none to offer
	return info.Desktop, res.StatusCode == http.StatusOK
}

// inWindow says whether a second start shows the running hub's page in a
// window of its own. Links, notifications, New window and the paths of
// dropped files are the running hub's to serve (hub.Desktop): a window on a
// hub started with -headless would show the page with none of them, so the
// page opens in the browser, which has its own. So does it when this build
// has no window.
func inWindow(headless, canWindow, hubHasDesktop bool) bool {
	return !headless && canWindow && hubHasDesktop
}

// pageFileFor is how long the file that opens a page in the browser
// (openInBrowser) stays: the browser reads it as it starts.
var pageFileFor = 15 * time.Second

// openInBrowser opens a hub's page, its address with the key, in the
// default browser. The address never goes in a command line, which any user
// of the machine can read (on Linux, /proc/<pid>/cmdline) while the opener
// or a browser it starts runs: open gets the path of a file in dir, which
// only this user can read, whose script goes on to the address. The file
// is removed after pageFileFor, when gone is closed, or by the next start
// (removePageFiles).
func openInBrowser(dir, url string, open func(string) error) (gone <-chan struct{}, err error) {
	f, err := os.CreateTemp(dir, "open-*.html") // 0600
	if err != nil {
		return nil, err
	}
	addr, _ := json.Marshal(url) // a string: can't fail; escapes <, > and &
	_, err = fmt.Fprintf(f, `<!doctype html><meta charset="utf-8"><title>claude-mux</title><script>location.replace(%s)</script>`, addr)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = open(f.Name())
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return nil, fmt.Errorf("opening the page in the browser: %w", err)
	}
	done := make(chan struct{})
	time.AfterFunc(pageFileFor, func() { _ = os.Remove(f.Name()); close(done) })
	return done, nil
}

// removePageFiles removes the files openInBrowser left in dir.
func removePageFiles(dir string) {
	files, _ := filepath.Glob(filepath.Join(dir, "open-*.html"))
	for _, f := range files {
		_ = os.Remove(f)
	}
}

// logToFile sends the hub's output, and its backends', to a file: a program
// started from Finder or Explorer has nowhere else to put it. Its fd 2 is
// /dev/null, so the file also takes what doesn't go through os.Stderr: a
// crash of the Go runtime, and gin's own (a handler's panic).
func logToFile(path string) {
	f, err := createLog(path)
	if err != nil {
		return
	}
	os.Stderr = f
	log.SetOutput(f)
	gin.DefaultWriter = f
	gin.DefaultErrorWriter = f
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
}

// createLog starts the log at path anew, keeping the previous start's as
// path.1: when the hub crashed, that is the log that says why.
func createLog(path string) (*os.File, error) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.Rename(path, path+".1")
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
}

// loginShellEnv takes the environment a login shell would have. Started from
// Finder, the hub gets launchd's bare PATH, and claude in a local tab would
// miss everything the user installed.
func loginShellEnv() {
	shell := os.Getenv("SHELL")
	if runtime.GOOS == "windows" || shell == "" {
		return
	}
	const marker = "__claude_mux_env__"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, shell, "-ilc", "printf "+marker+"; env -0").Output()
	if err != nil {
		log.Print("claude-mux: login shell environment: ", err)
		return
	}
	_, env, ok := strings.Cut(string(out), marker)
	if !ok {
		return
	}
	for kv := range strings.SplitSeq(env, "\x00") {
		k, v, ok := strings.Cut(kv, "=")
		if ok && k != "" && k != "PWD" && k != "OLDPWD" && k != "SHLVL" && k != "_" {
			_ = os.Setenv(k, v)
		}
	}
}

// startedByOS tells whether the hub was started from Finder, Explorer or the
// Dock rather than run in a terminal. Without a terminal there is no TERM;
// but `open claude-mux.app` in a terminal passes the terminal's environment,
// TERM included, to the app, which launchd (pid 1) still starts. An
// update's relaunch is told by the hub it replaces (told, startedByOSEnv).
func startedByOS(term string, ppid int, told string) bool {
	if told == "0" || told == "1" {
		return told == "1"
	}
	return term == "" || ppid == 1
}
