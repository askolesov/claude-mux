package backend

import (
	"context"
	"time"
)

// defaultCwdEvery is how often a terminal's folder is read at most.
const defaultCwdEvery = 5 * time.Second

var cwdEvery = defaultCwdEvery

// WatchTerminals follows, every second, what the terminal tabs run. The
// shell itself needs no help: whatever is in the terminal's foreground is
// running, so a tab whose foreground isn't its shell is working, and turns
// ready when the shell is back. Where that can't be read (Windows), a
// terminal stays idle.
func (m *Manager) WatchTerminals(ctx context.Context) {
	every(ctx, time.Second, m.checkTerminals)
}

func (m *Manager) checkTerminals() {
	for _, s := range m.all() {
		if s.Kind != KindTerminal {
			continue
		}
		s.mu.Lock()
		proc := s.proc
		s.mu.Unlock()
		if proc == nil {
			continue
		}
		pgid, ok := proc.Foreground()
		fg := foregroundState(pgid, proc.Pid())
		if !ok || fg == fgUnknown {
			continue
		}
		changed := m.followForeground(s, fg, pgid)
		if fg == fgPrompt && m.followCwd(s, proc.Pid()) {
			changed = true
		}
		if changed {
			m.changes.Notify()
		}
	}
}

// quietAfter is how long a claude in a terminal, without hooks, prints
// nothing before it counts as ready.
const quietAfter = 2 * time.Second

// followForeground moves a terminal's status for what its foreground runs:
// a command is working; the shell back at its prompt is idle; a claude
// there makes the tab Claude's (inshell.go): with its hooks they say its
// status, without them it is working while it prints and ready when quiet.
// It reports a change.
func (m *Manager) followForeground(s *Session, fg fgState, pgid int) bool {
	s.mu.Lock()
	if fg == fgRunning && pgid != s.fgPgid {
		s.fgPgid = pgid
		s.mu.Unlock()
		claude := isClaude(procArgs(pgid))
		s.mu.Lock()
		s.fgClaude = claude
	}
	if fg == fgPrompt {
		s.fgPgid, s.fgClaude = 0, false
	}
	was := s.runsClaude
	s.runsClaude = fg == fgRunning && (s.fgClaude || s.hooked)
	if !s.runsClaude {
		s.hooked, s.started, s.AgentSessionID = false, false, ""
	}
	hooked, quiet := s.hooked, time.Since(s.lastOutput) > quietAfter
	s.mu.Unlock()
	changed := was != s.View().RunsClaude
	switch {
	case fg == fgPrompt:
		changed = s.setStatus(StatusIdle) || changed
	case hooked:
		// its hooks say
	case s.View().RunsClaude && quiet:
		changed = s.setStatus(StatusReady) || changed
	default:
		changed = s.setStatus(StatusWorking) || changed
	}
	return changed
}

// fgState is what a terminal's foreground says.
type fgState int

const (
	fgUnknown fgState = iota // no foreground group: no session on the terminal
	fgPrompt                 // the shell itself
	fgRunning                // a command
)

// foregroundState reads a terminal's foreground group, pgid, against its
// shell's pid.
func foregroundState(pgid, shell int) fgState {
	switch {
	case pgid <= 0:
		return fgUnknown
	case pgid == shell:
		return fgPrompt
	default:
		return fgRunning
	}
}

// followCwd keeps the tab's folder where its shell is, at most every
// cwdEvery, so that a new shell starts there. It reports a change.
func (m *Manager) followCwd(s *Session, pid int) bool {
	s.mu.Lock()
	due := time.Since(s.cwdAt) >= cwdEvery
	if due {
		s.cwdAt = time.Now()
	}
	s.mu.Unlock()
	if !due {
		return false
	}
	cwd, err := procCwd(pid)
	if err != nil || cwd == "" {
		return false
	}
	s.mu.Lock()
	changed := cwd != s.Cwd
	s.Cwd = cwd
	s.mu.Unlock()
	if changed {
		m.save()
	}
	return changed
}
