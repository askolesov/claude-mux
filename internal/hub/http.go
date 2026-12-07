package hub

import (
	"crypto/subtle"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"runtime"
	"strings"

	"github.com/askolesov/claude-mux/internal/stream"
	"github.com/gin-gonic/gin"
)

// handler serves the hub's API, over its Hub; the page reaches it from this
// machine only (localOnly), with the hub's key (keyed).
type handler struct {
	hub     *Hub
	key     string
	desktop *Desktop
}

// KeyHeader carries the hub's key on the page's requests; a WebSocket,
// which can't have headers of its own, has it in its query (key=…).
const KeyHeader = "X-Claude-Mux-Key"

// Handler serves the page at /, the hub's own API under /hub/, and each
// environment's backend under /env/<id>/, with the prefix cut. Everything
// but the page's own files (index.html, its script, styles and fonts, which
// hold no secrets) needs key; the window does what d offers (/hub/desktop),
// none for nil.
func (h *Hub) Handler(key string, d *Desktop) http.Handler {
	hh := handler{hub: h, key: key, desktop: d}
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery(), localOnly)

	web, _ := fs.Sub(webFS, "web") // a fixed path in the embedded files: can't fail
	vendor, _ := fs.Sub(web, "vendor")
	r.GET("/", func(c *gin.Context) { c.FileFromFS("/", http.FS(web)) })
	r.StaticFileFS("/app.js", "app.js", http.FS(web))
	r.StaticFileFS("/style.css", "style.css", http.FS(web))
	r.StaticFS("/vendor", http.FS(vendor))

	hub := r.Group("/hub", hh.keyed)
	hub.GET("/ws", hh.state)
	hub.GET("/info", hh.info)
	hub.POST("/open-log", hh.openLog)
	hub.POST("/pick-folder", hh.pickFolder)
	hub.GET("/targets/:kind", hh.targets)
	hub.POST("/environments", hh.addEnv)
	hub.PUT("/environments/order", hh.reorderEnvs)
	hub.POST("/environments/:id/reconnect", hh.reconnectEnv)
	hub.PUT("/environments/:id", hh.renameEnv)
	hub.DELETE("/environments/:id", hh.removeEnv)
	hub.PUT("/settings", hh.setSettings)
	hub.POST("/update/check", hh.checkUpdate)
	hub.POST("/update/install", hh.install)
	hub.POST("/update/seen", hh.seenWhatsNew)
	hub.POST("/browse", hh.browse)
	desktop := hub.Group("/desktop", hh.hasDesktop)
	desktop.POST("/notify", hh.notify)
	desktop.POST("/open", hh.openLink)
	desktop.POST("/paths", hh.filePaths)
	desktop.POST("/badge", hh.badge)
	desktop.POST("/window", hh.newWindow)
	desktop.POST("/raise", hh.raise)

	r.Any("/env/:id/*path", hh.keyed, hh.toEnv)
	return r
}

// bind reads the request's JSON body into v, or answers 400 and says so.
func bind(c *gin.Context, v any) bool {
	if err := c.ShouldBindJSON(v); err != nil {
		respond(c, nil, err)
		return false
	}
	return true
}

// respond writes v, or maps err to its status, as the backend's API does.
func respond(c *gin.Context, v any, err error) {
	switch {
	case errors.Is(err, errNoEnv):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
	case err != nil:
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	case v == nil:
		c.Status(http.StatusNoContent)
	default:
		c.JSON(http.StatusOK, v)
	}
}

// state streams everything the page shows over a WebSocket, on every
// change: the environments with each backend's own state, what this
// machine can add, the update state and the settings.
func (hh handler) state(c *gin.Context) {
	h := hh.hub
	stream.WebSocket(c, &h.changes, func() any {
		envs := h.list()
		views := make([]EnvView, 0, len(envs))
		for _, e := range envs {
			views = append(views, e.View())
		}
		return gin.H{"version": h.version, "platform": runtime.GOOS + "-" + runtime.GOARCH,
			"kinds": h.connectors.Kinds(), "stateDir": h.stateDir,
			"envs": views, "update": h.updates.View(), "settings": h.st.get().Settings,
			"desktop": hh.desktop != nil}
	})
}

// info says a hub runs here, its version, and whether it has a window of
// its own to do what the page's desktop requests ask: a second start asks
// it before showing this hub's page, in a window or the browser, instead of
// starting its own.
func (hh handler) info(c *gin.Context) {
	respond(c, gin.H{"version": hh.hub.version, "desktop": hh.desktop != nil}, nil)
}

func (hh handler) openLog(c *gin.Context) { respond(c, nil, openLog(hh.hub.stateDir)) }

// pickFolder shows this machine's folder picker, for the local New tab.
func (hh handler) pickFolder(c *gin.Context) {
	var req struct {
		Start string `json:"start"`
	}
	if !bind(c, &req) {
		return
	}
	path, err := pickFolder(c.Request.Context(), req.Start)
	respond(c, gin.H{"path": path}, err)
}

func (hh handler) targets(c *gin.Context) {
	respond(c, hh.hub.connectors.Targets(Kind(c.Param("kind"))), nil)
}

func (hh handler) addEnv(c *gin.Context) {
	var req struct {
		Name   string `json:"name"`
		Kind   Kind   `json:"kind" binding:"required"`
		Target string `json:"target" binding:"required"`
	}
	if bind(c, &req) {
		respond(c, nil, hh.hub.Add(req.Name, req.Kind, req.Target))
	}
}

func (hh handler) reorderEnvs(c *gin.Context) {
	var req struct {
		IDs []string `json:"ids" binding:"required"`
	}
	if bind(c, &req) {
		respond(c, nil, hh.hub.Reorder(req.IDs))
	}
}

func (hh handler) reconnectEnv(c *gin.Context) { respond(c, nil, hh.hub.Reconnect(c.Param("id"))) }

func (hh handler) renameEnv(c *gin.Context) {
	var req struct {
		Name string `json:"name" binding:"required"`
	}
	if bind(c, &req) {
		respond(c, nil, hh.hub.Rename(c.Param("id"), req.Name))
	}
}

func (hh handler) removeEnv(c *gin.Context) { respond(c, nil, hh.hub.Remove(c.Param("id"))) }

// setSettings changes the settings the body names (Hub.SetSettings).
func (hh handler) setSettings(c *gin.Context) {
	patch, err := c.GetRawData()
	if err == nil {
		err = hh.hub.SetSettings(patch)
	}
	respond(c, nil, err)
}

func (hh handler) checkUpdate(c *gin.Context) {
	respond(c, nil, hh.hub.updates.Check(c.Request.Context()))
}

// install restarts the hub on a release of the channel: newer (an update)
// or older (going back), streaming its progress ({"step": …}). It goes on
// if the page goes away.
func (hh handler) install(c *gin.Context) {
	var req struct {
		Version string `json:"version" binding:"required"`
	}
	if !bind(c, &req) {
		return
	}
	out := stream.NewLines(c)
	out.End(hh.hub.updates.Install(req.Version, func(step string) { out.Send(gin.H{"step": step}) }))
}

// seenWhatsNew notes that What's new was shown, so no window shows it again.
func (hh handler) seenWhatsNew(c *gin.Context) {
	hh.hub.updates.SeenWhatsNew()
	respond(c, nil, nil)
}

// browse answers where a browser tab shows an address of its environment
// (env, its id): the address on the page proxy for its origin (browse.go),
// on a new one for a hard reload (fresh).
func (hh handler) browse(c *gin.Context) {
	var req struct {
		Env   string `json:"env" binding:"required"`
		URL   string `json:"url" binding:"required"`
		Fresh bool   `json:"fresh"`
	}
	if !bind(c, &req) {
		return
	}
	e := hh.hub.env(req.Env)
	if e == nil {
		respond(c, nil, errNoEnv)
		return
	}
	u, err := hh.hub.pages.open(e, req.URL, req.Fresh)
	respond(c, gin.H{"url": u}, err)
}

// hasDesktop turns away the window's own requests (/hub/desktop) when
// there is no window: the page in the browser uses the browser's own.
func (hh handler) hasDesktop(c *gin.Context) {
	if hh.desktop == nil {
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "no window of claude-mux's own here"})
	}
}

// notify posts a notification for the page: the app's web view has no
// Notification API of its own.
func (hh handler) notify(c *gin.Context) {
	var req struct {
		Title string `json:"title" binding:"required"`
		Body  string `json:"body"`
	}
	if bind(c, &req) {
		hh.desktop.Notify(req.Title, req.Body)
		respond(c, nil, nil)
	}
}

// openLink opens a link clicked in a terminal, or a browser tab's page, in
// the default browser: the window's web view opens no windows of its own.
func (hh handler) openLink(c *gin.Context) {
	var req struct {
		URL string `json:"url" binding:"required"`
	}
	if bind(c, &req) {
		respond(c, nil, hh.desktop.Open(req.URL))
	}
}

// filePaths gives the paths of the files just dropped on the window or
// copied, which a web page never learns: a local tab then gets the files
// where they are.
func (hh handler) filePaths(c *gin.Context) {
	var req struct {
		From string `json:"from" binding:"required,oneof=drag clipboard"`
	}
	if bind(c, &req) {
		respond(c, gin.H{"paths": hh.desktop.Paths(req.From)}, nil)
	}
}

// badge sets the Dock icon's badge: the count of tabs that wait, or "".
func (hh handler) badge(c *gin.Context) {
	var req struct {
		Label string `json:"label"`
	}
	if bind(c, &req) {
		hh.desktop.Badge(req.Label)
		respond(c, nil, nil)
	}
}

// newWindow opens another window of the app's own on this hub.
func (hh handler) newWindow(c *gin.Context) {
	hh.desktop.NewWindow()
	respond(c, nil, nil)
}

// raise brings the app and its windows to the front, for a page that was
// asked to show a tab (`tab activate`).
func (hh handler) raise(c *gin.Context) {
	hh.desktop.Raise()
	respond(c, nil, nil)
}

// toEnv forwards a request to an environment's backend, with
// /env/<id> cut from its path.
func (hh handler) toEnv(c *gin.Context) {
	e := hh.hub.env(c.Param("id"))
	if e == nil {
		respond(c, nil, errNoEnv)
		return
	}
	c.Request.URL.Path = c.Param("path")
	c.Request.URL.RawPath = ""
	e.ServeHTTP(c.Writer, c.Request)
}

// localOnly turns away requests that didn't come from this machine's own
// page: a foreign Host (DNS rebinding), a foreign Origin, or a cross-site
// write sent as a form instead of JSON. Anything that reaches a backend can
// start processes. And no page may frame the hub's: a site in a browser tab
// could otherwise lay it, with the window's key, invisibly over a decoy and
// have a click and some typing land in a terminal. The page's own CSP is a
// meta tag, which can't say frame-ancestors.
func localOnly(c *gin.Context) {
	c.Header("Content-Security-Policy", "frame-ancestors 'none'")
	c.Header("X-Frame-Options", "DENY")
	host, _, err := net.SplitHostPort(c.Request.Host)
	if err != nil || (host != "127.0.0.1" && host != "localhost") {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	if o := c.GetHeader("Origin"); o != "" && o != "http://"+c.Request.Host {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	if c.Request.Method != http.MethodGet && c.Request.ContentLength > 0 &&
		!strings.HasPrefix(c.ContentType(), "application/json") {
		c.AbortWithStatus(http.StatusUnsupportedMediaType)
		return
	}
	c.Next()
}

// keyed turns away a request without the hub's key, the secret of this start
// that only the windows it opens get (in the page's address): the port takes
// connections from any program on this machine, other users' and a
// container's (host.docker.internal) among them, which can name the host
// 127.0.0.1 and send no Origin, and the API starts processes. The key is
// taken out of the request once checked, so it reaches no backend and no
// log.
func (hh handler) keyed(c *gin.Context) {
	r := c.Request
	got := r.Header.Get(KeyHeader)
	q := r.URL.Query()
	if got == "" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		got = q.Get("key")
	}
	if hh.key == "" || subtle.ConstantTimeCompare([]byte(got), []byte(hh.key)) != 1 {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "no key: open claude-mux again"})
		return
	}
	r.Header.Del(KeyHeader)
	if q.Has("key") {
		q.Del("key")
		r.URL.RawQuery = q.Encode()
		r.RequestURI = r.URL.RequestURI()
	}
	c.Next()
}
