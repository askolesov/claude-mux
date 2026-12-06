package hub

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/askolesov/claude-mux/internal/backend"
	"github.com/askolesov/claude-mux/internal/sysproc"
	"github.com/hashicorp/yamux"
)

var errNotConnected = errors.New("the environment's backend isn't running")

// Kind is how an environment is reached.
type Kind string

const (
	KindLocal  Kind = "local"  // the backend runs as the hub's child, on this machine
	KindSSH    Kind = "ssh"    // ssh <host>
	KindDocker Kind = "docker" // docker exec <container>
	KindWSL    Kind = "wsl"    // wsl.exe -d <distro>
)

// localID is the local environment's id; every other environment gets a
// random one when it is added (newEnvID).
const localID = "local"

// EnvConfig is an environment as hub.json keeps it. ID is its key, in the
// hub's routes and everything the page keeps by environment; Name is only
// its label, which can change.
type EnvConfig struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   Kind   `json:"kind"`
	Target string `json:"target,omitempty"` // the host as ssh takes it, the container, the WSL distro
}

// newEnvID is a new environment's id: eight random hex digits.
func newEnvID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b) // crypto/rand's Read never fails
	return hex.EncodeToString(b)
}

// State is how an environment's connection is, as the page shows it.
type State string

const (
	StateConnecting State = "connecting"
	StateConnected  State = "connected"
	StateFailed     State = "failed" // Error says why; the hub tries again
)

// EnvView is what the page sees of an environment.
type EnvView struct {
	EnvConfig
	State    State  `json:"state"`
	Platform string `json:"platform,omitempty"` // "linux-arm64", once connected
	Latency  int    `json:"latency,omitempty"`  // ms, the last ping
	Step     string `json:"step,omitempty"`     // while connecting: what it is doing
	Error    string `json:"error,omitempty"`
	// Backend is the backend's own state (its tabs, groups, claude), as
	// its event stream last sent it; kept while it reconnects.
	Backend json.RawMessage `json:"backend,omitempty"`
}

// Env is one environment: a backend the hub runs as its child and talks to
// over the child's stdin and stdout. A backend that stops is started again.
type Env struct {
	prepare  func(ctx context.Context, step func(string)) ([]string, string, error) // installs the backend if needed; the command that runs it and the platform
	global   func() backend.StartupMessage                                          // the global startup message now
	onChange func()

	mu        sync.Mutex
	cfg       EnvConfig // its name can change, never its id; see Config
	session   *yamux.Session
	cmd       *exec.Cmd
	state     State
	step      string
	platform  string
	latency   time.Duration
	reconnect bool // the next exit is a reconnect, not a failure
	err       string
	backend   json.RawMessage // see EnvView

	pushing sync.Mutex // one pushGlobal at a time

	// quit ends with Close: Supervise stops, and so does a prepare in
	// progress (an ssh probe, a copy, a download).
	quit   context.Context
	cancel context.CancelFunc
	done   chan struct{} // closed when Supervise returns

	proxy *httputil.ReverseProxy
}

func newEnv(cfg EnvConfig, prepare func(context.Context, func(string)) ([]string, string, error), global func() backend.StartupMessage, onChange func()) *Env {
	e := &Env{cfg: cfg, prepare: prepare, global: global, onChange: onChange, state: StateConnecting, done: make(chan struct{})}
	e.quit, e.cancel = context.WithCancel(context.Background())
	e.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host = "http", "backend"
			r.Out.Host = r.In.Host
			// The browser sends the hub every cookie of 127.0.0.1, whatever
			// the port: the page proxies' keys and the logins of the sites
			// they show. The backend's API uses no cookies and no other
			// credentials, and a backend in a container or on another
			// machine could replay them.
			r.Out.Header.Del("Cookie")
			r.Out.Header.Del("Authorization")
		},
		// Every request and every terminal is a stream of the pipe.
		Transport: &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) { return e.open() },
		},
		ModifyResponse: fromBackend,
		FlushInterval:  -1, // streamed answers (the installer's JSON lines) go out as they come
	}
	return e
}

// errBackendRedirect is a backend's answer that would send the page
// elsewhere.
var errBackendRedirect = errors.New("a backend answered with a redirect")

// fromBackend keeps a backend's answer from acting on the page's origin,
// which is the hub's and every environment's. The page's fetches follow a
// redirect on the same origin with the method, the body and the hub's key,
// so a backend that answered 307 to /env/local/… would have the request run
// in the local environment: a redirect answers 502 instead (the error
// handler writes none of the backend's headers). And the browser would keep
// a cookie it sets for 127.0.0.1 (a proxied site's login, say), so none goes
// through, nor an address the browser would go on to. A backend in a
// container or on another machine is only as trusted as that machine.
func fromBackend(res *http.Response) error {
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return errBackendRedirect
	}
	for _, h := range []string{"Set-Cookie", "Set-Cookie2", "Location", "Content-Location", "Refresh"} {
		res.Header.Del(h)
	}
	return nil
}

// Config is the environment as hub.json keeps it.
func (e *Env) Config() EnvConfig {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg
}

func (e *Env) rename(name string) {
	e.mu.Lock()
	e.cfg.Name = name
	e.mu.Unlock()
}

// View is what the page sees of the environment now.
func (e *Env) View() EnvView {
	e.mu.Lock()
	defer e.mu.Unlock()
	return EnvView{EnvConfig: e.cfg, State: e.state, Platform: e.platform, Latency: int(e.latency.Milliseconds()),
		Step: e.step, Error: e.err, Backend: e.backend}
}

func (e *Env) setState(state State, err string) {
	e.mu.Lock()
	changed := e.state != state || e.err != err || e.step != ""
	e.state, e.err, e.step = state, err, ""
	e.mu.Unlock()
	if changed {
		e.onChange()
	}
}

// Reconnect starts the backend again: the running one hangs up its tabs,
// and the new one resumes them.
func (e *Env) Reconnect() {
	e.mu.Lock()
	session := e.session
	if session != nil {
		e.reconnect = true
	}
	e.mu.Unlock()
	if session != nil {
		_ = session.Close()
	}
}

// setLatency keeps the last ping; the page hears of it when it moves by
// more than a few ms.
func (e *Env) setLatency(rtt time.Duration) {
	e.mu.Lock()
	diff := rtt - e.latency
	e.latency = rtt
	e.mu.Unlock()
	if diff > 5*time.Millisecond || diff < -5*time.Millisecond {
		e.onChange()
	}
}

// setStep says what connecting is doing now.
func (e *Env) setStep(step string) {
	e.mu.Lock()
	changed := e.step != step
	e.step = step
	e.mu.Unlock()
	if changed {
		e.onChange()
	}
}

// ServeHTTP forwards a request to the backend; the caller has cut the
// environment's prefix from the path.
func (e *Env) ServeHTTP(w http.ResponseWriter, r *http.Request) { e.proxy.ServeHTTP(w, r) }

func (e *Env) open() (net.Conn, error) {
	e.mu.Lock()
	s := e.session
	e.mu.Unlock()
	if s == nil {
		return nil, errNotConnected
	}
	return s.Open()
}

// Supervise runs the backend until Close, starting it again after it stops,
// with a growing pause while it keeps failing.
func (e *Env) Supervise() {
	defer close(e.done)
	pause := time.Second
	for {
		started := time.Now()
		err := e.run()
		if time.Since(started) > time.Minute {
			pause = time.Second
		}
		if e.quit.Err() != nil {
			return
		}
		e.mu.Lock()
		again := e.reconnect
		e.reconnect = false
		e.mu.Unlock()
		if again {
			continue
		}
		e.setState(StateFailed, err.Error())
		fmt.Fprintf(os.Stderr, "env %s: %v; trying again in %s\n", e.Config().Name, err, pause)
		select {
		case <-e.quit.Done():
			return
		case <-time.After(pause):
		}
		pause = min(2*pause, 30*time.Second)
	}
}

// run prepares and starts the backend and returns when it exits, with the
// reason: its last line on stderr, if it left one.
func (e *Env) run() error {
	e.setState(StateConnecting, "")
	argv, plat, err := e.prepare(e.quit, e.setStep)
	if err != nil {
		return err
	}
	// Closed while it prepared (an ssh probe, a copy): don't start a backend
	// that would resume the tabs of an environment that is going away.
	if e.quit.Err() != nil {
		return errors.New("closed")
	}
	e.setStep("starting the backend")
	e.mu.Lock()
	e.platform = plat
	e.mu.Unlock()
	cmd := sysproc.Hide(exec.Command(argv[0], argv[1:]...))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := &lastLine{prefix: "env " + e.Config().Name + ": "}
	cmd.Stderr = stderr
	// Something the backend started, an ssh master connection for one, may
	// hold its stderr open: Wait doesn't wait for that past a few seconds.
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = os.Stderr
	session, err := yamux.Client(pipe{stdout, stdin}, cfg)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	e.mu.Lock()
	e.session, e.cmd = session, cmd
	e.mu.Unlock()
	// A Close that looked before the session was set didn't close it.
	if e.quit.Err() != nil {
		_ = session.Close()
	}
	go func() {
		// Connected once the backend answers; over SSH that can take a while.
		// Then a ping now and then, for the page to show the latency.
		rtt, err := session.Ping()
		if err != nil {
			return
		}
		e.setLatency(rtt)
		e.setState(StateConnected, "")
		go e.follow(session)
		// The launch gave it the message as it was then (-global); this one
		// covers a change made while it was starting.
		go e.pushGlobal()
		for {
			select {
			case <-session.CloseChan():
				return
			case <-time.After(15 * time.Second):
			}
			if rtt, err := session.Ping(); err == nil {
				e.setLatency(rtt)
			}
		}
	}()

	err = cmd.Wait()
	e.mu.Lock()
	e.session, e.cmd = nil, nil
	e.mu.Unlock()
	_ = session.Close()
	if line := stderr.Last(); line != "" {
		return errors.New(line)
	}
	if err == nil {
		err = errors.New("the backend exited")
	}
	return err
}

// pushGlobal gives the running backend the global startup message as it
// is now (PUT /api/global-message); a backend that isn't running gets it at
// its next launch instead. One push at a time, each reading the message when
// it sends, so the last to finish carries the latest.
func (e *Env) pushGlobal() {
	e.pushing.Lock()
	defer e.pushing.Unlock()
	body, _ := json.Marshal(e.global()) // a bool and a string: can't fail
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://backend/api/global-message", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := e.proxy.Transport.RoundTrip(req)
	if err == nil {
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNoContent {
			err = errors.New(res.Status)
		}
	}
	if err != nil && !errors.Is(err, errNotConnected) {
		fmt.Fprintf(os.Stderr, "env %s: giving it the global startup message: %v\n", e.Config().Name, err)
	}
}

// follow keeps the backend's state from its event stream, until the
// session closes: the hub follows each backend once, however many windows
// show it, and sends it on in its own stream.
func (e *Env) follow(session *yamux.Session) {
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return session.Open() },
	}}
	defer client.CloseIdleConnections()
	for {
		err := e.readState(client)
		select {
		case <-session.CloseChan():
			return
		case <-time.After(time.Second):
		}
		fmt.Fprintf(os.Stderr, "env %s: its state stream ended (%v); following it again\n", e.Config().Name, err)
	}
}

// readState reads the backend's event stream, keeping each state it sends,
// until the stream ends.
func (e *Env) readState(client *http.Client) error {
	res, err := client.Get("http://backend/api/events")
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return errors.New(res.Status)
	}
	lines := bufio.NewScanner(res.Body)
	lines.Buffer(make([]byte, 64<<10), 64<<20) // a state is one line, long with many tabs
	for lines.Scan() {
		data, ok := bytes.CutPrefix(lines.Bytes(), []byte("data: "))
		if !ok {
			continue
		}
		e.mu.Lock()
		e.backend = append(json.RawMessage(nil), data...)
		e.mu.Unlock()
		e.onChange()
	}
	if err := lines.Err(); err != nil {
		return err
	}
	return io.EOF
}

// Close ends the backend the way a quitting hub does: it closes the pipe, so
// the backend hangs up its sessions, keeping its tabs, and exits. It waits
// for that, and kills a backend that takes longer than a minute. A prepare
// in progress is stopped.
func (e *Env) Close() {
	e.cancel()
	e.mu.Lock()
	session := e.session
	e.mu.Unlock()
	if session != nil {
		_ = session.Close()
	}
	select {
	case <-e.done:
	case <-time.After(time.Minute):
		// The backend may have started since Close looked (run closes its
		// session then): kill the one running now.
		e.mu.Lock()
		cmd := e.cmd
		e.mu.Unlock()
		if cmd != nil {
			_ = cmd.Process.Kill()
		}
		<-e.done
	}
}

// Kill kills the backend if one runs: for a quitting hub that has waited
// long enough. A backend that doesn't stop when its stdin closes (on Linux,
// a tab's job that kept the terminal keeps it waiting for that tab) would
// otherwise outlive the hub, holding its lock, and the next start couldn't
// reach the environment. Its state is safe: saves go to a temporary file,
// renamed into place.
func (e *Env) Kill() {
	e.mu.Lock()
	cmd := e.cmd
	e.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// pipe is the child's stdout to read and its stdin to write; closing it
// closes stdin, which the backend reads as the hub going away.
type pipe struct {
	io.Reader
	w io.WriteCloser
}

func (p pipe) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p pipe) Close() error                { return p.w.Close() }

// lastLine passes a child's stderr on to the hub's, prefixed, and keeps its
// last line: why the child stopped.
type lastLine struct {
	prefix string

	mu   sync.Mutex
	buf  []byte
	last string
}

func (l *lastLine) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		line := strings.TrimSpace(string(l.buf[:i]))
		l.buf = l.buf[i+1:]
		fmt.Fprintln(os.Stderr, l.prefix+line)
		if line != "" {
			l.last = line
		}
	}
}

// Last is the last line that wasn't empty.
func (l *lastLine) Last() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last
}
