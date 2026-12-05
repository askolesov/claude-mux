package main

import (
	"os"
	"os/exec"
	"runtime"

	"github.com/askolesov/claude-mux/internal/sysproc"
)

// alert shows why the hub stopped in a dialog, and waits until it is
// closed: a hub started from Finder, Explorer or a desktop launcher has no
// terminal to say it in, and nobody reads its log.
func alert(msg string) {
	if cmd := alertCommand(msg); cmd != nil {
		_ = cmd.Run()
	}
}

// alertCommand is the command that shows msg in a dialog: AppleScript's
// alert on a Mac, a message box on Windows, zenity's or kdialog's elsewhere;
// nil where there is none. The message goes in as an argument or in the
// environment, never inside a script, so nothing in it is read as code.
func alertCommand(msg string) *exec.Cmd {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("osascript", "-e", "on run argv",
			"-e", `display alert "claude-mux stopped" message (item 1 of argv) as critical`, "-e", "end run", msg)
	case "windows":
		cmd := sysproc.Hide(exec.Command("powershell", "-NoProfile", "-Command",
			`Add-Type -AssemblyName System.Windows.Forms; [void][System.Windows.Forms.MessageBox]::Show($env:CMUX_MESSAGE, 'claude-mux stopped', 'OK', 'Error')`))
		cmd.Env = append(os.Environ(), "CMUX_MESSAGE="+msg)
		return cmd
	}
	if zenity, err := exec.LookPath("zenity"); err == nil {
		return exec.Command(zenity, "--error", "--no-markup", "--title=claude-mux stopped", "--text="+msg)
	}
	if kdialog, err := exec.LookPath("kdialog"); err == nil {
		return exec.Command(kdialog, "--title", "claude-mux stopped", "--error", msg)
	}
	return nil
}
