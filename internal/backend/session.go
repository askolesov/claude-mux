package backend

import (
	"sync"
	"time"
)

// Status is what a session is doing, as far as its hooks have told us.
type Status string

const (
	StatusStarting Status = "starting"
	StatusIdle     Status = "idle" // a terminal at its prompt
	StatusWorking  Status = "working"
	StatusReady    Status = "ready"     // waiting for the next prompt
	StatusNeedsYou Status = "needs-you" // a permission prompt or a question
	StatusExited   Status = "exited"    // the process ended while the backend ran
	StatusStopped  Status = "stopped"   // loaded from backend.json and not started yet (no claude here); resumable
)

// shellStartup is how long a new shell's own start may run commands (its
// profile's) without them counting as finished commands.
var shellStartup = 3 * time.Second

// enterDelay is how long after typed text its Enter follows (typeLine).
const enterDelay = 300 * time.Millisecond

// outputDrain is how long an exited process's last output may take to
// arrive before its terminal is closed.
const outputDrain = 300 * time.Millisecond

// scrollbackLimit caps the output kept for replay when a terminal connects.
const scrollbackLimit = 1 << 20

// SavedTab is what backend.json keeps of a tab, all of which the page sees
// too (SessionView).
type SavedTab struct {
	ID             string         `json:"id"`
	Kind           Kind           `json:"kind"`
	Name           string         `json:"name"`
	Parent         string         `json:"parent"` // the group it is in, "" for none (see tree.go)
	Order          string         `json:"order"`
	Cwd            string         `json:"cwd"`
	Args           []string       `json:"args"`
	AgentSessionID string         `json:"agentSessionId"` // claude's conversation the tab continues
	StartupMessage StartupMessage `json:"startupMessage"` // its own first prompt when its claude starts again
	Shell          string         `json:"shell"`          // a terminal's command; "" for the login shell
	URL            string         `json:"url"`            // a browser tab's address
	Note           string         `json:"note,omitempty"` // free text shown after the name, "name (note)"; set by `tab note`
}

// Session is a tab: claude or a shell in a pty, or a browser tab's page,
// which runs nothing here (Kind). SavedTab is what the state file keeps.
type Session struct {
	SavedTab

	mu          sync.Mutex
	status      Status
	statusSince time.Time
	unseen      bool
	branch      string // the git branch of Cwd, if it is in a repository
	restarting  bool   // the next exit starts it again
	starting    bool   // a Start claimed the tab and its process isn't running yet
	started     bool   // a SessionStart came since the process started (ApplyHook)
	runsClaude  bool   // a terminal running a claude typed there (inshell.go)
	hooked      bool   // that claude's hooks reach the tab: they, not its output, say its status
	fgPgid      int    // a terminal's foreground group when last read, and whether it is a claude
	fgClaude    bool
	proc        *ptyProc // nil while the tab's process isn't running
	scrollback  []byte
	lastOutput  time.Time
	startedAt   time.Time // when its process started
	cwdAt       time.Time // when a terminal's folder was last read (followCwd)
	pendingName string    // a Claude tab's new name, until claude reports it (rename.go)
	renamedAt   time.Time // when its /rename was typed; zero while it waits
	cols, rows  uint16    // the page's last terminal size; a resumed pty starts with it
	clients     map[chan []byte]struct{}
}

// SessionView is what the page sees of a session.
type SessionView struct {
	SavedTab
	Status      Status    `json:"status"`
	StatusSince time.Time `json:"statusSince"`
	Unseen      bool      `json:"unseen"`
	Branch      string    `json:"branch"`
	RunsClaude  bool      `json:"runsClaude"` // a terminal running claude: it shows Claude's glyph and states
	Hooked      bool      `json:"hooked"`     // and that claude's hooks reach it (rename, session)
}

// View is the tab as the page sees it.
func (s *Session) View() SessionView {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionView{
		SavedTab:    s.SavedTab,
		Status:      s.status,
		StatusSince: s.statusSince,
		Unseen:      s.unseen,
		Branch:      s.branch,
		RunsClaude:  s.runsClaude,
		Hooked:      s.hooked,
	}
}

// setStatus records a new status and reports whether it changed. Ending up
// ready or needing you, or a terminal's command finishing, marks the session
// unseen until the page shows it.
func (s *Session) setStatus(st Status) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status == st {
		return false
	}
	was := s.status
	s.status = st
	s.statusSince = time.Now()
	// A terminal whose command finished changed while you looked elsewhere;
	// its shell's own start (the profile's commands) doesn't count.
	finished := st == StatusIdle && was == StatusWorking && time.Since(s.startedAt) > shellStartup
	if st == StatusReady || st == StatusNeedsYou || st == StatusExited || finished {
		s.unseen = true
	}
	return true
}

func (s *Session) running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.proc != nil
}

// start runs the program at path with args in a new pty and pumps its
// output until it exits, then calls onExit.
func (s *Session) start(path string, args []string, env []string, onExit func()) error {
	s.mu.Lock()
	cwd, cols, rows := s.Cwd, s.cols, s.rows
	s.mu.Unlock()
	if cols == 0 {
		cols, rows = 120, 40
	}
	proc, err := startPty(path, args, env, cwd, cols, rows)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.proc = proc
	s.starting = false
	s.startedAt = time.Now()
	s.scrollback = nil
	s.started = false
	s.mu.Unlock()
	s.setStatus(StatusStarting)

	read := make(chan struct{})
	go func() {
		defer close(read)
		buf := make([]byte, 32*1024)
		for {
			n, err := proc.Read(buf)
			if n > 0 {
				s.broadcast(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	// The process exiting is what ends the tab, not its output ending: on
	// Linux the output doesn't end while anything else holds the terminal
	// (a server started with & and disown, a setsid). The last output gets
	// a moment to arrive, then the terminal closes, which ends the read.
	go func() {
		_ = proc.Wait()
		select {
		case <-read:
		case <-time.After(outputDrain):
		}
		proc.Close()
		<-read
		s.mu.Lock()
		s.proc = nil
		s.mu.Unlock()
		onExit()
	}()
	return nil
}

func (s *Session) broadcast(p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastOutput = time.Now()
	s.scrollback = append(s.scrollback, p...)
	if over := len(s.scrollback) - scrollbackLimit; over > 0 {
		s.scrollback = s.scrollback[over:]
	}
	chunk := append([]byte(nil), p...)
	for c := range s.clients {
		select {
		case c <- chunk:
		default: // a client that can't keep up loses the chunk; a reload fixes it
		}
	}
}

// attach returns the scrollback so far and a channel of everything after it.
func (s *Session) attach() ([]byte, chan []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clients == nil {
		s.clients = map[chan []byte]struct{}{}
	}
	c := make(chan []byte, 256)
	s.clients[c] = struct{}{}
	return append([]byte(nil), s.scrollback...), c
}

func (s *Session) detach(c chan []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.clients, c)
}

func (s *Session) write(p []byte) {
	s.mu.Lock()
	proc := s.proc
	s.mu.Unlock()
	if proc != nil {
		_, _ = proc.Write(p)
	}
}

// typeLine types text into the tab's terminal, then Enter on its own a
// moment later: text and Enter that arrive together are a paste to claude,
// which keeps the Enter as a newline. The channel closes once Enter is
// typed; a caller that needn't wait drops it.
func (s *Session) typeLine(text string) <-chan struct{} {
	done := make(chan struct{})
	if text == "" {
		s.write([]byte("\r"))
		close(done)
		return done
	}
	s.write([]byte(text))
	time.AfterFunc(enterDelay, func() {
		s.write([]byte("\r"))
		close(done)
	})
	return done
}

func (s *Session) resize(cols, rows uint16) {
	if cols == 0 || rows == 0 {
		return
	}
	s.mu.Lock()
	s.cols, s.rows = cols, rows
	proc := s.proc
	s.mu.Unlock()
	if proc != nil {
		_ = proc.Resize(cols, rows)
	}
}

// kill hangs up the session the way closing a terminal window does, and
// kills it if it is still there after a few seconds.
func (s *Session) kill() {
	s.mu.Lock()
	proc := s.proc
	s.mu.Unlock()
	if proc == nil {
		return
	}
	proc.Hangup()
	go func() {
		time.Sleep(3 * time.Second)
		if s.running() {
			proc.Kill()
		}
	}()
}
