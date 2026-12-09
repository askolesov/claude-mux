// Package hub serves the claude-mux page and routes it to the environments'
// backends, each a child process reached over its stdin and stdout.
package hub

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/askolesov/claude-mux/internal/backend"
	"github.com/askolesov/claude-mux/internal/stream"
)

//go:embed web
var webFS embed.FS

// maxNameLen is the most characters an environment's name has: more would
// crowd its row in the sidebar.
const maxNameLen = 60

var errNoEnv = errors.New("no such environment")

// quitFor is how long a quitting hub waits for its backends to hang up
// their tabs: a backend takes about 3 s at most (backend.Manager.Shutdown).
const quitFor = 10 * time.Second

// Hub runs the environments: local, which is always there, and the ones
// added in the page, in the order the page shows them, kept in hub.json.
type Hub struct {
	stateDir   string
	st         *store
	version    string
	backends   Backends
	connectors Connectors
	defaultCwd string
	updates    *updater

	changes stream.Notifier // wakes the windows' state streams (/hub/ws)

	pages pages // browser tabs' page proxies (browse.go)

	mu   sync.Mutex
	envs []*Env
}

// New loads hub.json from stateDir; Start then runs it.
func New(stateDir string, backends Backends, connectors Connectors, defaultCwd string) (*Hub, error) {
	st, err := openStore(stateDir)
	if err != nil {
		return nil, err
	}
	h := &Hub{stateDir: stateDir, st: st, version: backends.Version,
		backends: backends, connectors: connectors, defaultCwd: defaultCwd}
	h.updates = newUpdater(st, stateDir, backends.Version, h.changes.Notify)
	h.pages.version = strings.TrimPrefix(backends.Version, "v")
	for _, cfg := range st.get().Environments {
		h.envs = append(h.envs, h.newEnv(cfg))
	}
	return h, nil
}

func (h *Hub) newEnv(cfg EnvConfig) *Env {
	prepare := func(ctx context.Context, step func(string)) ([]string, string, error) {
		st := h.st.get()
		args := []string{"-global", st.Settings.StartupMessage.Flag()}
		if cfg.Kind != KindLocal {
			return h.connectors.Prepare(ctx, cfg, h.backends, args, step)
		}
		// Installed like any other environment's; the local backend shares
		// the hub's state directory.
		plat := runtime.GOOS + "-" + runtime.GOARCH
		src, ver, err := h.backends.Build(ctx, plat, step)
		if err != nil {
			return nil, "", err
		}
		bin, err := installLocal(src, filepath.Join(h.stateDir, "bin"), ver)
		return append([]string{bin, "-state", h.stateDir, "-cwd", h.defaultCwd}, args...), plat, err
	}
	return newEnv(cfg, prepare, func() backend.StartupMessage { return h.st.get().Settings.StartupMessage }, h.changes.Notify)
}

// Start serves the page on addr and starts the environments' backends. Every
// request but the page's own files must carry key, the secret of this start
// (Handler), and the window does what d offers for its page (nil in the
// browser). The returned stop closes the backends, which hang up their tabs
// and resume them on the next start, then the server; it waits for the
// backends for quitFor at most.
func (h *Hub) Start(addr, key string, d *Desktop) (stop func(), err error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("refusing to listen on %s: the page runs commands, keep it on loopback", addr)
	}
	// The port first: a second hub must not start the same tabs again.
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	for _, e := range h.list() {
		go e.Supervise()
	}
	go h.updates.loop()
	done := make(chan struct{})
	go h.closeUnusedPages(done)
	srv := &http.Server{Handler: h.Handler(key, d), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "claude-mux:", err)
		}
	}()
	fmt.Fprintf(os.Stderr, "claude-mux %s on http://%s\n", h.version, addr)

	return func() {
		var wg sync.WaitGroup
		for _, e := range h.list() {
			wg.Add(1)
			go func() { defer wg.Done(); e.Close() }()
		}
		closed := make(chan struct{})
		go func() { wg.Wait(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(quitFor):
			// A backend still going after that may never stop by itself
			// (Kill): kill it, as Close does after a minute.
			fmt.Fprintf(os.Stderr, "claude-mux: killing the backends still running after %s\n", quitFor)
			for _, e := range h.list() {
				e.Kill()
			}
			select {
			case <-closed:
			case <-time.After(2 * time.Second):
			}
		}
		close(done)
		h.pages.close(nil)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}, nil
}

// Restart is closed once an update is installed: the hub should stop, and
// Relaunch start the new one.
func (h *Hub) Restart() <-chan struct{} { return h.updates.restart }

// Relaunch is the command that starts the installed update, or nil.
func (h *Hub) Relaunch() []string { return h.updates.Relaunch() }

// SetSettings changes the settings that patch, Settings as JSON, names,
// and keeps the others: a window with an older copy doesn't undo what
// another window, or the hub itself (going back turns off automatic
// updates), changed since. A field inside startupMessage changes alone
// too; page, the page's own settings, is replaced whole.
func (h *Hub) SetSettings(patch []byte) error {
	var changed bool
	var err error
	h.st.change(func(st *hubState) {
		s := st.Settings
		s.Page = bytes.Clone(s.Page) // decoding writes into it, and copies of the state share it
		if err = json.Unmarshal(patch, &s); err == nil {
			err = s.validate()
		}
		if err != nil {
			return
		}
		changed = st.Settings.StartupMessage != s.StartupMessage
		st.Settings = s
	})
	if err != nil {
		return err
	}
	if changed {
		for _, e := range h.list() {
			go e.pushGlobal()
		}
	}
	h.changes.Notify()
	return nil
}

func (h *Hub) list() []*Env {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*Env(nil), h.envs...)
}

func (h *Hub) env(id string) *Env {
	for _, e := range h.list() {
		if e.Config().ID == id {
			return e
		}
	}
	return nil
}

// Add adds an environment of a kind (ssh, docker, wsl) for a target (a
// host, a container, a distro) and connects it. It gets an id of its own;
// the name is only its label, and two environments may share one.
func (h *Hub) Add(name string, kind Kind, target string) error {
	target = strings.TrimSpace(target)
	if name = strings.TrimSpace(name); name == "" {
		name = target
	}
	if !slices.Contains(h.connectors.Kinds(), kind) {
		return fmt.Errorf("this machine can't add a %s environment", kind)
	}
	if target == "" || strings.HasPrefix(target, "-") || strings.ContainsAny(target, " \t\n") {
		return errors.New("give the host as ssh takes it (host, user@host, an alias from ~/.ssh/config), the container or the distro")
	}
	if err := checkName(name); err != nil {
		return err
	}
	id := newEnvID()
	for h.env(id) != nil {
		id = newEnvID()
	}
	e := h.newEnv(EnvConfig{ID: id, Name: name, Kind: kind, Target: target})
	h.mu.Lock()
	h.envs = append(h.envs, e)
	h.mu.Unlock()
	go e.Supervise()
	h.save()
	h.changes.Notify()
	return nil
}

// checkName is an environment's name, trimmed: one line, not empty, as a
// tab's (backend.CheckName), and at most maxNameLen characters.
func checkName(name string) error {
	if _, err := backend.CheckName(name); err != nil {
		return err
	}
	if utf8.RuneCountInString(name) > maxNameLen {
		return fmt.Errorf("a name is at most %d characters", maxNameLen)
	}
	return nil
}

// Rename changes an environment's name, its label; local keeps its name.
// Nothing is keyed by the name, so nothing else changes: its backend, its
// tabs and their terminals, its browser tabs' logins.
func (h *Hub) Rename(id, to string) error {
	to = strings.TrimSpace(to)
	e := h.env(id)
	switch {
	case e == nil:
		return errNoEnv
	case e.Config().Kind == KindLocal:
		return errors.New("the local environment keeps its name")
	case to == e.Config().Name:
		return nil
	}
	if err := checkName(to); err != nil {
		return err
	}
	e.rename(to)
	h.save()
	h.changes.Notify()
	return nil
}

// Remove disconnects an environment and forgets it. Its backend hangs up
// its tabs and keeps them: adding the environment again brings them back.
func (h *Hub) Remove(id string) error {
	e := h.env(id)
	if e == nil {
		return errNoEnv
	}
	if e.Config().Kind == KindLocal {
		return errors.New("the local environment stays")
	}
	h.mu.Lock()
	h.envs = slices.DeleteFunc(h.envs, func(x *Env) bool { return x == e })
	h.mu.Unlock()
	h.pages.close(e)
	go e.Close()
	h.save()
	h.changes.Notify()
	return nil
}

// Reconnect starts an environment's backend again.
func (h *Hub) Reconnect(id string) error {
	e := h.env(id)
	if e == nil {
		return errNoEnv
	}
	e.Reconnect()
	return nil
}

func (h *Hub) save() {
	var envs []EnvConfig
	for _, e := range h.list() {
		envs = append(envs, e.Config())
	}
	h.st.change(func(st *hubState) { st.Environments = envs })
}

// Reorder puts the environments in the order of ids, which lists each of
// them once.
func (h *Hub) Reorder(ids []string) error {
	h.mu.Lock()
	byID := map[string]*Env{}
	for _, e := range h.envs {
		byID[e.Config().ID] = e
	}
	var envs []*Env
	for _, id := range ids {
		if e := byID[id]; e != nil {
			envs = append(envs, e)
			delete(byID, id)
		}
	}
	if len(byID) > 0 || len(envs) != len(h.envs) {
		h.mu.Unlock()
		return errors.New("give every environment once")
	}
	h.envs = envs
	h.mu.Unlock()
	h.save()
	h.changes.Notify()
	return nil
}
