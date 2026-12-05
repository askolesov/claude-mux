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
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/askolesov/claude-mux/internal/hub"
	"github.com/askolesov/claude-mux/internal/lockfile"
	"github.com/askolesov/claude-mux/internal/sysproc"
)

// version is the release tag, set by the release build; a release hub
// installs the backends of the same release.
var version = "dev"

func main() {
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	// Started from Finder or Explorer rather than a terminal, the directory
	// is / or the program's own.
	gui := startedByOS(os.Getenv("TERM"), os.Getppid())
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
		if other != "" && (!*headless || *open) && answers("http://"+other, otherKey) {
			// The running hub's page, in a window or the browser.
			if *headless {
				_ = sysproc.Open(pageURL("http://"+other, otherKey))
			} else {
				window(ctx, pageURL("http://"+other, otherKey))
			}
			return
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
	case !*headless:
		window(ctx, pageURL(url, key)) // until the last window closes
	case *open:
		_ = sysproc.Open(pageURL(url, key))
		fallthrough
	default:
		<-ctx.Done()
	}
	stop()
	_ = lock.Close() // the update starting next takes it
	if argv := h.Relaunch(); argv != nil {
		cmd := sysproc.Detach(exec.Command(argv[0], argv[1:]...))
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Start(); err != nil {
			fail(fmt.Errorf("starting the update: %w", err))
		}
	}
}

// fail says why the hub can't go on, and exits. Started from Finder or
// Explorer it also says so in a dialog (alert): its log is a file nobody
// opens, and the app would just not start.
func fail(err error) {
	log.Print("claude-mux: ", err)
	if startedByOS(os.Getenv("TERM"), os.Getppid()) {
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

// answers says whether a hub is serving url, and takes key.
func answers(url, key string) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequest(http.MethodGet, url+"/hub/info", nil)
	if err != nil {
		return false
	}
	req.Header.Set(hub.KeyHeader, key)
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = res.Body.Close()
	return res.StatusCode == http.StatusOK
}

// logToFile sends the hub's output, and its backends', to a file: a program
// started from Finder or Explorer has nowhere else to put it.
func logToFile(path string) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	os.Stderr = f
	log.SetOutput(f)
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
// TERM included, to the app, which launchd (pid 1) still starts.
func startedByOS(term string, ppid int) bool {
	return term == "" || ppid == 1
}
