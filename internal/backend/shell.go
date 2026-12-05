package backend

import (
	"os"
	"os/exec"
	"runtime"
)

// shellOverride, when set, is the shell terminal tabs run, for tests.
var shellOverride string

// shellCommand is what a terminal tab runs: the user's login shell
// (PowerShell on Windows), or command, from Tab settings' Shell, run by it.
func shellCommand(command string) (path string, args []string) {
	switch {
	case shellOverride != "":
		path = shellOverride
	case runtime.GOOS == "windows":
		path, args = "powershell", []string{"-NoLogo"}
		if p, err := exec.LookPath("pwsh"); err == nil {
			path = p
		}
	default:
		path, args = "/bin/sh", []string{"-l"}
		if sh := os.Getenv("SHELL"); sh != "" {
			path = sh
		}
	}
	if command == "" {
		return path, args
	}
	if runtime.GOOS == "windows" {
		return path, append(args, "-Command", command)
	}
	return path, append(args, "-c", command)
}
