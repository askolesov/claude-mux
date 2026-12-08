//go:build !windows

package backend

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// tabCmd runs `tab args…` as the tab self would, against m.
func tabCmd(t *testing.T, srv *httptest.Server, self string, args ...string) (string, int) {
	t.Helper()
	t.Setenv("CLAUDE_MUX_HOOK", srv.URL+"/hook/tok/"+self)
	var out, errOut bytes.Buffer
	code := Tab(args, &out, &errOut)
	return out.String() + errOut.String(), code
}

func TestTabCommands(t *testing.T) {
	shellOverride = "/bin/sh"
	t.Cleanup(func() { shellOverride = "" })
	m := newTestManager(t)
	srv := httptest.NewServer(NewHookHandler(m, "tok"))
	defer srv.Close()
	me, err := m.Create(KindTerminal, "me", "", "", Options{})
	if err != nil {
		t.Fatal(err)
	}
	g, _ := m.CreateGroup("web", "", "")

	out, code := tabCmd(t, srv, me.ID, "new", "terminal", "--name", "worker", "--cwd", os.TempDir())
	if code != 0 || !strings.Contains(out, "worker") {
		t.Fatalf("new: %d %s", code, out)
	}
	w, err := m.Find("worker")
	if err != nil || w.View().Parent != "" || w.View().Order <= me.View().Order {
		t.Fatalf("not next to me: %v %+v", err, w.View())
	}
	if out, code = tabCmd(t, srv, me.ID, "new", "browser", "--url", "localhost:3000", "--group", "web"); code != 0 {
		t.Fatalf("new browser: %s", out)
	}
	out, _ = tabCmd(t, srv, me.ID, "list")
	for _, want := range []string{"* " + me.ID, "web/", "worker", "http://localhost:3000"} {
		if !strings.Contains(out, want) {
			t.Errorf("list has no %q:\n%s", want, out)
		}
	}
	if b, _ := m.Find("localhost:3000"); b == nil || b.View().Parent != g.ID {
		t.Error("the browser tab isn't in its group")
	}

	if out, code = tabCmd(t, srv, me.ID, "send", "worker", "echo", "hello-from-tab"); code != 0 {
		t.Fatalf("send: %s", out)
	}
	waitFor(t, "the echo", func() bool {
		out, _ = tabCmd(t, srv, me.ID, "screen", "worker", "--lines", "5")
		return strings.Contains(out, "\nhello-from-tab")
	})
	if strings.Contains(out, "\x1b") {
		t.Errorf("escapes on the screen: %q", out)
	}

	if out, code = tabCmd(t, srv, me.ID, "rename", "worker", "builder"); code != 0 || w.View().Name != "builder" {
		t.Fatalf("rename: %s %q", out, w.View().Name)
	}
	if out, code = tabCmd(t, srv, me.ID, "close", "builder"); code != 0 {
		t.Fatalf("close: %s", out)
	}
	if _, err := m.Find("builder"); err == nil {
		t.Error("still there after close")
	}
	if out, code = tabCmd(t, srv, me.ID, "close", "nope"); code == 0 || !strings.Contains(out, "nope") {
		t.Errorf("closing a missing tab: %d %s", code, out)
	}
}

func TestTabCommandsNeedTheToken(t *testing.T) {
	m := newTestManager(t)
	srv := httptest.NewServer(NewHookHandler(m, "tok"))
	defer srv.Close()
	t.Setenv("CLAUDE_MUX_HOOK", srv.URL+"/hook/wrong/x")
	var out bytes.Buffer
	if code := Tab([]string{"list"}, &out, &out); code == 0 {
		t.Errorf("listed with a wrong token: %s", out.String())
	}
}

func TestTabOutsideATab(t *testing.T) {
	t.Setenv("CLAUDE_MUX_HOOK", "")
	var out bytes.Buffer
	if code := Tab([]string{"list"}, &out, &out); code != 2 || !strings.Contains(out.String(), "not in a claude-mux tab") {
		t.Errorf("%d %s", code, out.String())
	}
}

func TestPluginSkill(t *testing.T) {
	dir := writePlugin(t.TempDir())
	skill, err := os.ReadFile(dir + "/skills/tabs/SKILL.md")
	if err != nil || !strings.HasPrefix(string(skill), "---\nname: tabs\n") || !strings.Contains(string(skill), "tab send TAB TEXT") {
		t.Fatalf("%v\n%s", err, skill)
	}
	if _, err := os.Stat(dir + "/.claude-plugin/plugin.json"); err != nil {
		t.Error(err)
	}
}

func TestTabMoveAndGroups(t *testing.T) {
	shellOverride = "/bin/sh"
	t.Cleanup(func() { shellOverride = "" })
	m := newTestManager(t)
	srv := httptest.NewServer(NewHookHandler(m, "tok"))
	defer srv.Close()
	me, _ := m.Create(KindTerminal, "me", "", "", Options{})
	bots, _ := m.CreateGroup("bots", "", "")
	sub, _ := m.CreateGroup("secretary", bots.ID, "")
	a, _ := m.Create(KindTerminal, "a", sub.ID, "", Options{})
	b, _ := m.Create(KindTerminal, "b", bots.ID, "", Options{})

	// group new / rename
	out, code := tabCmd(t, srv, me.ID, "group", "new", "planner", "--group", "bots")
	if code != 0 || !strings.Contains(out, "planner") {
		t.Fatalf("group new: %d %s", code, out)
	}
	if out, code = tabCmd(t, srv, me.ID, "group", "rename", "planner", "plans"); code != 0 {
		t.Fatalf("group rename: %s", out)
	}
	var plans Group
	for _, g := range m.Groups() {
		if g.Name == "plans" {
			plans = g
		}
	}
	if plans.Parent != bots.ID {
		t.Fatalf("group not in bots: %+v", plans)
	}

	// move a tab into a group, before a sibling; then to the top level
	if out, code = tabCmd(t, srv, me.ID, "move", "a", "--group", "bots", "--before", "b"); code != 0 {
		t.Fatalf("move: %s", out)
	}
	if v := a.View(); v.Parent != bots.ID || v.Order >= b.View().Order {
		t.Fatalf("a not before b in bots: %+v vs %+v", v, b.View())
	}
	if out, code = tabCmd(t, srv, me.ID, "move", "b", "--top"); code != 0 || b.View().Parent != "" {
		t.Fatalf("move --top: %s %+v", out, b.View())
	}
	if out, code = tabCmd(t, srv, me.ID, "move", "b", "--after", "a"); code != 0 || b.View().Parent != bots.ID ||
		b.View().Order <= a.View().Order {
		t.Fatalf("move --after (into a's group): %s %+v", out, b.View())
	}
	// a group moves too, by name
	if out, code = tabCmd(t, srv, me.ID, "move", "plans", "--top"); code != 0 {
		t.Fatalf("move group: %s", out)
	}
	for _, g := range m.Groups() {
		if g.ID == plans.ID && g.Parent != "" {
			t.Errorf("group not moved to top: %+v", g)
		}
	}

	// group delete: what it held moves up, no tab closes
	_, _ = tabCmd(t, srv, me.ID, "move", "a", "--group", "secretary")
	if out, code = tabCmd(t, srv, me.ID, "group", "delete", "secretary"); code != 0 {
		t.Fatalf("group delete: %s", out)
	}
	if v := a.View(); v.Parent != bots.ID || !a.running() {
		t.Errorf("a after its group was deleted: %+v running=%v", v, a.running())
	}

	// errors
	for _, args := range [][]string{
		{"move", "a"}, // nowhere to go
		{"move", "a", "--group", "bots", "--top"},      // two places
		{"move", "a", "--before", "b", "--after", "b"}, // both
		{"move", "nope", "--top"},
		{"group", "delete", "nope"},
		{"group", "frob"},
	} {
		if out, code := tabCmd(t, srv, me.ID, args...); code == 0 {
			t.Errorf("%q succeeded: %s", args, out)
		}
	}
	_, _ = m.CreateGroup("dup", "", "")
	_, _ = m.CreateGroup("dup", "", "")
	if out, code := tabCmd(t, srv, me.ID, "group", "delete", "dup"); code == 0 || !strings.Contains(out, "2 groups") {
		t.Errorf("ambiguous group name: %d %s", code, out)
	}
}

func TestTabSetAndRestart(t *testing.T) {
	shellOverride = "/bin/sh"
	t.Cleanup(func() { shellOverride = "" })
	m := newTestManager(t)
	srv := httptest.NewServer(NewHookHandler(m, "tok"))
	defer srv.Close()
	me, _ := m.Create(KindTerminal, "me", "", "", Options{})
	w, _ := m.Create(KindTerminal, "w", "", "", Options{Cwd: os.TempDir()})
	b, _ := m.Create(KindBrowser, "b", "", "", Options{URL: "http://localhost:1"})
	// a Claude tab that runs nothing (no claude in tests)
	cl := &Session{SavedTab: SavedTab{ID: "c1", Kind: KindClaude, Name: "cl", Cwd: os.TempDir(), Args: []string{"--chrome"}}}
	m.mu.Lock()
	m.sessions = append(m.sessions, cl)
	m.mu.Unlock()

	// a startup message on, then off; other settings untouched
	if out, code := tabCmd(t, srv, me.ID, "set", "cl", "--message", "/bot-secretary"); code != 0 {
		t.Fatalf("set --message: %s", out)
	}
	if v := cl.View(); !v.StartupMessage.Enabled || v.StartupMessage.Message != "/bot-secretary" || v.Cwd == "" ||
		len(v.Args) != 1 {
		t.Fatalf("after set: %+v", v.SavedTab)
	}
	if out, code := tabCmd(t, srv, me.ID, "set", "cl", "--no-message"); code != 0 {
		t.Fatalf("set --no-message: %s", out)
	}
	if v := cl.View(); v.StartupMessage.Enabled || v.StartupMessage.Message != "/bot-secretary" {
		t.Fatalf("--no-message should switch it off and keep the text: %+v", v.StartupMessage)
	}
	if out, code := tabCmd(t, srv, me.ID, "set", "cl", "--message-on"); code != 0 || !cl.View().StartupMessage.Enabled {
		t.Fatalf("--message-on: %s %+v", out, cl.View().StartupMessage)
	}
	if out, code := tabCmd(t, srv, me.ID, "set", "cl", "--args", "--chrome --verbose"); code != 0 || len(cl.View().Args) != 2 {
		t.Fatalf("set --args: %s %+v", out, cl.View().Args)
	}
	if out, code := tabCmd(t, srv, me.ID, "set", "b", "--url", "http://localhost:2"); code != 0 ||
		b.View().URL != "http://localhost:2" {
		t.Fatalf("set --url: %s %+v", out, b.View().SavedTab)
	}
	for _, args := range [][]string{
		{"set", "w"}, // nothing to set
		{"set", "w", "--message", "x", "--no-message"},
		{"set", "nope", "--message", "x"},
		{"set", "w", "--message", "x"}, // a terminal takes no startup message
		{"set", "b", "--cwd", "/tmp"},  // a browser tab has no directory
	} {
		if out, code := tabCmd(t, srv, me.ID, args...); code == 0 {
			t.Errorf("%q succeeded: %s", args, out)
		}
	}

	// restart: the process is replaced
	waitFor(t, "w running", w.running)
	if out, code := tabCmd(t, srv, me.ID, "restart", "w"); code != 0 {
		t.Fatalf("restart: %s", out)
	}
	waitFor(t, "w running again", w.running)
}

func TestTabMoveEdges(t *testing.T) {
	shellOverride = "/bin/sh"
	t.Cleanup(func() { shellOverride = "" })
	m := newTestManager(t)
	srv := httptest.NewServer(NewHookHandler(m, "tok"))
	defer srv.Close()
	me, _ := m.Create(KindTerminal, "me", "", "", Options{})
	bots, _ := m.CreateGroup("bots", "", "")
	sec, _ := m.CreateGroup("secretary", bots.ID, "")
	tab, _ := m.Create(KindTerminal, "secretary", sec.ID, "", Options{})
	br, _ := m.Create(KindBrowser, "page", "", "", Options{URL: "http://localhost:1"})

	// a tab and a group share a name: refused, by id it works
	if out, code := tabCmd(t, srv, me.ID, "move", "secretary", "--top"); code == 0 || !strings.Contains(out, "id") {
		t.Errorf("ambiguous tab/group name moved: %d %s", code, out)
	}
	if out, code := tabCmd(t, srv, me.ID, "move", tab.ID, "--group", "bots"); code != 0 || tab.View().Parent != bots.ID {
		t.Fatalf("move by id: %s", out)
	}
	// a group into its own descendant
	if out, code := tabCmd(t, srv, me.ID, "move", "bots", "--group", sec.ID); code == 0 {
		t.Errorf("group moved into itself: %s", out)
	}
	// relative to itself, and an anchor outside --group: clear errors naming the ref
	if out, code := tabCmd(t, srv, me.ID, "move", "me", "--before", "me"); code == 0 || !strings.Contains(out, "itself") {
		t.Errorf("before itself: %d %s", code, out)
	}
	if out, code := tabCmd(t, srv, me.ID, "move", "me", "--group", sec.ID, "--after", "page"); code == 0 || !strings.Contains(out, `"page"`) {
		t.Errorf("anchor outside the group: %d %s", code, out)
	}
	// names with a slash
	if out, code := tabCmd(t, srv, me.ID, "group", "new", "org/repo", "--top"); code != 0 {
		t.Fatalf("group new with slash: %s", out)
	}
	if out, code := tabCmd(t, srv, me.ID, "group", "rename", "org/repo", "repo"); code != 0 {
		t.Errorf("group rename with slash: %s", out)
	}
	if out, code := tabCmd(t, srv, me.ID, "rename", "page", "a/b"); code != 0 {
		t.Fatalf("rename to slash: %s", out)
	}
	if out, code := tabCmd(t, srv, me.ID, "move", "a/b", "--group", "bots"); code != 0 || br.View().Parent != bots.ID {
		t.Errorf("move a tab named with a slash: %s", out)
	}
	// restart of a browser tab is refused
	if out, code := tabCmd(t, srv, me.ID, "restart", br.ID); code == 0 {
		t.Errorf("restarted a browser tab: %s", out)
	}
	// new --group with an ambiguous group name
	_, _ = m.CreateGroup("dup", "", "")
	_, _ = m.CreateGroup("dup", "", "")
	if out, code := tabCmd(t, srv, me.ID, "group", "new", "x", "--group", "dup"); code == 0 {
		t.Errorf("group new into an ambiguous group: %s", out)
	}
	// flattening: delete the inner group, what it held moves up
	if out, code := tabCmd(t, srv, me.ID, "group", "delete", sec.ID); code != 0 {
		t.Fatalf("delete: %s", out)
	}
}

func TestTabActivate(t *testing.T) {
	m := newTestManager(t)
	srv := httptest.NewServer(NewHookHandler(m, "tok"))
	defer srv.Close()
	me, _ := m.Create(KindBrowser, "me", "", "", Options{URL: "http://localhost:1"})
	other, _ := m.Create(KindBrowser, "other", "", "", Options{URL: "http://localhost:2"})
	if m.Activated() != nil {
		t.Fatalf("activated before any: %+v", m.Activated())
	}

	if out, code := tabCmd(t, srv, me.ID, "activate", "other"); code != 0 {
		t.Fatalf("activate by name: %s", out)
	}
	first := m.Activated()
	if first == nil || first.Tab != other.ID || first.At == 0 {
		t.Fatalf("after activate: %+v", first)
	}
	// the same tab again is a new request; self is this tab
	if out, code := tabCmd(t, srv, me.ID, "activate", "other"); code != 0 || m.Activated().At == first.At {
		t.Fatalf("activate again: %s %+v", out, m.Activated())
	}
	if out, code := tabCmd(t, srv, me.ID, "activate", "self"); code != 0 || m.Activated().Tab != me.ID {
		t.Fatalf("activate self: %s %+v", out, m.Activated())
	}
	// the page reads it in the state the hub follows
	data, _ := json.Marshal((&Handler{m: m}).snapshot())
	if !strings.Contains(string(data), `"activate":{"tab":"`+me.ID+`"`) {
		t.Errorf("state without the activation: %s", data)
	}

	// no such tab: a non-zero exit that says so, and nothing changes
	before := *m.Activated()
	if out, code := tabCmd(t, srv, me.ID, "activate", "nope"); code == 0 || !strings.Contains(out, "nope") {
		t.Errorf("activate of a missing tab: %d %s", code, out)
	}
	if out, code := tabCmd(t, srv, me.ID, "activate"); code == 0 || !strings.Contains(out, "usage") {
		t.Errorf("activate without a tab: %d %s", code, out)
	}
	if *m.Activated() != before {
		t.Errorf("a refused activate changed it: %+v", m.Activated())
	}
}

func TestTabInfoAndNote(t *testing.T) {
	shellOverride = "/bin/sh"
	t.Cleanup(func() { shellOverride = "" })
	m := newTestManager(t)
	srv := httptest.NewServer(NewHookHandler(m, "tok"))
	defer srv.Close()
	g, _ := m.CreateGroup("now", "", "")
	me, _ := m.Create(KindTerminal, "robinhood", g.ID, "", Options{})
	other, _ := m.Create(KindTerminal, "other", "", "", Options{})

	// info: this tab by default, a named one, JSON
	out, code := tabCmd(t, srv, me.ID, "info")
	if code != 0 {
		t.Fatalf("info: %s", out)
	}
	for _, want := range []string{"id: " + me.ID, "name: robinhood", "kind: terminal", "group: now", "status: "} {
		if !strings.Contains(out, want) {
			t.Errorf("info has no %q:\n%s", want, out)
		}
	}
	if out, _ := tabCmd(t, srv, me.ID, "info", "other"); !strings.Contains(out, "id: "+other.ID) {
		t.Errorf("info other:\n%s", out)
	}
	out, _ = tabCmd(t, srv, me.ID, "info", "--json")
	var v struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Group string `json:"group"`
		Note  string `json:"note"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.ID != me.ID || v.Group != "now" {
		t.Fatalf("info --json: %v %s", err, out)
	}

	// note: set on self, shown by info and list, the name untouched; cleared
	if out, code := tabCmd(t, srv, me.ID, "note", "self", "👀 Mike: review #812"); code != 0 {
		t.Fatalf("note: %s", out)
	}
	if vv := me.View(); vv.Note != "👀 Mike: review #812" || vv.Name != "robinhood" {
		t.Fatalf("after note: %+v", vv.SavedTab)
	}
	if out, _ := tabCmd(t, srv, me.ID, "info"); !strings.Contains(out, "note: 👀 Mike: review #812") {
		t.Errorf("info shows no note:\n%s", out)
	}
	if out, _ := tabCmd(t, srv, me.ID, "list"); !strings.Contains(out, "robinhood (👀 Mike: review #812)") {
		t.Errorf("list shows no note:\n%s", out)
	}
	if out, code := tabCmd(t, srv, me.ID, "rename", "self", "rh"); code != 0 || me.View().Note == "" {
		t.Errorf("rename dropped the note: %s %+v", out, me.View().SavedTab)
	}
	if out, code := tabCmd(t, srv, me.ID, "note", "self", ""); code != 0 || me.View().Note != "" {
		t.Errorf("clear: %s %+v", out, me.View().SavedTab)
	}
	// the note survives a restart of the manager (it is saved)
	_, _ = tabCmd(t, srv, me.ID, "note", "self", "⏳ CI")
	m2 := &Manager{stateFile: m.stateFile, defaultCwd: m.defaultCwd}
	if err := m2.load(); err != nil {
		t.Fatal(err)
	}
	if s, err := m2.Get(me.ID); err != nil || s.View().Note != "⏳ CI" {
		t.Errorf("note not saved: %v", err)
	}
	// one line, capped
	if out, code := tabCmd(t, srv, me.ID, "note", "self", strings.Repeat("é", 200)); code != 0 {
		t.Errorf("200 runes refused: %s", out)
	}
	if out, code := tabCmd(t, srv, me.ID, "note", "self", "   "); code != 0 || me.View().Note != "" {
		t.Errorf("blank note not cleared: %s %q", out, me.View().Note)
	}
	if out, code := tabCmd(t, srv, me.ID, "note", "self", "⏳", "CI", "on", "#3863"); code != 0 || me.View().Note != "⏳ CI on #3863" {
		t.Errorf("unquoted words: %s %q", out, me.View().Note)
	}
	for _, args := range [][]string{{"note", "self", "a\nb"}, {"note", "self", "a\u2028b"}, {"note", "self", "a\x1b[31mb"},
		{"note", "self", "a\tb"}, {"note", "self", strings.Repeat("x", 201)}, {"note"}, {"note", "self"}, {"note", "nope", "x"}} {
		if out, code := tabCmd(t, srv, me.ID, args...); code == 0 {
			t.Errorf("%q succeeded: %s", args, out)
		}
	}
}
