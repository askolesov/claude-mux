package backend

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/askolesov/claude-mux/internal/stream"
	"github.com/gorilla/websocket"
)

// The default CheckOrigin rejects cross-origin upgrades, so another site
// open in the browser can't reach a terminal.
var upgrader = websocket.Upgrader{}

// Handler is the backend's API, over its Manager.
type Handler struct {
	m *Manager
}

// NewHandler serves the backend's API. Only the hub reaches it, over the
// backend's stdio, so it trusts every request; the hub checks them.
func NewHandler(m *Manager) http.Handler {
	h := &Handler{m: m}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", h.state)
	mux.HandleFunc("GET /api/events", h.events)
	mux.HandleFunc("POST /api/sessions", h.create)
	mux.HandleFunc("PUT /api/sessions/{id}", h.configure)
	mux.HandleFunc("PUT /api/sessions/{id}/name", h.rename)
	mux.HandleFunc("PUT /api/sessions/{id}/note", h.note)
	mux.HandleFunc("DELETE /api/sessions/{id}", h.close)
	mux.HandleFunc("POST /api/sessions/{id}/start", h.start)
	mux.HandleFunc("POST /api/sessions/{id}/restart", h.restart)
	mux.HandleFunc("POST /api/sessions/{id}/seen", h.seen)
	mux.HandleFunc("GET /api/sessions/{id}/term", h.term)
	mux.HandleFunc("POST /api/sessions/{id}/files", h.saveFile)
	mux.HandleFunc("POST /api/groups", h.createGroup)
	mux.HandleFunc("PUT /api/groups/{id}", h.renameGroup)
	mux.HandleFunc("DELETE /api/groups/{id}", h.deleteGroup)
	mux.HandleFunc("PUT /api/nodes/{id}/place", h.move)
	mux.HandleFunc("GET /api/dirs", h.dirs)
	mux.HandleFunc("GET /api/dial", h.dial)
	mux.HandleFunc("PUT /api/global-message", h.setGlobalMessage)
	mux.HandleFunc("POST /api/claude/check", h.checkClaude)
	mux.HandleFunc("POST /api/claude/install", h.installClaude)
	return recoverPanics(mux)
}

// NewHookHandler serves the hook port: claude's hooks post here, through
// `claude-mux-backend hook`. The token, new on every start, keeps other users
// of a shared host from posting statuses. The mux routes on the escaped
// path, so a tab or group named "org/repo" (sent as org%2Frepo) is one path
// segment; the parameter comes back unescaped.
func NewHookHandler(m *Manager, token string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST /hook/{token}/{id}", tokenOnly(token, func(w http.ResponseWriter, r *http.Request) {
		var p HookPayload
		if !bind(w, r, &p) {
			return
		}
		respond(w, nil, m.ApplyHook(r.PathValue("id"), p))
	}))
	cliRoutes(mux, m, token)
	return recoverPanics(mux)
}

// tokenOnly refuses a request on the hook port whose {token} isn't the
// port's, comparing in constant time so that the time taken tells nothing
// of the token.
func tokenOnly(token string, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.PathValue("token")), []byte(token)) != 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next(w, r)
	})
}

// recoverPanics answers 500 to a request whose handler panicked, and logs
// the panic with its stack.
func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			if p == http.ErrAbortHandler { //nolint:errorlint // a sentinel net/http panics with, never wrapped
				panic(p)
			}
			log.Printf("claude-mux-backend: panic serving %s %s: %v\n%s", r.Method, r.URL.Path, p, debug.Stack())
			w.WriteHeader(http.StatusInternalServerError)
		}()
		next.ServeHTTP(w, r)
	})
}

// bind reads the request's JSON body into v, or answers 400 and says so.
func bind(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		respond(w, nil, err)
		return false
	}
	return true
}

// check answers 400 with msg unless ok: a field the request must have.
func check(w http.ResponseWriter, ok bool, msg string) bool {
	if !ok {
		respond(w, nil, errors.New(msg))
	}
	return ok
}

// respond writes v, or maps err to its status.
func respond(w http.ResponseWriter, v any, err error) {
	switch {
	case errors.Is(err, errNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case err != nil:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case v == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(w, http.StatusOK, v)
	}
}

// writeJSON answers status with v as JSON.
func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// StateView is the backend's whole state, as the page gets it.
type StateView struct {
	Claude     Claude        `json:"claude"`
	Sessions   []SessionView `json:"sessions"`
	Groups     []Group       `json:"groups"`
	DefaultCwd string        `json:"defaultCwd"`
	Activate   *Activation   `json:"activate,omitempty"` // the last `tab activate`
}

func (h *Handler) snapshot() StateView {
	return StateView{Claude: h.m.Claude(), Sessions: h.m.List(), Groups: h.m.Groups(), DefaultCwd: h.m.defaultCwd,
		Activate: h.m.Activated()}
}

func (h *Handler) state(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, h.snapshot())
}

// events streams the whole state on every change.
func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	stream.Events(w, r, &h.m.changes, func() any { return h.snapshot() })
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind   Kind   `json:"kind"`
		Name   string `json:"name"`
		Parent string `json:"parent"`
		After  string `json:"after"` // a child of parent to go after; "" for its end
		optionsRequest
	}
	if !bind(w, r, &req) || !check(w, req.Kind != "", "kind is required") {
		return
	}
	s, err := h.m.Create(req.Kind, req.Name, req.Parent, req.After, req.options())
	if err != nil {
		respond(w, nil, err)
		return
	}
	respond(w, s.View(), nil)
}

// optionsRequest is a tab's Options as New tab and Tab settings send them:
// the arguments as one line.
type optionsRequest struct {
	Cwd            string         `json:"cwd"`
	Args           string         `json:"args"`
	StartupMessage StartupMessage `json:"startupMessage"`
	Shell          string         `json:"shell"`
	URL            string         `json:"url"`
}

func (r optionsRequest) options() Options {
	return Options{Cwd: r.Cwd, Args: strings.Fields(r.Args), StartupMessage: r.StartupMessage, Shell: r.Shell, URL: r.URL}
}

// configure takes the tab's settings as Tab settings saves them.
func (h *Handler) configure(w http.ResponseWriter, r *http.Request) {
	var req optionsRequest
	if bind(w, r, &req) {
		respond(w, nil, h.m.Configure(r.PathValue("id"), req.options()))
	}
}

func (h *Handler) rename(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if bind(w, r, &req) && check(w, req.Name != "", "name is required") {
		respond(w, nil, h.m.Rename(r.PathValue("id"), req.Name))
	}
}

// note sets the text shown after a tab's name, as `tab note` does: the
// window sends what a browser tab's page asked for (window.claudeMux.note).
func (h *Handler) note(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Note string `json:"note"`
	}
	if bind(w, r, &req) {
		respond(w, nil, h.m.SetNote(r.PathValue("id"), req.Note))
	}
}

// saveFile keeps a file dropped or pasted into a tab, and answers its path
// for the page to type in. The body is JSON, as the hub requires of writes.
func (h *Handler) saveFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFile*2)
	var req struct {
		Name string `json:"name"`
		Data []byte `json:"data"` // base64
	}
	if !bind(w, r, &req) || !check(w, req.Name != "", "name is required") {
		return
	}
	path, err := h.m.SaveFile(r.PathValue("id"), req.Name, req.Data)
	respond(w, map[string]string{"path": path}, err)
}

// dirs completes a directory path as it is typed in New tab: the
// directories that the last part of prefix starts, here.
func (h *Handler) dirs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, completeDir(r.URL.Query().Get("prefix")))
}

func (h *Handler) createGroup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string `json:"name"`
		Parent string `json:"parent"`
		After  string `json:"after"`
	}
	if !bind(w, r, &req) || !check(w, req.Name != "", "name is required") {
		return
	}
	g, err := h.m.CreateGroup(req.Name, req.Parent, req.After)
	respond(w, g, err)
}

func (h *Handler) renameGroup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !bind(w, r, &req) || !check(w, req.Name != "", "name is required") {
		return
	}
	respond(w, nil, h.m.RenameGroup(r.PathValue("id"), req.Name))
}

func (h *Handler) deleteGroup(w http.ResponseWriter, r *http.Request) {
	respond(w, nil, h.m.DeleteGroup(r.PathValue("id")))
}

// move places a tab or a group: into parent, before or after one of its
// children, or at its end.
func (h *Handler) move(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Parent string `json:"parent"`
		Before string `json:"before"`
		After  string `json:"after"`
	}
	if !bind(w, r, &req) {
		return
	}
	respond(w, nil, h.m.Move(r.PathValue("id"), req.Parent, req.Before, req.After))
}

// setGlobalMessage takes the message every tab gets before its own; the hub
// sends it on every change.
func (h *Handler) setGlobalMessage(w http.ResponseWriter, r *http.Request) {
	var g StartupMessage
	if bind(w, r, &g) {
		h.m.SetGlobalMessage(g)
		respond(w, nil, nil)
	}
}

func (h *Handler) checkClaude(w http.ResponseWriter, _ *http.Request) {
	respond(w, h.m.CheckClaude(), nil)
}

// installClaude runs claude's official installer, which takes a while, and
// streams its output as it comes. The install goes on if the page goes away.
func (h *Handler) installClaude(w http.ResponseWriter, r *http.Request) {
	out := stream.NewLines(w)
	out.End(h.m.InstallClaude(context.WithoutCancel(r.Context()), out))
}

func (h *Handler) close(w http.ResponseWriter, r *http.Request) {
	respond(w, nil, h.m.Close(r.PathValue("id")))
}

func (h *Handler) start(w http.ResponseWriter, r *http.Request) {
	respond(w, nil, h.m.Start(r.PathValue("id")))
}

func (h *Handler) restart(w http.ResponseWriter, r *http.Request) {
	respond(w, nil, h.m.Restart(r.PathValue("id")))
}

func (h *Handler) seen(w http.ResponseWriter, r *http.Request) {
	respond(w, nil, h.m.MarkSeen(r.PathValue("id")))
}

// term bridges a terminal in the page to a session's pty. The page sends
// JSON text frames ({"t":"in","d":…} or {"t":"resize","c":…,"r":…}); the
// backend sends the pty's raw output as binary frames.
func (h *Handler) term(w http.ResponseWriter, r *http.Request) {
	s, err := h.m.Get(r.PathValue("id"))
	if err != nil {
		respond(w, nil, err)
		return
	}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = ws.Close() }()

	backlog, out := s.attach()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if ws.WriteMessage(websocket.BinaryMessage, backlog) != nil {
			return
		}
		for p := range out {
			if ws.WriteMessage(websocket.BinaryMessage, p) != nil {
				return
			}
		}
	}()

	for {
		_, data, err := ws.ReadMessage()
		if err != nil {
			break
		}
		var msg struct {
			T string `json:"t"`
			D string `json:"d"`
			C uint16 `json:"c"`
			R uint16 `json:"r"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.T {
		case "in":
			s.write([]byte(msg.D))
		case "resize":
			s.resize(msg.C, msg.R)
		}
	}
	s.detach(out)
	close(out)
	<-done
}
