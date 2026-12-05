package backend

import (
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/askolesov/claude-mux/internal/fsutil"
)

// The plugin, named mux (names starting with "claude-" are Anthropic's):
// every Claude tab starts with --plugin-dir at it,
// which loads it for that session only, so nothing is installed in
// ~/.claude. It holds one skill, which teaches claude the tab commands
// (tabcmd.go); a skill loads only when it is relevant, so it costs a
// session next to nothing. A claude typed in a terminal tab gets the path
// as CLAUDE_MUX_PLUGIN, for `claude --plugin-dir "$CLAUDE_MUX_PLUGIN"`.

// tabsSkill is the skill's SKILL.md, with tabUsage in place of %USAGE%.
//
//go:embed tabs_skill.md
var tabsSkill string

// skillText is the skill as written: the template with the usage in it.
func skillText() string { return strings.Replace(tabsSkill, "%USAGE%", tabUsage, 1) }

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
		filepath.Join(dir, "skills", "tabs", "SKILL.md"):    []byte(skillText()),
	}
	for path, data := range files {
		if os.MkdirAll(filepath.Dir(path), 0o700) != nil || fsutil.WriteBytes(path, 0o600, data) != nil {
			return ""
		}
	}
	return dir
}
