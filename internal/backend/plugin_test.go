package backend

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWritePlugin(t *testing.T) {
	dir := writePlugin(t.TempDir())
	if dir == "" {
		t.Fatal("no plugin")
	}
	skill := mustRead(t, filepath.Join(dir, "skills", "tabs", "SKILL.md"))
	if !strings.HasPrefix(skill, "---\nname: tabs\ndescription: Use when") || strings.Contains(skill, "%USAGE%") {
		t.Errorf("skill %q", skill)
	}
	// The usage sits whole in the skill's code block.
	if !strings.Contains(skill, "```\n"+tabUsage+"```\n") {
		t.Errorf("no usage block in %q", skill)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude-plugin", "plugin.json")); err != nil {
		t.Error(err)
	}
}
