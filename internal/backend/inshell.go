package backend

import (
	"path/filepath"
	"strings"
)

// claude typed into a terminal tab: the tab shows Claude's glyph and states
// for as long as it runs there. claude-mux didn't start that claude and
// changes nothing about how it starts: the terminal runs $SHELL as it is,
// with no shim and no startup files of ours. Best effort:
//
//   - The terminal's environment carries the tab's hook address
//     (CLAUDE_MUX_HOOK) and the hooks file (CLAUDE_MUX_HOOKS). A claude
//     started with `--settings "$CLAUDE_MUX_HOOKS"` (by hand, or an alias
//     of the user's own) sends the tab its hooks, and gets Claude's states,
//     its session id, /rename and its name, as in a Claude tab.
//   - Without hooks the foreground process says it: a claude there makes
//     the tab Claude's, working while it prints and ready when it is quiet
//     (checkTerminals).

// terminalEnv is what a terminal tab adds to its environment so that a
// claude typed there can reach the tab.
func (m *Manager) terminalEnv(id string) []string {
	return []string{"CLAUDE_MUX_ID=" + id, "CLAUDE_MUX_HOOK=" + m.hookURL + "/" + id, "CLAUDE_MUX_HOOKS=" + m.hooksFile}
}

// isClaude reports whether a command line runs claude: the native binary
// or a script of it run by an interpreter (sh ~/bin/claude,
// node …/@anthropic-ai/claude-code/cli.js).
func isClaude(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if base := filepath.Base(args[0]); base == "claude" || base == "claude.exe" {
		return true
	}
	if len(args) < 2 {
		return false
	}
	script := args[1]
	return strings.Contains(script, "@anthropic-ai/claude-code") || strings.ContainsAny(script, `/\`) && filepath.Base(script) == "claude"
}
