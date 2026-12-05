package backend

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/askolesov/claude-mux/internal/sysproc"
)

// Claude is what the backend knows about the claude CLI in the environment.
type Claude struct {
	Path      string `json:"path"`      // "" when there is none
	Version   string `json:"version"`   // as `claude --version` prints it
	Installer string `json:"installer"` // the official install command InstallClaude runs here
}

// errNoClaude says a Claude tab can't start: claude isn't installed here.
var errNoClaude = errors.New("claude isn't installed in this environment")

// claudePlaces are where claude's official installer puts it, for when it
// isn't on the PATH: a non-interactive SSH command often runs without
// ~/.local/bin on its PATH.
func claudePlaces(home string) []string {
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	return []string{filepath.Join(home, ".local", "bin", "claude"+exe), filepath.Join(home, ".claude", "local", "claude"+exe)}
}

// findClaude looks for claude on the PATH, then where its installer puts it.
func findClaude() Claude {
	path, err := exec.LookPath("claude")
	if err != nil {
		home, _ := os.UserHomeDir()
		for _, p := range claudePlaces(home) {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				path = p
				break
			}
		}
	}
	_, installer := claudeInstaller()
	if path == "" {
		return Claude{Installer: installer}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, _ := sysproc.Hide(exec.CommandContext(ctx, path, "--version")).Output()
	return Claude{Path: path, Version: strings.TrimSpace(string(out)), Installer: installer}
}

// claudeInstaller is claude's official installer for this platform: the
// command to run and the line it runs, to show.
func claudeInstaller() (argv []string, line string) {
	if runtime.GOOS == "windows" {
		line = "irm https://claude.ai/install.ps1 | iex"
		return []string{"powershell", "-NoProfile", "-Command", line}, line
	}
	line = "curl -fsSL https://claude.ai/install.sh | bash"
	return []string{"bash", "-c", line}, line
}

// InstallClaude runs claude's official installer, passing its output to out
// as it comes. Then it looks for claude again and starts the tabs that
// couldn't start without it.
func (m *Manager) InstallClaude(ctx context.Context, out io.Writer) error {
	argv, _ := claudeInstaller()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := sysproc.Hide(exec.CommandContext(ctx, argv[0], argv[1:]...))
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	m.CheckClaude()
	return err
}

// CheckClaude looks for claude again, for one installed by hand, and starts
// the Claude tabs that couldn't start without it.
func (m *Manager) CheckClaude() Claude {
	c := findClaude()
	m.mu.Lock()
	m.claude = c
	m.mu.Unlock()
	if c.Path != "" {
		for _, s := range m.List() {
			if s.Kind == KindClaude && s.Status == StatusStopped {
				_ = m.Start(s.ID)
			}
		}
	}
	m.changes.Notify()
	return c
}

// Claude is what the backend last found of claude here.
func (m *Manager) Claude() Claude {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.claude
}
