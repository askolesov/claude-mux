package backend

import (
	"runtime"
	"testing"
)

func TestClaudeInstaller(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the unix installer")
	}
	argv, line := claudeInstaller()
	if line != "curl -fsSL https://claude.ai/install.sh | bash" || len(argv) != 3 || argv[2] != line {
		t.Errorf("%q %q", argv, line)
	}
}
