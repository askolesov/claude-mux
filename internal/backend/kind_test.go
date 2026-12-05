package backend

import (
	"strings"
	"testing"
)

func TestNormalizeStartupMessage(t *testing.T) {
	dir := t.TempDir()
	o, err := Options{Cwd: dir, StartupMessage: StartupMessage{Enabled: true, Message: "  watch the build  "}}.normalize(KindClaude, dir)
	if err != nil || o.StartupMessage != (StartupMessage{Enabled: true, Message: "watch the build"}) {
		t.Errorf("%+v %v", o.StartupMessage, err)
	}
	// The cap is the global message's (StartupMessage.Validate).
	long := StartupMessage{Enabled: true, Message: strings.Repeat("x", MaxStartupMessage+1)}
	if _, err := (Options{Cwd: dir, StartupMessage: long}).normalize(KindClaude, dir); err == nil {
		t.Error("took a message over the cap")
	}
	// A terminal has none.
	o, err = Options{Cwd: dir, StartupMessage: long}.normalize(KindTerminal, dir)
	if err != nil || o.StartupMessage != (StartupMessage{}) {
		t.Errorf("a terminal: %+v %v", o.StartupMessage, err)
	}
}
