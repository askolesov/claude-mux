package backend

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// claude typed into a terminal tab: the tab shows Claude's glyph and states
// for as long as it runs there. claude-mux didn't start that claude, so it
// gets what it can, best effort:
//
//   - The terminal's environment carries the tab's hook address
//     (CLAUDE_MUX_HOOK) and the hooks file (CLAUDE_MUX_HOOKS), and a shim
//     directory first on its PATH, whose `claude` runs the real one with
//     --settings <hooks file>. With hooks, states come as in a Claude tab.
//   - A login shell's profile may put other folders before the shim (macOS
//     path_helper, an rc file adding ~/.local/bin). For zsh, the default on
//     a Mac, the terminal starts with ZDOTDIR at claude-mux's own startup
//     files, which read the user's and then put the shim first again, the
//     way editors' shell integrations do. Other shells get the shim only.
//   - Without hooks the foreground process says it: a claude there makes
//     the tab Claude's, working while it prints and ready when it is quiet
//     (checkTerminals).

// shimClaude is the shim's `claude`: it takes its own folder off the PATH,
// so the real claude is found, and gives it the tab's hooks.
const shimClaude = `#!/bin/sh
# claude-mux: claude typed in a terminal tab gets the tab's hooks.
dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
PATH=$(printf '%s' "$PATH" | tr ':' '\n' | grep -vxF "$dir" | paste -sd: -)
export PATH
if [ -n "$CLAUDE_MUX_HOOKS" ] && [ -f "$CLAUDE_MUX_HOOKS" ]; then
	exec claude --settings "$CLAUDE_MUX_HOOKS" "$@"
fi
exec claude "$@"
`

// zshFiles are claude-mux's zsh startup files: each reads the user's own
// (from CLAUDE_MUX_ZDOTDIR, the ZDOTDIR the user had, or home), then the
// last one read puts the shim first on the PATH and gives zsh back its
// ZDOTDIR.
var zshFiles = map[string]string{
	".zshenv":   zshSource(".zshenv", false),
	".zprofile": zshSource(".zprofile", false),
	".zshrc":    zshSource(".zshrc", true),
	".zlogin":   zshSource(".zlogin", true),
}

func zshSource(name string, last bool) string {
	var b strings.Builder
	b.WriteString("# claude-mux: reads your " + name + ", then keeps claude-mux's claude shim first on the PATH.\n")
	b.WriteString(`_cmux_zd=$ZDOTDIR; ZDOTDIR=${CLAUDE_MUX_ZDOTDIR:-$HOME}` + "\n")
	b.WriteString(`[[ -r "$ZDOTDIR/` + name + `" ]] && source "$ZDOTDIR/` + name + `"` + "\n")
	// A user's file may move ZDOTDIR itself (~/.config/zsh): the next files are read from there.
	b.WriteString(`[[ $ZDOTDIR != ${CLAUDE_MUX_ZDOTDIR:-$HOME} ]] && export CLAUDE_MUX_ZDOTDIR=$ZDOTDIR` + "\n")
	b.WriteString(`ZDOTDIR=$_cmux_zd; unset _cmux_zd` + "\n")
	if last {
		// .zshrc is the last file of an interactive shell that isn't a login
		// one, .zlogin of a login one.
		cond := `[[ ! -o login ]]`
		if name == ".zlogin" {
			cond = `true`
		}
		b.WriteString(`if ` + cond + `; then` + "\n")
		b.WriteString(`  [[ -n "$CLAUDE_MUX_SHIM" ]] && path=("$CLAUDE_MUX_SHIM" ${path:#$CLAUDE_MUX_SHIM})` + "\n")
		b.WriteString(`  ZDOTDIR=${CLAUDE_MUX_ZDOTDIR:-$HOME}; [[ $ZDOTDIR == $HOME ]] && unset ZDOTDIR; unset CLAUDE_MUX_ZDOTDIR` + "\n")
		b.WriteString("fi\n")
	}
	return b.String()
}

// writeShell writes the shim and the zsh files under stateDir; it reports
// the shim's folder and the zsh one, or "" for what it couldn't write (or
// what doesn't apply, on Windows).
func writeShell(stateDir string) (shim, zdot string) {
	if runtime.GOOS == "windows" {
		return "", ""
	}
	shim = filepath.Join(stateDir, "shim")
	if os.MkdirAll(shim, 0o700) != nil || os.WriteFile(filepath.Join(shim, "claude"), []byte(shimClaude), 0o700) != nil {
		shim = ""
	}
	zdot = filepath.Join(stateDir, "zsh")
	if os.MkdirAll(zdot, 0o700) != nil {
		return shim, ""
	}
	for name, text := range zshFiles {
		if os.WriteFile(filepath.Join(zdot, name), []byte(text), 0o600) != nil {
			return shim, ""
		}
	}
	return shim, zdot
}

// terminalEnv is what a terminal tab adds to its environment so that a
// claude typed there reaches the tab (see the top of this file).
func (m *Manager) terminalEnv(id, shell string) []string {
	env := []string{"CLAUDE_MUX_ID=" + id, "CLAUDE_MUX_HOOK=" + m.hookURL + "/" + id, "CLAUDE_MUX_HOOKS=" + m.hooksFile}
	if m.shim == "" {
		return env
	}
	env = append(env, "CLAUDE_MUX_SHIM="+m.shim, "PATH="+m.shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	if m.zdot != "" && filepath.Base(shell) == "zsh" {
		user := os.Getenv("ZDOTDIR")
		if user == "" {
			user, _ = os.UserHomeDir()
		}
		env = append(env, "CLAUDE_MUX_ZDOTDIR="+user, "ZDOTDIR="+m.zdot)
	}
	return env
}

// isClaude reports whether a command line runs claude: the native binary
// (or the shim), or a script of it run by an interpreter (sh shim/claude,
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
