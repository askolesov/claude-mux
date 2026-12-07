package backend

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/askolesov/claude-mux/internal/stream"
	"github.com/gin-gonic/gin"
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
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())

	api := r.Group("/api")
	api.GET("/state", h.state)
	api.GET("/events", h.events)
	api.POST("/sessions", h.create)
	api.PUT("/sessions/:id", h.configure)
	api.PUT("/sessions/:id/name", h.rename)
	api.DELETE("/sessions/:id", h.close)
	api.POST("/sessions/:id/start", h.start)
	api.POST("/sessions/:id/restart", h.restart)
	api.POST("/sessions/:id/seen", h.seen)
	api.GET("/sessions/:id/term", h.term)
	api.POST("/sessions/:id/files", h.saveFile)
	api.POST("/groups", h.createGroup)
	api.PUT("/groups/:id", h.renameGroup)
	api.DELETE("/groups/:id", h.deleteGroup)
	api.PUT("/nodes/:id/place", h.move)
	api.GET("/dirs", h.dirs)
	api.GET("/dial", h.dial)
	api.PUT("/global-message", h.setGlobalMessage)
	api.POST("/claude/check", h.checkClaude)
	api.POST("/claude/install", h.installClaude)
	return r
}

// NewHookHandler serves the hook port: claude's hooks post here, through
// `claude-mux-backend hook`. The token, new on every start, keeps other users
// of a shared host from posting statuses.
func NewHookHandler(m *Manager, token string) http.Handler {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	// Route on the escaped path, so a tab or group named "org/repo" (sent as
	// org%2Frepo) is one path segment; the parameter comes back unescaped.
	r.UseRawPath, r.UnescapePathValues = true, true
	r.Use(gin.Recovery())
	r.POST("/hook/:token/:id", tokenOnly(token), func(c *gin.Context) {
		var p HookPayload
		if !bind(c, &p) {
			return
		}
		respond(c, nil, m.ApplyHook(c.Param("id"), p))
	})
	cliRoutes(r, m, token)
	return r
}

// tokenOnly refuses a request on the hook port whose :token isn't the
// port's, comparing in constant time so that the time taken tells nothing
// of the token.
func tokenOnly(token string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if subtle.ConstantTimeCompare([]byte(c.Param("token")), []byte(token)) != 1 {
			c.AbortWithStatus(http.StatusForbidden)
		}
	}
}

// bind reads the request's JSON body into v, or answers 400 and says so.
func bind(c *gin.Context, v any) bool {
	if err := c.ShouldBindJSON(v); err != nil {
		respond(c, nil, err)
		return false
	}
	return true
}

// respond writes v, or maps err to its status.
func respond(c *gin.Context, v any, err error) {
	switch {
	case errors.Is(err, errNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
	case err != nil:
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	case v == nil:
		c.Status(http.StatusNoContent)
	default:
		c.JSON(http.StatusOK, v)
	}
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

func (h *Handler) state(c *gin.Context) { c.JSON(http.StatusOK, h.snapshot()) }

// events streams the whole state on every change.
func (h *Handler) events(c *gin.Context) {
	stream.Events(c, &h.m.changes, func() any { return h.snapshot() })
}

func (h *Handler) create(c *gin.Context) {
	var req struct {
		Kind   Kind   `json:"kind" binding:"required"`
		Name   string `json:"name"`
		Parent string `json:"parent"`
		After  string `json:"after"` // a child of parent to go after; "" for its end
		optionsRequest
	}
	if !bind(c, &req) {
		return
	}
	s, err := h.m.Create(req.Kind, req.Name, req.Parent, req.After, req.options())
	if err != nil {
		respond(c, nil, err)
		return
	}
	respond(c, s.View(), nil)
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
func (h *Handler) configure(c *gin.Context) {
	var req optionsRequest
	if bind(c, &req) {
		respond(c, nil, h.m.Configure(c.Param("id"), req.options()))
	}
}

func (h *Handler) rename(c *gin.Context) {
	var req struct {
		Name string `json:"name" binding:"required"`
	}
	if bind(c, &req) {
		respond(c, nil, h.m.Rename(c.Param("id"), req.Name))
	}
}

// saveFile keeps a file dropped or pasted into a tab, and answers its path
// for the page to type in. The body is JSON, as the hub requires of writes.
func (h *Handler) saveFile(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxFile*2)
	var req struct {
		Name string `json:"name" binding:"required"`
		Data []byte `json:"data"` // base64
	}
	if !bind(c, &req) {
		return
	}
	path, err := h.m.SaveFile(c.Param("id"), req.Name, req.Data)
	respond(c, gin.H{"path": path}, err)
}

// dirs completes a directory path as it is typed in New tab: the
// directories that the last part of prefix starts, here.
func (h *Handler) dirs(c *gin.Context) {
	c.JSON(http.StatusOK, completeDir(c.Query("prefix")))
}

func (h *Handler) createGroup(c *gin.Context) {
	var req struct {
		Name   string `json:"name" binding:"required"`
		Parent string `json:"parent"`
		After  string `json:"after"`
	}
	if !bind(c, &req) {
		return
	}
	g, err := h.m.CreateGroup(req.Name, req.Parent, req.After)
	respond(c, g, err)
}

func (h *Handler) renameGroup(c *gin.Context) {
	var req struct {
		Name string `json:"name" binding:"required"`
	}
	if !bind(c, &req) {
		return
	}
	respond(c, nil, h.m.RenameGroup(c.Param("id"), req.Name))
}

func (h *Handler) deleteGroup(c *gin.Context) { respond(c, nil, h.m.DeleteGroup(c.Param("id"))) }

// move places a tab or a group: into parent, before or after one of its
// children, or at its end.
func (h *Handler) move(c *gin.Context) {
	var req struct {
		Parent string `json:"parent"`
		Before string `json:"before"`
		After  string `json:"after"`
	}
	if !bind(c, &req) {
		return
	}
	respond(c, nil, h.m.Move(c.Param("id"), req.Parent, req.Before, req.After))
}

// setGlobalMessage takes the message every tab gets before its own; the hub
// sends it on every change.
func (h *Handler) setGlobalMessage(c *gin.Context) {
	var g StartupMessage
	if bind(c, &g) {
		h.m.SetGlobalMessage(g)
		respond(c, nil, nil)
	}
}

func (h *Handler) checkClaude(c *gin.Context) { respond(c, h.m.CheckClaude(), nil) }

// installClaude runs claude's official installer, which takes a while, and
// streams its output as it comes. The install goes on if the page goes away.
func (h *Handler) installClaude(c *gin.Context) {
	out := stream.NewLines(c)
	out.End(h.m.InstallClaude(context.WithoutCancel(c.Request.Context()), out))
}

func (h *Handler) close(c *gin.Context)   { respond(c, nil, h.m.Close(c.Param("id"))) }
func (h *Handler) start(c *gin.Context)   { respond(c, nil, h.m.Start(c.Param("id"))) }
func (h *Handler) restart(c *gin.Context) { respond(c, nil, h.m.Restart(c.Param("id"))) }
func (h *Handler) seen(c *gin.Context)    { respond(c, nil, h.m.MarkSeen(c.Param("id"))) }

// term bridges a terminal in the page to a session's pty. The page sends
// JSON text frames ({"t":"in","d":…} or {"t":"resize","c":…,"r":…}); the
// backend sends the pty's raw output as binary frames.
func (h *Handler) term(c *gin.Context) {
	s, err := h.m.Get(c.Param("id"))
	if err != nil {
		respond(c, nil, err)
		return
	}
	ws, err := upgrader.Upgrade(c.Writer, c.Request, nil)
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
