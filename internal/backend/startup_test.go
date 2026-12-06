package backend

import (
	"strings"
	"testing"
)

func TestStartupPrompt(t *testing.T) {
	on := StartupMessage{Enabled: true, Message: " you were restarted "}
	off := func(msg string) StartupMessage { return StartupMessage{Message: msg} }
	mine := func(msg string) StartupMessage { return StartupMessage{Enabled: true, Message: msg} }
	for _, c := range []struct {
		global, own StartupMessage
		want        string
	}{
		{StartupMessage{}, off("kept"), ""},
		{StartupMessage{}, mine(" mine "), "mine"},
		{on, off("kept"), "you were restarted"},
		{on, mine("restart the watcher"), "you were restarted\n\nrestart the watcher"},
		{off("off, kept"), mine("mine"), "mine"},
		{mine("  "), mine("mine"), "mine"},
	} {
		if got := startupPrompt(c.global, c.own); got != c.want {
			t.Errorf("global %+v, own %+v: got %q, want %q", c.global, c.own, got, c.want)
		}
	}
}

func TestStartupFlag(t *testing.T) {
	want := StartupMessage{Enabled: true, Message: "it's 'quoted' -- and $HOME"}
	got, err := ParseStartupFlag(want.Flag())
	if err != nil || got != want {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
}

func TestStartupMessageValidate(t *testing.T) {
	if err := (StartupMessage{Message: strings.Repeat("x", MaxStartupMessage)}).Validate(); err != nil {
		t.Error(err)
	}
	if err := (StartupMessage{Message: strings.Repeat("x", MaxStartupMessage+1)}).Validate(); err == nil {
		t.Error("took a message over the cap")
	}
	// Characters, as the page's maxlength counts them, not bytes.
	if err := (StartupMessage{Message: strings.Repeat("я", MaxStartupMessage)}).Validate(); err != nil {
		t.Errorf("a message of %d Cyrillic letters: %v", MaxStartupMessage, err)
	}
}
