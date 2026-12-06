package hub

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/askolesov/claude-mux/internal/backend"
)

func TestReorder(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.envs = append(h.envs, newEnv(EnvConfig{ID: "d3v60x01", Name: "devbox", Kind: KindSSH, Target: "devbox"}, nil, nil, func() {}))
	if err := h.Reorder([]string{"local"}); err == nil {
		t.Error("a missing environment was accepted")
	}
	if err := h.Reorder([]string{"devbox", "local"}); err == nil {
		t.Error("ordered by name")
	}
	if err := h.Reorder([]string{"d3v60x01", "local"}); err != nil {
		t.Fatal(err)
	}
	if envs := h.st.get().Environments; len(envs) != 2 || envs[0].Name != "devbox" {
		t.Errorf("saved %+v", envs)
	}
}

// TestPagePolicy checks that the page carries its Content Security Policy,
// and has nothing the policy would block: no inline script or handler.
func TestRename(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.envs = append(h.envs, newEnv(EnvConfig{ID: "d3v60x01", Name: "devbox", Kind: KindSSH, Target: "devbox"}, nil, nil, func() {}))
	if err := h.Rename("local", "here"); err == nil {
		t.Error("renamed local")
	}
	if err := h.Rename("devbox", "build-box"); !errors.Is(err, errNoEnv) {
		t.Errorf("renamed by name: %v", err)
	}
	// A name follows a tab's rule: one line, not empty; and it fits the row.
	for _, bad := range []string{"", "  ", "build\nbox", "build\rbox", strings.Repeat("ж", maxNameLen+1)} {
		if err := h.Rename("d3v60x01", bad); err == nil {
			t.Errorf("took the name %q", bad)
		}
	}
	for _, good := range []string{"alex@devbox", "build box", "сборка 🚀", strings.Repeat("ж", maxNameLen)} {
		if err := h.Rename("d3v60x01", good); err != nil {
			t.Errorf("refused the name %q: %v", good, err)
		}
	}
	if err := h.Rename("d3v60x01", "  padded  "); err != nil || h.env("d3v60x01").Config().Name != "padded" {
		t.Errorf("a padded name: %v, %q", err, h.env("d3v60x01").Config().Name)
	}
	// A name is a label: another environment may have it too.
	if err := h.Rename("d3v60x01", "local"); err != nil {
		t.Fatal(err)
	}
	if err := h.Rename("d3v60x01", "build-box"); err != nil {
		t.Fatal(err)
	}
	if envs := h.st.get().Environments; envs[1].ID != "d3v60x01" || envs[1].Name != "build-box" || envs[1].Target != "devbox" {
		t.Errorf("saved %+v", envs)
	}
}

// Every environment added gets an id of its own, whatever its name.
func TestAddGivesIDs(t *testing.T) {
	c := Connectors{SSH: []string{"false"}} // found, and fails to connect
	if !slices.Contains(c.Kinds(), KindSSH) {
		t.Skip("no false to stand in for ssh")
	}
	h, err := New(t.TempDir(), Backends{}, c, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.Add("devbox", KindSSH, "devbox"); err != nil {
			t.Fatal(err)
		}
	}
	// Without a name, the target is the name, as the Connect dialog says.
	if err := h.Add("", KindSSH, "alex@devbox"); err != nil {
		t.Fatal(err)
	}
	envs := h.st.get().Environments
	if len(envs) != 4 || envs[1].ID == "" || envs[1].ID == envs[2].ID || envs[1].ID == localID || envs[3].Name != "alex@devbox" {
		t.Errorf("saved %+v", envs)
	}
	for _, e := range envs[1:] {
		if err := h.Remove(e.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// An environment is routed by its id: a rename changes nothing for its
// backend's API, its terminals' WebSockets among them.
func TestStartupMessageLimit(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	long := `{"startupMessage":{"enabled":true,"message":"` + strings.Repeat("x", backend.MaxStartupMessage+1) + `"}}`
	if err := h.SetSettings([]byte(long)); err == nil {
		t.Error("took a startup message over the limit")
	}
	if err := h.SetSettings([]byte(`{"startupMessage":{"enabled":true,"message":"you were restarted"}}`)); err != nil {
		t.Fatal(err)
	}
	want := backend.StartupMessage{Enabled: true, Message: "you were restarted"}
	if got := h.st.get().Settings.StartupMessage; got != want {
		t.Errorf("stored %+v", got)
	}
}

// A window saves only what it changed: what another window or the hub
// changed meanwhile stays.
func TestSetSettingsMerges(t *testing.T) {
	h, err := New(t.TempDir(), Backends{}, Connectors{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	set := func(patch string) {
		t.Helper()
		if err := h.SetSettings([]byte(patch)); err != nil {
			t.Fatal(err)
		}
	}
	set(`{"channel":"rc","everyDays":7,"startupMessage":{"enabled":true,"message":"hi"},"page":{"theme":"dark","termSize":14}}`)
	h.st.change(func(st *hubState) { st.Settings.CheckUpdates = false }) // going back
	held := h.st.get().Settings.Page                                     // a copy of the state, as a window's view has
	set(`{"page":{"theme":"light"}}`)
	set(`{"startupMessage":{"enabled":false}}`)
	got := h.st.get().Settings
	want := Settings{CheckUpdates: false, EveryDays: 7, Channel: ChannelRC,
		StartupMessage: backend.StartupMessage{Enabled: false, Message: "hi"}}
	if got.CheckUpdates != want.CheckUpdates || got.EveryDays != want.EveryDays || got.Channel != want.Channel || got.StartupMessage != want.StartupMessage {
		t.Errorf("settings %+v, want %+v", got, want)
	}
	if string(got.Page) != `{"theme":"light"}` {
		t.Errorf("page %s: the page's settings are replaced whole", got.Page)
	}
	if string(held) != `{"theme":"dark","termSize":14}` {
		t.Errorf("an earlier copy changed to %s", held)
	}
	for _, bad := range []string{`{"everyDays":0}`, `{"channel":"nightly"}`, `{"everyDays":"7"}`, ``} {
		if err := h.SetSettings([]byte(bad)); err == nil {
			t.Errorf("took %q", bad)
		}
	}
	if h.st.get().Settings.EveryDays != 7 {
		t.Error("a refused change was kept")
	}
}
