//go:build !windows

package backend

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// ptyProc is a process in a pseudo-terminal of its own.
type ptyProc struct {
	cmd *exec.Cmd
	f   *os.File
}

func startPty(name string, args, env []string, dir string, cols, rows uint16) (*ptyProc, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, env
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		return nil, err
	}
	nf, err := pollable(f)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	return &ptyProc{cmd: cmd, f: nf}, nil
}

// pollable swaps the terminal pty left blocking (its ioctls go through Fd)
// for a non-blocking copy, whose Close ends a Read that waits on it: on Linux
// a read waits for as long as anything holds the terminal, which may be
// long after the tab's process exited (Close). Nothing may call Fd on it,
// which makes it blocking again: ioctls go through SyscallConn.
func pollable(f *os.File) (*os.File, error) {
	defer func() { _ = f.Close() }()
	fd, err := unix.Dup(int(f.Fd()))
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(fd)
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}

func (p *ptyProc) Read(b []byte) (int, error)  { return p.f.Read(b) }
func (p *ptyProc) Write(b []byte) (int, error) { return p.f.Write(b) }
func (p *ptyProc) Pid() int                    { return p.cmd.Process.Pid }

// Foreground is the process group in the terminal's foreground: the
// shell's own while it waits at its prompt.
// It goes through Control, which holds the descriptor against a close
// meanwhile, and doesn't make it blocking as Fd does.
func (p *ptyProc) Foreground() (int, bool) {
	conn, err := p.f.SyscallConn()
	if err != nil {
		return 0, false
	}
	pgid, ioErr := 0, error(nil)
	if err := conn.Control(func(fd uintptr) { pgid, ioErr = unix.IoctlGetInt(int(fd), unix.TIOCGPGRP) }); err != nil {
		return 0, false
	}
	return pgid, ioErr == nil
}

// Resize goes through Control rather than pty.Setsize, which would make the
// terminal blocking (pollable).
func (p *ptyProc) Resize(cols, rows uint16) error {
	conn, err := p.f.SyscallConn()
	if err != nil {
		return err
	}
	var ioErr error
	if err := conn.Control(func(fd uintptr) {
		ioErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Col: cols, Row: rows})
	}); err != nil {
		return err
	}
	return ioErr
}

// Wait waits for the process to exit. The terminal stays open: the
// process's last output may still be in it, and others may hold it (Close).
func (p *ptyProc) Wait() error { return p.cmd.Wait() }

// Close closes the terminal, which ends a Read.
func (p *ptyProc) Close() { _ = p.f.Close() }

// Hangup does what closing a terminal window does: SIGHUP.
func (p *ptyProc) Hangup() { _ = p.cmd.Process.Signal(syscall.SIGHUP) }
func (p *ptyProc) Kill()   { _ = p.cmd.Process.Kill() }
