// claude-mux-backend runs Claude Code sessions in the environment it runs in
// and serves them to the claude-mux hub over its stdin and stdout. The hub
// starts it; `claude-mux-backend hook` is the command claude's hooks run,
// and `claude-mux-backend tab` manages the tabs from inside one.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/askolesov/claude-mux/internal/backend"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "hook" {
		backend.Hook()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "tab" {
		os.Exit(backend.Tab(os.Args[2:], os.Stdout, os.Stderr))
	}
	home, _ := os.UserHomeDir()
	stateDir := flag.String("state", filepath.Join(home, ".claude-mux"), "where the tabs (backend.json) and the hooks file are kept; the conversations are claude's own")
	defaultCwd := flag.String("cwd", home, "default directory for new sessions")
	global := flag.String("global", "", "the startup message every tab gets before its own: base64url of {\"enabled\", \"message\"}")
	flag.Parse()

	var message backend.StartupMessage
	if *global != "" {
		m, err := backend.ParseStartupFlag(*global)
		if err != nil {
			fmt.Fprintln(os.Stderr, "claude-mux-backend: -global:", err)
			os.Exit(2)
		}
		message = m
	}

	if err := backend.Run(*stateDir, *defaultCwd, message); err != nil {
		fmt.Fprintln(os.Stderr, "claude-mux-backend:", err)
		os.Exit(1)
	}
}
