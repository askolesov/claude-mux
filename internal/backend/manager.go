package backend

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/askolesov/claude-mux/internal/migrate"
	"github.com/askolesov/claude-mux/internal/stream"
	"github.com/askolesov/claude-mux/internal/sysproc"
)

var (
	errNotFound = errors.New("no such tab or group")
	errRunning  = errors.New("the tab is still running")
	errClosing  = errors.New("claude-mux is shutting down")
)

// Manager owns the tabs, each running claude, a shell or nothing (a
// browser tab), and the groups they sit in (see tree.go). It keeps them in backend.json and wakes its event stream, which
// the hub follows, when anything changed. A tab lives until it is closed.
type Manager struct {
	stateFile  string
	hooksFile  string
	exe        string // this backend, for the tab commands (CLAUDE_MUX_BIN)
	plugin     string // the claude-mux plugin's folder, "" if it couldn't be written (plugin.go)
	hookURL    string // the hook port's base, ".../hook/<token>"; a session adds its id
	defaultCwd string // where a new tab starts when New tab names no directory

	changes stream.Notifier // wakes /api/events

	mu       sync.Mutex
	closing  bool           // Shutdown began: nothing starts any more
	global   StartupMessage // before every tab's own message (startupPrompt)
	claude   Claude         // what CheckClaude last found
	sessions []*Session
	groups   []*Group
	activate Activation // the last `tab activate`, for the windows to show
}

// State is backend.json, at version stateChain.Version() (migrations.go).
type State struct {
	Version  int        `json:"version"`
	Sessions []*Session `json:"sessions"`
	Groups   []*Group   `json:"groups"`
}

// NewManager loads the tabs and starts every one of them, continuing each
// tab's conversation, with global before each tab's own startup message.
func NewManager(stateDir, hookURL, exe, defaultCwd string, global StartupMessage) (*Manager, error) {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, err
	}
	m := &Manager{
		stateFile:  filepath.Join(stateDir, "backend.json"),
		hooksFile:  filepath.Join(stateDir, "backend-hooks.json"),
		hookURL:    hookURL,
		defaultCwd: defaultCwd,
		global:     global,
	}
	if err := writeHookSettings(m.hooksFile, exe); err != nil {
		return nil, err
	}
	m.exe, m.plugin = exe, writePlugin(stateDir)
	if err := m.load(); err != nil {
		return nil, err
	}
	m.claude = findClaude()
	for _, s := range m.List() {
		if err := m.Start(s.ID); err != nil {
			fmt.Fprintf(os.Stderr, "start %s: %v\n", s.Name, err)
		}
	}
	return m, nil
}

// load reads backend.json, upgrading it from an older version. One from
// before v0.7.0 is refused (migrate.TooOldError): the backend doesn't start,
// and the hub shows why.
func (m *Manager) load() error {
	data, upgraded, err := migrate.Load(m.stateFile, stateChain)
	if err != nil || data == nil {
		return err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("%s: %w", m.stateFile, err)
	}
	m.sessions, m.groups = st.Sessions, st.Groups
	for _, s := range m.sessions {
		s.status, s.statusSince = StatusStopped, time.Now()
	}
	if upgraded {
		m.save()
	}
	return nil
}

// save writes backend.json, with every tab locked while it is read. A write
// that fails is logged: the change holds in memory, and the next save
// writes it again.
func (m *Manager) save() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	if err := migrate.Save(m.stateFile, State{Version: stateChain.Version(), Sessions: m.sessions, Groups: m.groups}); err != nil {
		fmt.Fprintln(os.Stderr, "saving backend.json:", err)
	}
}

// all is every tab, copied under the lock so the caller can range over it
// without holding it.
func (m *Manager) all() []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.sessions)
}

// List is every tab, as the page sees it.
func (m *Manager) List() []SessionView {
	sessions := m.all()
	views := make([]SessionView, 0, len(sessions))
	for _, s := range sessions {
		views = append(views, s.View())
	}
	return views
}

// Get finds a tab by its id.
func (m *Manager) Get(id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.ID == id {
			return s, nil
		}
	}
	return nil, errNotFound
}

// Create opens a tab of a kind with its options (Options.normalize), in
// parent: after a child of it, or at its end. With no name it is named after
// its directory, or a browser tab after its page's host.
func (m *Manager) Create(kind Kind, name, parent, after string, o Options) (*Session, error) {
	if err := kind.valid(); err != nil {
		return nil, err
	}
	o, err := o.normalize(kind, m.defaultCwd)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(name) == "" {
		name = defaultName(kind, o)
	} else if name, err = CheckName(name); err != nil {
		return nil, err
	}
	s := &Session{SavedTab: SavedTab{ID: newID(), Kind: kind, Name: name, Parent: parent, Cwd: o.Cwd, Args: o.Args, StartupMessage: o.StartupMessage, Shell: o.Shell, URL: o.URL}}
	m.mu.Lock()
	err = m.validParent(parent, "")
	if err == nil && m.closing {
		err = errClosing
	}
	if err == nil {
		s.Order, err = m.place(s.ID, parent, "", after)
	}
	if err == nil {
		m.sessions = append(m.sessions, s)
	}
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if err := m.Start(s.ID); err != nil {
		_ = m.Close(s.ID)
		return nil, err
	}
	m.save()
	return s, nil
}

// Start runs the tab's process: claude, continuing the tab's
// conversation if it has one yet and sending its startup prompt (the global
// message, then its own) as the first prompt then; or a terminal's shell.
func (m *Manager) Start(id string) error {
	s, err := m.Get(id)
	if err != nil {
		return err
	}
	// Once Shutdown began, a process started now would outlive it: a
	// Restart's old process exiting, a claude just installed or a new tab
	// must start nothing.
	m.mu.Lock()
	closing := m.closing
	m.mu.Unlock()
	if closing {
		return errClosing
	}
	// Two Starts at once (Enter twice on a dead tab, two windows) must run
	// one process: the first claims the tab until its process runs (start).
	s.mu.Lock()
	busy := s.proc != nil || s.starting
	if !busy {
		s.starting = true
	}
	s.mu.Unlock()
	if busy {
		return errRunning
	}
	if err := m.run(s); err != nil {
		s.mu.Lock()
		s.starting = false
		s.mu.Unlock()
		return err
	}
	return nil
}

// run is Start's work, once the tab is claimed.
func (m *Manager) run(s *Session) error {
	if !s.Kind.process() {
		// A page: nothing runs here until the window opens it.
		s.mu.Lock()
		s.starting = false
		s.mu.Unlock()
		s.setStatus(StatusIdle)
		m.changes.Notify()
		return nil
	}
	path, args, err := m.command(s)
	if err != nil {
		return err
	}
	// A terminal follows its shell, which may have been in a folder since
	// deleted (a temporary one): start in the default folder then.
	s.mu.Lock()
	if st, err := os.Stat(s.Cwd); s.Kind == KindTerminal && (err != nil || !st.IsDir()) {
		s.Cwd = m.defaultCwd
	}
	s.mu.Unlock()
	// FORCE_HYPERLINK: claude marks its links as terminal hyperlinks (OSC 8),
	// which stay one link when claude breaks them over several lines.
	env := append(childEnv(), "TERM=xterm-256color", "COLORTERM=truecolor", "FORCE_HYPERLINK=1")
	env = append(env, m.tabEnv(s.ID)...)
	if err := s.start(path, args, env, func() {
		s.mu.Lock()
		again := s.restarting
		s.restarting = false
		s.mu.Unlock()
		if again && m.Start(s.ID) == nil {
			return
		}
		s.setStatus(StatusExited)
		m.changes.Notify()
	}); err != nil {
		return err
	}
	// A shell has no hooks: it is idle until its foreground process says
	// otherwise.
	if s.Kind == KindTerminal {
		s.setStatus(StatusIdle)
	}
	m.changes.Notify()
	return nil
}

// command is what Start runs for a tab: the program and its arguments.
// Starting again (claude-mux restarted, Restart, Resume) continues claude's
// conversation, and tells claude so: what ran in the old process,
// background tasks and watchers, is gone.
func (m *Manager) command(s *Session) (string, []string, error) {
	s.mu.Lock()
	kind, name, sid, own, tabArgs, command := s.Kind, s.Name, s.AgentSessionID, s.StartupMessage, s.Args, s.Shell
	s.mu.Unlock()
	if kind == KindTerminal {
		path, args := shellCommand(command)
		return path, args, nil
	}
	claude := m.Claude().Path
	if claude == "" {
		return "", nil, errNoClaude
	}
	args := []string{"--settings", m.hooksFile, "--name", name}
	if m.plugin != "" {
		args = append(args, "--plugin-dir", m.plugin)
	}
	args = append(args, tabArgs...)
	s.mu.Lock()
	s.pendingName, s.renamedAt = "", time.Time{} // --name carries it
	s.mu.Unlock()
	if !hasConversation(sid) {
		// Nothing to continue: the session claude starts now is the tab's.
		s.mu.Lock()
		s.AgentSessionID = ""
		s.mu.Unlock()
		return claude, args, nil
	}
	args = append([]string{"--resume", sid}, args...)
	if msg := startupPrompt(m.globalMessage(), own); msg != "" {
		args = append(args, "--", msg) // after "--", a message starting with "-" stays a prompt
	}
	return claude, args, nil
}

// hasConversation reports whether claude has a transcript for the session:
// a tab where nothing was said yet has nothing to resume. Claude keeps its
// transcripts under $CLAUDE_CONFIG_DIR when that is set, ~/.claude otherwise;
// the claude a tab runs has the backend's environment.
func hasConversation(sessionID string) bool {
	if sessionID == "" || strings.ContainsAny(sessionID, `/\`) {
		return false
	}
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		dir = filepath.Join(home, ".claude")
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "projects", "*", sessionID+".jsonl"))
	return len(matches) > 0
}

// sessionMarkers are set by a running Claude Code for its own children. A
// backend started from inside a claude session must not pass them on: the
// child would take itself for a subagent and stop saving its transcript.
var sessionMarkers = map[string]bool{
	"CLAUDECODE": true, "CLAUDE_PID": true, "CLAUDE_EFFORT": true,
	"CLAUDE_CODE_ENTRYPOINT": true, "CLAUDE_CODE_EXECPATH": true,
	"CLAUDE_CODE_SESSION_ID": true, "CLAUDE_CODE_CHILD_SESSION": true, "CLAUDE_CODE_SESSION_ATTENDED": true,
	"CLAUDE_CODE_MESSAGING_SOCKET": true, "CLAUDE_CODE_MESSAGING_TOKEN": true,
	// A backend started from a claude-mux tab carries that tab's variables
	// (tabEnv): each tab gets its own (Start), never another one's.
	"CLAUDE_MUX_ID": true, "CLAUDE_MUX_HOOK": true, "CLAUDE_MUX_HOOKS": true, "CLAUDE_MUX_BIN": true, "CLAUDE_MUX_PLUGIN": true,
}

func childEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !sessionMarkers[k] {
			env = append(env, kv)
		}
	}
	return env
}

// every runs f now and then every d, until ctx ends: the shape of the
// Watch loops.
func every(ctx context.Context, d time.Duration, f func()) {
	tick := time.NewTicker(d)
	defer tick.Stop()
	for {
		f()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// WatchStartup flags, every second, sessions that sit silent before their
// first hook: claude is waiting on a prompt it shows before hooks run
// (trusting the folder, a login), so the session needs you.
func (m *Manager) WatchStartup(ctx context.Context) {
	every(ctx, time.Second, func() {
		for _, s := range m.all() {
			s.mu.Lock()
			stuck := s.Kind == KindClaude && s.status == StatusStarting && s.proc != nil && time.Since(s.lastOutput) > 2*time.Second
			s.mu.Unlock()
			if stuck && s.setStatus(StatusNeedsYou) {
				m.changes.Notify()
			}
		}
	})
}

// WatchNames follows, every 5 s, the names claude reports for the Claude
// tabs' processes in `claude agents --json`: a name set with /rename, in the
// tab or by Rename, comes back here. The name is passed back as --name on
// the next start.
func (m *Manager) WatchNames(ctx context.Context) {
	every(ctx, 5*time.Second, func() { m.followNames(ctx) })
}

func (m *Manager) followNames(ctx context.Context) {
	claude := m.Claude().Path
	if claude == "" {
		return
	}
	out, err := sysproc.Hide(exec.CommandContext(ctx, claude, "agents", "--json")).Output()
	if err != nil {
		return
	}
	var agents []struct {
		PID  int    `json:"pid"`
		Name string `json:"name"`
	}
	if json.Unmarshal(out, &agents) != nil {
		return
	}
	for _, a := range agents {
		m.followName(a.PID, a.Name)
	}
}

func (m *Manager) followName(pid int, name string) {
	sessions := m.all()
	for _, s := range sessions {
		s.mu.Lock()
		ours := s.proc != nil && (s.proc.Pid() == pid || s.runsClaude && s.fgPgid == pid) // a claude typed in a terminal, too
		changed := ours && name != "" && name != s.Name
		if s.pendingName != "" && (ours && name == s.pendingName || !s.renamedAt.IsZero() && time.Since(s.renamedAt) > renameWait) {
			s.pendingName, s.renamedAt = "", time.Time{}
		}
		if s.pendingName != "" {
			changed = false // claude hasn't taken the new name yet
		}
		if changed {
			s.Name = name
		}
		s.mu.Unlock()
		if changed {
			m.save()
			m.changes.Notify()
			return
		}
	}
}

// Configure sets what a tab starts with (Options.normalize), from its next
// start; a browser tab's new address shows when the window reloads it.
func (m *Manager) Configure(id string, o Options) error {
	s, err := m.Get(id)
	if err != nil {
		return err
	}
	if o.Cwd == "" && s.Kind.process() {
		return errors.New("type a directory")
	}
	o, err = o.normalize(s.Kind, m.defaultCwd)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.Cwd, s.StartupMessage, s.Args, s.Shell, s.URL = o.Cwd, o.StartupMessage, o.Args, o.Shell, o.URL
	s.cwdAt = time.Now() // the old shell's folder doesn't undo this before the restart
	s.mu.Unlock()
	m.save()
	m.changes.Notify()
	m.refreshBranch(s)
	return nil
}

// Restart ends a tab's process and starts it again, continuing its
// conversation; one that isn't running just starts.
func (m *Manager) Restart(id string) error {
	s, err := m.Get(id)
	if err != nil {
		return err
	}
	if !s.running() {
		return m.Start(id)
	}
	s.mu.Lock()
	s.restarting = true
	s.mu.Unlock()
	s.kill()
	return nil
}

// WatchBranches keeps each tab's git branch current, every 10 s.
func (m *Manager) WatchBranches(ctx context.Context) {
	every(ctx, 10*time.Second, func() {
		for _, s := range m.all() {
			m.refreshBranch(s)
		}
	})
}

func (m *Manager) refreshBranch(s *Session) {
	s.mu.Lock()
	cwd := s.Cwd
	s.mu.Unlock()
	if cwd == "" {
		return // a browser tab
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, _ := sysproc.Hide(exec.CommandContext(ctx, "git", "-C", cwd, "branch", "--show-current")).Output()
	branch := strings.TrimSpace(string(out))
	s.mu.Lock()
	changed := s.branch != branch
	s.branch = branch
	s.mu.Unlock()
	if changed {
		m.changes.Notify()
	}
}

// MarkSeen notes that the page has shown the tab since its last change.
func (m *Manager) MarkSeen(id string) error {
	s, err := m.Get(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	changed := s.unseen
	s.unseen = false
	s.mu.Unlock()
	if changed {
		m.changes.Notify()
	}
	return nil
}

// Close ends the tab's process and removes the tab, with the files dropped
// into it.
func (m *Manager) Close(id string) error {
	s, err := m.Get(id)
	if err != nil {
		return err
	}
	s.kill()
	m.mu.Lock()
	m.sessions = slices.DeleteFunc(m.sessions, func(x *Session) bool { return x == s })
	m.mu.Unlock()
	if err := os.RemoveAll(m.filesDir(id)); err != nil {
		fmt.Fprintln(os.Stderr, "removing a closed tab's files:", err)
	}
	m.save()
	m.changes.Notify()
	return nil
}

// SetGlobalMessage sets the message every tab gets before its own, from
// each tab's next start.
func (m *Manager) SetGlobalMessage(g StartupMessage) {
	m.mu.Lock()
	m.global = g
	m.mu.Unlock()
}

func (m *Manager) globalMessage() StartupMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.global
}

// shutdownGrace is how long Shutdown waits after its last hangup: kill's
// SIGKILL comes after 3 s, and a killed process's exit after outputDrain.
var shutdownGrace = 6 * time.Second

// Shutdown hangs up every session and waits for them to exit: the next
// start resuming a conversation whose old process still runs would fork its
// transcript. From then on nothing starts (Start). The tabs stay in the state
// file.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	m.closing = true
	m.mu.Unlock()
	// A Start that began before closing was set may still bring up a
	// process: hang up each process as it appears, until none runs and none
	// is starting. kill escalates to SIGKILL after 3s, so this ends; should
	// a process outlive even that, Shutdown gives up on it after
	// shutdownGrace, so that the backend still exits and frees its lock.
	hungUp := map[*ptyProc]bool{}
	last := time.Now()
	for {
		busy := false
		for _, s := range m.all() {
			s.mu.Lock()
			proc, starting := s.proc, s.starting
			s.mu.Unlock()
			if proc != nil && !hungUp[proc] {
				hungUp[proc] = true
				last = time.Now()
				s.kill()
			}
			busy = busy || proc != nil || starting
		}
		if !busy {
			return
		}
		if time.Since(last) > shutdownGrace {
			fmt.Fprintln(os.Stderr, "shutting down: a tab's process still runs after it was killed; leaving it")
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
