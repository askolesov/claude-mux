package backend

import (
	"io"
	"os"
	"testing"
)

// A bare command name is found on PATH, not in the folder the tab starts in:
// stock Windows has powershell.exe there and no pwsh.
func TestStartPtyFindsABareNameOnPath(t *testing.T) {
	p, err := startPty("cmd", []string{"/c", "exit 0"}, os.Environ(), t.TempDir(), 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, p) }() // a console that isn't read can't close
	if err := p.Wait(); err != nil {
		t.Errorf("cmd exited: %v", err)
	}
}
