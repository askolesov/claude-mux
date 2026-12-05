package main

import (
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The message reaches the dialog as it is, outside the script: quotes in it
// end nothing.
func TestAlertCommand(t *testing.T) {
	msg := `/x/hub.json was written by a claude-mux older than v0.7.0; "quoted" end run' & do shell script "touch /tmp/no"`
	cmd := alertCommand(msg)
	if cmd == nil {
		t.Skip("no dialog program here")
	}
	for _, a := range cmd.Args[:len(cmd.Args)-1] {
		if strings.Contains(a, "touch /tmp/no") {
			t.Errorf("the message is inside the script: %q", a)
		}
	}
	switch runtime.GOOS {
	case "windows":
		if !slices.Contains(cmd.Env, "CMUX_MESSAGE="+msg) {
			t.Errorf("env %q", cmd.Env)
		}
	case "darwin":
		if cmd.Args[len(cmd.Args)-1] != msg {
			t.Errorf("args %q", cmd.Args)
		}
	default:
		if last := cmd.Args[len(cmd.Args)-1]; last != msg && last != "--text="+msg {
			t.Errorf("args %q", cmd.Args)
		}
	}
}
