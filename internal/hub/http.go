package hub

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/askolesov/claude-mux/internal/stream"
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
	mux := http.NewServeMux()
	for _, rt := range hh.routes() {
		mux.Handle(rt.pattern, rt.handler)
	}
	return recoverPanics(localOnly(mux))
}

// route is one of the hub's routes: a ServeMux pattern and what serves it.
type route struct {
	pattern string
	handler http.Handler
}

// routes lists every route of the hub, each with the checks it needs.
func (hh handler) routes() []route {
	web, _ := fs.Sub(webFS, "web") // a fixed path in the embedded files: can't fail
	vendor, _ := fs.Sub(web, "vendor")
	files := http.FileServerFS(web)
	keyed := func(pattern string, f http.HandlerFunc) route { return route{pattern, hh.keyed(f)} }
	desktop := func(pattern string, f http.HandlerFunc) route { return route{pattern, hh.keyed(hh.hasDesktop(f))} }
	return []route{
		{"GET /{$}", files},
		{"GET /app.js", files},
		{"GET /style.css", files},
		{"GET /vendor/", http.StripPrefix("/vendor", http.FileServerFS(vendor))},

		keyed("GET /hub/ws", hh.state),
		keyed("GET /hub/info", hh.info),
		keyed("POST /hub/open-log", hh.openLog),
		keyed("POST /hub/pick-folder", hh.pickFolder),
		keyed("GET /hub/targets/{kind}", hh.targets),
		keyed("POST /hub/environments", hh.addEnv),
		keyed("PUT /hub/environments/order", hh.reorderEnvs),
		keyed("POST /hub/environments/{id}/reconnect", hh.reconnectEnv),
		keyed("PUT /hub/environments/{id}", hh.renameEnv),
		keyed("DELETE /hub/environments/{id}", hh.removeEnv),
		keyed("PUT /hub/settings", hh.setSettings),
		keyed("POST /hub/update/check", hh.checkUpdate),
		keyed("POST /hub/update/install", hh.install),
		keyed("POST /hub/update/seen", hh.seenWhatsNew),
		keyed("POST /hub/browse", hh.browse),
		desktop("POST /hub/desktop/notify", hh.notify),
		desktop("POST /hub/desktop/open", hh.openLink),
		desktop("POST /hub/desktop/paths", hh.filePaths),
		desktop("POST /hub/desktop/badge", hh.badge),
		desktop("POST /hub/desktop/window", hh.newWindow),
		desktop("POST /hub/desktop/raise", hh.raise),

		keyed("/env/{id}/{path...}", hh.toEnv),
	}
}

// recoverPanics answers 500 to a request whose handler panicked, and logs
// the panic with its stack: to hub.log, when the hub was started from
// Finder or Explorer.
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
			log.Printf("claude-mux: panic serving %s %s: %v\n%s", r.Method, r.URL.Path, p, debug.Stack())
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

// respond writes v, or maps err to its status, as the backend's API does.
func respond(w http.ResponseWriter, v any, err error) {
	switch {
	case errors.Is(err, errNoEnv):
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

// state streams everything the page shows over a WebSocket, on every
// change: the environments with each backend's own state, what this
// machine can add, the update state and the settings.
func (hh handler) state(w http.ResponseWriter, r *http.Request) {
	h := hh.hub
	stream.WebSocket(w, r, &h.changes, func() any {
		envs := h.list()
		views := make([]EnvView, 0, len(envs))
		for _, e := range envs {
			views = append(views, e.View())
		}
		return map[string]any{"version": h.version, "platform": runtime.GOOS + "-" + runtime.GOARCH,
			"kinds": h.connectors.Kinds(), "stateDir": h.stateDir,
			"envs": views, "update": h.updates.View(), "settings": h.st.get().Settings,
			"desktop": hh.desktop != nil}
	})
}

// info says a hub runs here, its version, and whether it has a window of
// its own to do what the page's desktop requests ask: a second start asks
// it before showing this hub's page, in a window or the browser, instead of
// starting its own.
func (hh handler) info(w http.ResponseWriter, r *http.Request) {
	respond(w, map[string]any{"version": hh.hub.version, "desktop": hh.desktop != nil}, nil)
}

func (hh handler) openLog(w http.ResponseWriter, r *http.Request) {
	respond(w, nil, openLog(hh.hub.stateDir))
}

// pickFolder shows this machine's folder picker, for the local New tab.
func (hh handler) pickFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Start string `json:"start"`
	}
	if !bind(w, r, &req) {
		return
	}
	path, err := pickFolder(r.Context(), req.Start)
	respond(w, map[string]any{"path": path}, err)
}

func (hh handler) targets(w http.ResponseWriter, r *http.Request) {
	respond(w, hh.hub.connectors.Targets(Kind(r.PathValue("kind"))), nil)
}

func (hh handler) addEnv(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string `json:"name"`
		Kind   Kind   `json:"kind"`
		Target string `json:"target"`
	}
	if bind(w, r, &req) && check(w, req.Kind != "", "kind is required") && check(w, req.Target != "", "target is required") {
		respond(w, nil, hh.hub.Add(req.Name, req.Kind, req.Target))
	}
}

func (hh handler) reorderEnvs(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if bind(w, r, &req) && check(w, req.IDs != nil, "ids is required") {
		respond(w, nil, hh.hub.Reorder(req.IDs))
	}
}

func (hh handler) reconnectEnv(w http.ResponseWriter, r *http.Request) {
	respond(w, nil, hh.hub.Reconnect(r.PathValue("id")))
}

func (hh handler) renameEnv(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if bind(w, r, &req) && check(w, req.Name != "", "name is required") {
		respond(w, nil, hh.hub.Rename(r.PathValue("id"), req.Name))
	}
}

func (hh handler) removeEnv(w http.ResponseWriter, r *http.Request) {
	respond(w, nil, hh.hub.Remove(r.PathValue("id")))
}

// setSettings changes the settings the body names (Hub.SetSettings).
func (hh handler) setSettings(w http.ResponseWriter, r *http.Request) {
	patch, err := io.ReadAll(r.Body)
	if err == nil {
		err = hh.hub.SetSettings(patch)
	}
	respond(w, nil, err)
}

func (hh handler) checkUpdate(w http.ResponseWriter, r *http.Request) {
	respond(w, nil, hh.hub.updates.Check(r.Context()))
}

// install restarts the hub on a release of the channel: newer (an update)
// or older (going back), streaming its progress ({"step": …}). It goes on
// if the page goes away.
func (hh handler) install(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Version string `json:"version"`
	}
	if !bind(w, r, &req) || !check(w, req.Version != "", "version is required") {
		return
	}
	out := stream.NewLines(w)
	out.End(hh.hub.updates.Install(req.Version, func(step string) { out.Send(map[string]any{"step": step}) }))
}

// seenWhatsNew notes that What's new was shown, so no window shows it again.
func (hh handler) seenWhatsNew(w http.ResponseWriter, r *http.Request) {
	hh.hub.updates.SeenWhatsNew()
	respond(w, nil, nil)
}

// browse answers where a browser tab shows an address of its environment
// (env, its id): the address on the page proxy for its origin (browse.go),
// on a new one for a hard reload (fresh).
func (hh handler) browse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Env   string `json:"env"`
		URL   string `json:"url"`
		Fresh bool   `json:"fresh"`
	}
	if !bind(w, r, &req) || !check(w, req.Env != "", "env is required") || !check(w, req.URL != "", "url is required") {
		return
	}
	e := hh.hub.env(req.Env)
	if e == nil {
		respond(w, nil, errNoEnv)
		return
	}
	u, err := hh.hub.pages.open(e, req.URL, req.Fresh)
	respond(w, map[string]any{"url": u}, err)
}

// hasDesktop turns away the window's own requests (/hub/desktop) when
// there is no window: the page in the browser uses the browser's own.
func (hh handler) hasDesktop(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if hh.desktop == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no window of claude-mux's own here"})
			return
		}
		next(w, r)
	}
}

// notify posts a notification for the page: the app's web view has no
// Notification API of its own.
func (hh handler) notify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if bind(w, r, &req) && check(w, req.Title != "", "title is required") {
		hh.desktop.Notify(req.Title, req.Body)
		respond(w, nil, nil)
	}
}

// openLink opens a link clicked in a terminal, or a browser tab's page, in
// the default browser: the window's web view opens no windows of its own.
func (hh handler) openLink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if bind(w, r, &req) && check(w, req.URL != "", "url is required") {
		respond(w, nil, hh.desktop.Open(req.URL))
	}
}

// filePaths gives the paths of the files just dropped on the window or
// copied, which a web page never learns: a local tab then gets the files
// where they are.
func (hh handler) filePaths(w http.ResponseWriter, r *http.Request) {
	var req struct {
		From string `json:"from"`
	}
	if bind(w, r, &req) && check(w, req.From == "drag" || req.From == "clipboard", "from must be drag or clipboard") {
		respond(w, map[string]any{"paths": hh.desktop.Paths(req.From)}, nil)
	}
}

// badge sets the Dock icon's badge: the count of tabs that wait, or "".
func (hh handler) badge(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Label string `json:"label"`
	}
	if bind(w, r, &req) {
		hh.desktop.Badge(req.Label)
		respond(w, nil, nil)
	}
}

// newWindow opens another window of the app's own on this hub.
func (hh handler) newWindow(w http.ResponseWriter, r *http.Request) {
	hh.desktop.NewWindow()
	respond(w, nil, nil)
}

// raise brings the app and its windows to the front, for a page that was
// asked to show a tab (`tab activate`).
func (hh handler) raise(w http.ResponseWriter, r *http.Request) {
	hh.desktop.Raise()
	respond(w, nil, nil)
}

// toEnv forwards a request to an environment's backend, with
// /env/<id> cut from its path.
func (hh handler) toEnv(w http.ResponseWriter, r *http.Request) {
	e := hh.hub.env(r.PathValue("id"))
	if e == nil {
		respond(w, nil, errNoEnv)
		return
	}
	r.URL.Path = "/" + r.PathValue("path")
	r.URL.RawPath = ""
	e.ServeHTTP(w, r)
}

// localOnly turns away requests that didn't come from this machine's own
// page: a foreign Host (DNS rebinding), a foreign Origin, or a cross-site
// write sent as a form instead of JSON. Anything that reaches a backend can
// start processes. And no page may frame the hub's: a site in a browser tab
// could otherwise lay it, with the window's key, invisibly over a decoy and
// have a click and some typing land in a terminal. The page's own CSP is a
// meta tag, which can't say frame-ancestors.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		w.Header().Set("X-Frame-Options", "DENY")
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil || (host != "127.0.0.1" && host != "localhost") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.ContentLength > 0 &&
			!strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// keyed turns away a request without the hub's key, the secret of this start
// that only the windows it opens get (in the page's address): the port takes
// connections from any program on this machine, other users' and a
// container's (host.docker.internal) among them, which can name the host
// 127.0.0.1 and send no Origin, and the API starts processes. The key is
// taken out of the request once checked, so it reaches no backend and no
// log.
func (hh handler) keyed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get(KeyHeader)
		q := r.URL.Query()
		if got == "" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			got = q.Get("key")
		}
		if hh.key == "" || subtle.ConstantTimeCompare([]byte(got), []byte(hh.key)) != 1 {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "no key: open claude-mux again"})
			return
		}
		r.Header.Del(KeyHeader)
		if q.Has("key") {
			q.Del("key")
			r.URL.RawQuery = q.Encode()
			r.RequestURI = r.URL.RequestURI()
		}
		next.ServeHTTP(w, r)
	})
}
