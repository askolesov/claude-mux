package backend

import (
	"runtime"
	"slices"
	"testing"
)

// A terminal runs $SHELL as a login shell, which reads the user's profile,
// and its own command in one too.
func TestShellCommandIsALoginShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PowerShell")
	}
	t.Setenv("SHELL", "/bin/zsh")
	if path, args := shellCommand(""); path != "/bin/zsh" || !slices.Equal(args, []string{"-l"}) {
		t.Errorf("the shell: %s %q", path, args)
	}
	if path, args := shellCommand("make watch"); path != "/bin/zsh" || !slices.Equal(args, []string{"-l", "-c", "make watch"}) {
		t.Errorf("a command: %s %q", path, args)
	}
	t.Setenv("SHELL", "")
	if path, args := shellCommand(""); path != "/bin/sh" || !slices.Equal(args, []string{"-l"}) {
		t.Errorf("no $SHELL: %s %q", path, args)
	}
}
