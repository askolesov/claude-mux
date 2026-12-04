package backend

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// The plugin, named mux (names starting with "claude-" are Anthropic's):
// every Claude tab starts with --plugin-dir at it,
// which loads it for that session only, so nothing is installed in
// ~/.claude. It holds one skill, which teaches claude the tab commands
// (tabcmd.go); a skill loads only when it is relevant, so it costs a
// session next to nothing. A claude typed in a terminal tab gets the path
// as CLAUDE_MUX_PLUGIN, for `claude --plugin-dir "$CLAUDE_MUX_PLUGIN"`.

const tabsSkill = `---
name: tabs
description: Use when the user asks to open, close, rename or list tabs in claude-mux (the window this session runs in), to start another Claude, terminal or browser tab, to run something in a new terminal tab, to open a page in a browser tab, or to send a prompt to another tab and read what it printed. Only tabs of this environment.
---

# claude-mux tabs

This session runs in a claude-mux tab. ` + "`" + `"$CLAUDE_MUX_BIN" tab …` + "`" + ` manages the tabs of
this environment (this machine, or the SSH host or container this tab runs
in). Run it with the Bash tool, quoting the variable.

` + "```" + `
%USAGE%` + "```" + `

- ` + "`" + `tab list` + "`" + ` first, to see the tree and the ids; ` + "`" + `*` + "`" + ` is this tab.
- A new tab goes next to this one, in its group, unless --group or --top
  says otherwise; a terminal or Claude tab starts in this session's
  directory unless --cwd says otherwise.
- To give another Claude tab work: ` + "`" + `tab send TAB "the prompt"` + "`" + `, then
  ` + "`" + `tab screen TAB` + "`" + ` (or its status in ` + "`" + `tab list` + "`" + `: working, ready, needs-you)
  to follow it. Don't busy-wait: check again after a while.
- Close a tab only when the user asked for it, or it is one you opened for
  a finished job; never close this tab (self) unless asked.
`

// writePlugin writes the plugin under stateDir and returns its folder, or
// "" if it couldn't be written.
func writePlugin(stateDir string) string {
	dir := filepath.Join(stateDir, "plugin")
	manifest, _ := json.MarshalIndent(map[string]any{ // strings only: can't fail
		"name":        "mux",
		"version":     "1.0.0",
		"description": "claude-mux, the window this session runs in: its tabs, from inside one.",
	}, "", "  ")
	files := map[string][]byte{
		filepath.Join(dir, ".claude-plugin", "plugin.json"): manifest,
		filepath.Join(dir, "skills", "tabs", "SKILL.md"):    []byte(strings.Replace(tabsSkill, "%USAGE%", tabUsage, 1)),
	}
	for path, data := range files {
		if os.MkdirAll(filepath.Dir(path), 0o700) != nil || os.WriteFile(path, data, 0o600) != nil {
			return ""
		}
	}
	return dir
}
