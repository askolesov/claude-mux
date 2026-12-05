//go:build !windows

package backend

import (
	"bytes"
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
