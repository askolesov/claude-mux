package backend

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The tab commands (`claude-mux-backend tab …`, tabcmd.go) reach their own
// backend through the hook port, which every tab already reaches: loopback,
// and the token in CLAUDE_MUX_HOOK, new on every start. So a claude in a
// tab, or a script in a terminal tab, can list, open, close, rename, type
// into and read the tabs of its environment, wherever that runs.

// cliRoutes adds the tab commands' API to the hook port, under
// /cli/<token>/.
func cliRoutes(mux *http.ServeMux, m *Manager, token string) {
	handle := func(pattern string, f http.HandlerFunc) { mux.Handle(pattern, tokenOnly(token, f)) }
	handle("GET /cli/{token}/tabs", func(w http.ResponseWriter, _ *http.Request) { respond(w, m.Tree(), nil) })
	handle("POST /cli/{token}/tabs", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Kind    Kind   `json:"kind"`
			Name    string `json:"name"`
			Group   string `json:"group"` // a group's id or name; "" for next to Near
			Top     bool   `json:"top"`   // the environment's top level
			Near    string `json:"near"`  // the tab it goes after, by default
			Cwd     string `json:"cwd"`
			Args    string `json:"args"`
			Message string `json:"message"` // a startup message
			Shell   string `json:"shell"`
			URL     string `json:"url"`
		}
		if !bind(w, r, &req) {
			return
		}
		parent, after, err := m.placeFor(req.Group, req.Top, req.Near)
		if err != nil {
			respond(w, nil, err)
			return
		}
		o := Options{Cwd: req.Cwd, Args: strings.Fields(req.Args), Shell: req.Shell, URL: req.URL,
			StartupMessage: StartupMessage{Enabled: strings.TrimSpace(req.Message) != "", Message: req.Message}}
		if req.Kind == "" {
			req.Kind = KindClaude
		}
		s, err := m.Create(req.Kind, req.Name, parent, after, o)
		if err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, s.View(), nil)
	})
	handle("DELETE /cli/{token}/tabs/{ref}", func(w http.ResponseWriter, r *http.Request) {
		s, err := m.Find(r.PathValue("ref"))
		if err == nil {
			err = m.Close(s.ID)
		}
		respond(w, nil, err)
	})
	handle("PUT /cli/{token}/tabs/{ref}/name", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name string `json:"name"`
		}
		if !bind(w, r, &req) || !check(w, req.Name != "", "name is required") {
			return
		}
		s, err := m.Find(r.PathValue("ref"))
		if err == nil {
			err = m.Rename(s.ID, req.Name)
		}
		respond(w, nil, err)
	})
	handle("POST /cli/{token}/tabs/{ref}/send", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Text  string `json:"text"`
			Enter bool   `json:"enter"`
		}
		if !bind(w, r, &req) {
			return
		}
		s, err := m.Find(r.PathValue("ref"))
		if err == nil {
			err = m.Send(s, req.Text, req.Enter)
		}
		respond(w, nil, err)
	})
	handle("GET /cli/{token}/tabs/{ref}", func(w http.ResponseWriter, r *http.Request) {
		s, err := m.Find(r.PathValue("ref"))
		if err != nil {
			respond(w, nil, err)
			return
		}
		v := s.View()
		respond(w, TabInfo{SessionView: v, Group: m.groupPath(v.Parent)}, nil)
	})
	handle("PUT /cli/{token}/tabs/{ref}/note", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Note string `json:"note"`
		}
		if !bind(w, r, &req) {
			return
		}
		s, err := m.Find(r.PathValue("ref"))
		if err == nil {
			err = m.SetNote(s.ID, req.Note)
		}
		respond(w, nil, err)
	})
	handle("PUT /cli/{token}/tabs/{ref}/place", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Group  string `json:"group"`
			Top    bool   `json:"top"`
			Before string `json:"before"`
			After  string `json:"after"`
		}
		if !bind(w, r, &req) {
			return
		}
		respond(w, nil, m.MoveRef(r.PathValue("ref"), req.Group, req.Top, req.Before, req.After))
	})
	handle("PUT /cli/{token}/tabs/{ref}/settings", func(w http.ResponseWriter, r *http.Request) {
		var req SettingsPatch
		if !bind(w, r, &req) {
			return
		}
		s, err := m.Find(r.PathValue("ref"))
		if err == nil {
			err = m.Patch(s.ID, req)
		}
		respond(w, nil, err)
	})
	handle("POST /cli/{token}/tabs/{ref}/restart", func(w http.ResponseWriter, r *http.Request) {
		s, err := m.Find(r.PathValue("ref"))
		if err == nil && !s.Kind.process() {
			err = errors.New("a browser tab runs nothing here: change its address with `tab set --url`")
		}
		if err == nil {
			err = m.Restart(s.ID)
		}
		respond(w, nil, err)
	})
	handle("POST /cli/{token}/tabs/{ref}/activate", func(w http.ResponseWriter, r *http.Request) {
		s, err := m.Find(r.PathValue("ref"))
		if err == nil {
			m.Activate(s.ID)
		}
		respond(w, nil, err)
	})
	handle("POST /cli/{token}/groups", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name  string `json:"name"`
			Group string `json:"group"`
			Top   bool   `json:"top"`
			Near  string `json:"near"`
		}
		if !bind(w, r, &req) {
			return
		}
		parent, after, err := m.placeFor(req.Group, req.Top, req.Near)
		if err != nil {
			respond(w, nil, err)
			return
		}
		grp, err := m.CreateGroup(req.Name, parent, after)
		respond(w, grp, err)
	})
	handle("PUT /cli/{token}/groups/{ref}/name", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name string `json:"name"`
		}
		if !bind(w, r, &req) || !check(w, req.Name != "", "name is required") {
			return
		}
		grp, err := m.FindGroup(r.PathValue("ref"))
		if err == nil {
			err = m.RenameGroup(grp.ID, req.Name)
		}
		respond(w, nil, err)
	})
	handle("DELETE /cli/{token}/groups/{ref}", func(w http.ResponseWriter, r *http.Request) {
		grp, err := m.FindGroup(r.PathValue("ref"))
		if err == nil {
			err = m.DeleteGroup(grp.ID)
		}
		respond(w, nil, err)
	})
	handle("GET /cli/{token}/tabs/{ref}/screen", func(w http.ResponseWriter, r *http.Request) {
		s, err := m.Find(r.PathValue("ref"))
		if err != nil {
			respond(w, nil, err)
			return
		}
		q := r.URL.Query()
		lines := 40
		if q.Has("lines") {
			lines, _ = strconv.Atoi(q.Get("lines"))
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(s.Screen(lines)))
	})
}

// Activation is a request to show a tab in the window, `tab activate`'s:
// the page that sees At change selects Tab, as a click on it would, and
// brings its window to the front. At is new on every request, so asking for
// the same tab twice shows it twice; a page that opens later sees the last
// one and leaves it be.
type Activation struct {
	Tab string `json:"tab"`
	At  int64  `json:"at"` // when it was asked for, in Unix nanoseconds
}

// Activate asks the windows to show tab id.
func (m *Manager) Activate(id string) {
	m.mu.Lock()
	m.activate = Activation{Tab: id, At: time.Now().UnixNano()}
	m.mu.Unlock()
	m.changes.Notify()
}

// Activated is the last Activate, nil if there was none.
func (m *Manager) Activated() *Activation {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activate.Tab == "" {
		return nil
	}
	a := m.activate
	return &a
}

// TabInfo is one tab as `tab info` shows it: the tab, and the names of the
// groups it is in, outermost first ("bots / secretary"; "" at the top).
type TabInfo struct {
	SessionView
	Group string `json:"group"`
}

// groupPath is the names of a group and the groups above it, outermost
// first, joined with " / ".
func (m *Manager) groupPath(id string) string {
	byID := map[string]Group{}
	for _, g := range m.Groups() {
		byID[g.ID] = g
	}
	var names []string
	for seen := map[string]bool{}; id != "" && !seen[id]; {
		g, ok := byID[id]
		if !ok {
			break
		}
		seen[id] = true
		names = append([]string{g.Name}, names...)
		id = g.Parent
	}
	return strings.Join(names, " / ")
}

// TreeView is the environment's tree as the tab commands list it.
type TreeView struct {
	Groups []Group       `json:"groups"`
	Tabs   []SessionView `json:"tabs"`
}

// Tree is the environment's groups and tabs.
func (m *Manager) Tree() TreeView {
	return TreeView{Groups: m.Groups(), Tabs: m.List()}
}

// Find is a tab by its id, or by its name when exactly one tab has it.
func (m *Manager) Find(ref string) (*Session, error) {
	if s, err := m.Get(ref); err == nil {
		return s, nil
	}
	var found []*Session
	for _, s := range m.all() {
		if s.View().Name == ref {
			found = append(found, s)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("%w: %q", errNotFound, ref)
	case 1:
		return found[0], nil
	}
	return nil, fmt.Errorf("%d tabs are named %q: use an id from `tab list`", len(found), ref)
}

// FindGroup is a group by its id, or by its name when exactly one group has
// it.
func (m *Manager) FindGroup(ref string) (Group, error) {
	var found []Group
	for _, g := range m.Groups() {
		if g.ID == ref {
			return g, nil
		}
		if g.Name == ref {
			found = append(found, g)
		}
	}
	switch len(found) {
	case 0:
		return Group{}, fmt.Errorf("%w: no group %q", errNotFound, ref)
	case 1:
		return found[0], nil
	}
	return Group{}, fmt.Errorf("%d groups are named %q: use an id from `tab list`", len(found), ref)
}

// node is a tab or a group by reference, as its id and parent: an id, or a
// name that only one tab or group has (a tab and a group of one name is
// ambiguous too).
func (m *Manager) node(ref string) (id, parent string, err error) {
	if s, err := m.Get(ref); err == nil {
		v := s.View()
		return v.ID, v.Parent, nil
	}
	for _, g := range m.Groups() {
		if g.ID == ref {
			return g.ID, g.Parent, nil
		}
	}
	s, tabErr := m.Find(ref)
	g, groupErr := m.FindGroup(ref)
	switch {
	case tabErr == nil && groupErr == nil:
		return "", "", fmt.Errorf("a tab and a group are named %q: use an id from `tab list`", ref)
	case tabErr == nil:
		v := s.View()
		return v.ID, v.Parent, nil
	case groupErr == nil:
		return g.ID, g.Parent, nil
	case !errors.Is(tabErr, errNotFound):
		return "", "", tabErr
	case !errors.Is(groupErr, errNotFound):
		return "", "", groupErr
	}
	return "", "", fmt.Errorf("%w: no tab or group %q", errNotFound, ref)
}

// MoveRef moves a tab or a group, by reference: into a group (at its end,
// or before / after one of its children), to the top level, or next to
// another tab or group, in that one's group.
func (m *Manager) MoveRef(ref, group string, top bool, before, after string) error {
	if before != "" && after != "" {
		return errors.New("give --before or --after, not both")
	}
	if group != "" && top {
		return errors.New("give --group or --top, not both")
	}
	id, _, err := m.node(ref)
	if err != nil {
		return err
	}
	var parent, beforeID, afterID string
	nearRef, nearParent, haveNear := "", "", false
	for _, r := range []struct {
		ref string
		dst *string
	}{{before, &beforeID}, {after, &afterID}} {
		if r.ref == "" {
			continue
		}
		nid, np, err := m.node(r.ref)
		if err != nil {
			return err
		}
		if nid == id {
			return fmt.Errorf("can't place %q relative to itself", ref)
		}
		*r.dst, nearRef, nearParent, haveNear = nid, r.ref, np, true
	}
	switch {
	case top:
		parent = ""
	case group != "":
		g, err := m.FindGroup(group)
		if err != nil {
			return err
		}
		parent = g.ID
	case haveNear:
		parent = nearParent
	default:
		return errors.New("where to? give --group, --top, --before or --after")
	}
	if haveNear && nearParent != parent {
		return fmt.Errorf("%q isn't in that group: give --before/--after a tab or group inside it", nearRef)
	}
	return m.Move(id, parent, beforeID, afterID)
}

// SettingsPatch is what `tab set` changes; a nil field stays as it is.
type SettingsPatch struct {
	Cwd       *string `json:"cwd"`
	Args      *string `json:"args"`
	Message   *string `json:"message"`   // the startup message's text (and switches it on)
	MessageOn *bool   `json:"messageOn"` // switches the startup message on or off, keeping its text
	Shell     *string `json:"shell"`
	URL       *string `json:"url"`
}

// Patch changes some of a tab's settings, as Tab settings would save them.
func (m *Manager) Patch(id string, p SettingsPatch) error {
	s, err := m.Get(id)
	if err != nil {
		return err
	}
	v := s.View()
	for _, f := range []struct {
		given bool
		ok    bool
		what  string
	}{
		{p.Message != nil || p.MessageOn != nil || p.Args != nil, v.Kind == KindClaude, "a startup message and arguments are for Claude tabs"},
		{p.Shell != nil, v.Kind == KindTerminal, "a command is for terminal tabs"},
		{p.URL != nil, v.Kind == KindBrowser, "an address is for browser tabs"},
		{p.Cwd != nil, v.Kind != KindBrowser, "a browser tab has no directory"},
	} {
		if f.given && !f.ok {
			return errors.New(f.what)
		}
	}
	o := Options{Cwd: v.Cwd, Args: v.Args, StartupMessage: v.StartupMessage, Shell: v.Shell, URL: v.URL}
	changed := false
	set := func(dst *string, src *string) {
		if src != nil {
			*dst, changed = *src, true
		}
	}
	set(&o.Cwd, p.Cwd)
	set(&o.Shell, p.Shell)
	set(&o.URL, p.URL)
	if p.Args != nil {
		o.Args, changed = strings.Fields(*p.Args), true
	}
	if p.Message != nil {
		o.StartupMessage, changed = StartupMessage{Enabled: strings.TrimSpace(*p.Message) != "", Message: *p.Message}, true
	}
	if p.MessageOn != nil {
		o.StartupMessage.Enabled, changed = *p.MessageOn, true
	}
	if !changed {
		return errors.New("nothing to set")
	}
	return m.Configure(id, o)
}

// placeFor is where a new tab goes: in a group (by id or name) at its end,
// at the top level, or next to the tab near (the caller's own), in its group.
func (m *Manager) placeFor(group string, top bool, near string) (parent, after string, err error) {
	switch {
	case top:
		return "", "", nil
	case group != "":
		g, err := m.FindGroup(group)
		if err != nil {
			return "", "", err
		}
		return g.ID, "", nil
	case near != "":
		if s, err := m.Get(near); err == nil {
			v := s.View()
			return v.Parent, v.ID, nil
		}
		// The caller's tab is gone: the top level.
	}
	return "", "", nil
}

// Send types text into a tab's terminal, then Enter unless enter is false
// (typeLine).
func (m *Manager) Send(s *Session, text string, enter bool) error {
	if !s.running() {
		return errors.New("nothing runs in that tab")
	}
	if !enter {
		s.write([]byte(text))
		return nil
	}
	<-s.typeLine(text)
	return nil
}

// ansi matches terminal escape sequences: CSI, OSC and the two-byte ones.
var ansi = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[@-Z\\-_]`)

// Screen is the last n lines of what a tab printed, as plain text: escapes
// taken out and carriage returns resolved. What a full-screen program drew
// in place is approximate.
func (s *Session) Screen(n int) string {
	if n <= 0 || n > 2000 {
		n = 40
	}
	s.mu.Lock()
	raw := string(s.scrollback)
	s.mu.Unlock()
	text := ansi.ReplaceAllString(raw, "")
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if i := strings.LastIndex(line, "\r"); i >= 0 {
			line = line[i+1:]
		}
		lines = append(lines, strings.TrimRight(line, " \t"))
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n") + "\n"
}
