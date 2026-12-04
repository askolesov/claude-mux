package backend

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// The tab commands (`claude-mux-backend tab …`, tabcmd.go) reach their own
// backend through the hook port, which every tab already reaches: loopback,
// and the token in CLAUDE_MUX_HOOK, new on every start. So a claude in a
// tab, or a script in a terminal tab, can list, open, close, rename, type
// into and read the tabs of its environment, wherever that runs.

// cliRoutes adds the tab commands' API to the hook port, under
// /cli/<token>/.
func cliRoutes(r *gin.Engine, m *Manager, token string) {
	g := r.Group("/cli/:token", func(c *gin.Context) {
		if c.Param("token") != token {
			c.AbortWithStatus(http.StatusForbidden)
		}
	})
	g.GET("/tabs", func(c *gin.Context) { respond(c, m.Tree(), nil) })
	g.POST("/tabs", func(c *gin.Context) {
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
		if !bind(c, &req) {
			return
		}
		parent, after, err := m.placeFor(req.Group, req.Top, req.Near)
		if err != nil {
			respond(c, nil, err)
			return
		}
		o := Options{Cwd: req.Cwd, Args: strings.Fields(req.Args), Resume: ResumeOff, Shell: req.Shell, URL: req.URL}
		if strings.TrimSpace(req.Message) != "" {
			o.Resume, o.ResumeMessage = ResumeCustom, req.Message
		}
		if req.Kind == "" {
			req.Kind = KindClaude
		}
		s, err := m.Create(req.Kind, req.Name, parent, after, o)
		if err != nil {
			respond(c, nil, err)
			return
		}
		m.changes.Notify()
		respond(c, s.View(), nil)
	})
	g.DELETE("/tabs/:ref", func(c *gin.Context) {
		s, err := m.Find(c.Param("ref"))
		if err == nil {
			err = m.Close(s.ID)
		}
		respond(c, nil, err)
	})
	g.PUT("/tabs/:ref/name", func(c *gin.Context) {
		var req struct {
			Name string `json:"name" binding:"required"`
		}
		if !bind(c, &req) {
			return
		}
		s, err := m.Find(c.Param("ref"))
		if err == nil {
			err = m.Rename(s.ID, req.Name)
		}
		respond(c, nil, err)
	})
	g.POST("/tabs/:ref/send", func(c *gin.Context) {
		var req struct {
			Text  string `json:"text"`
			Enter bool   `json:"enter"`
		}
		if !bind(c, &req) {
			return
		}
		s, err := m.Find(c.Param("ref"))
		if err == nil {
			err = m.Send(s, req.Text, req.Enter)
		}
		respond(c, nil, err)
	})
	g.GET("/tabs/:ref/screen", func(c *gin.Context) {
		s, err := m.Find(c.Param("ref"))
		if err != nil {
			respond(c, nil, err)
			return
		}
		lines, _ := strconv.Atoi(c.DefaultQuery("lines", "40"))
		c.String(http.StatusOK, s.Screen(lines))
	})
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

// placeFor is where a new tab goes: in a group (by id or name) at its end,
// at the top level, or next to the tab near (the caller's own), in its group.
func (m *Manager) placeFor(group string, top bool, near string) (parent, after string, err error) {
	switch {
	case top:
		return "", "", nil
	case group != "":
		for _, g := range m.Groups() {
			if g.ID == group || g.Name == group {
				return g.ID, "", nil
			}
		}
		return "", "", fmt.Errorf("%w: no group %q", errNotFound, group)
	case near != "":
		if s, err := m.Get(near); err == nil {
			v := s.View()
			return v.Parent, v.ID, nil
		}
		// The caller's tab is gone: the top level.
	}
	return "", "", nil
}

// Send types text into a tab's terminal, then Enter on its own: text and
// Enter that arrive together are a paste to claude, which keeps the Enter
// as a newline.
func (m *Manager) Send(s *Session, text string, enter bool) error {
	if !s.running() {
		return errors.New("nothing runs in that tab")
	}
	if text != "" {
		s.write([]byte(text))
	}
	if enter {
		if text != "" {
			time.Sleep(enterDelay)
		}
		s.write([]byte("\r"))
	}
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
