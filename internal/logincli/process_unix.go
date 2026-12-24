//go:build !windows

package logincli

import (
	"context"
	"os"
	"os/exec"
	"time"

	"github.com/creack/pty"
	"github.com/parallelworks/piko/procgroup"
	"golang.org/x/sys/unix"
)

// Supported reports whether this computer can open a sign-in terminal.
func Supported() bool { return true }

type ptyLogin struct {
	cmd      *exec.Cmd
	terminal *os.File
}

func startProcess(_ context.Context, cmd *exec.Cmd, columns, rows uint16) (process, error) {
	// The PTY creates the process group; another Setpgid request would conflict with Setsid.
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 2 * time.Second
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: columns, Rows: rows})
	if err != nil {
		return nil, err
	}
	pollable, err := pollableTerminal(terminal)
	if err != nil {
		_ = procgroup.Kill(cmd)
		_ = terminal.Close()
		_ = cmd.Wait()
		return nil, err
	}
	return &ptyLogin{cmd: cmd, terminal: pollable}, nil
}

func pollableTerminal(terminal *os.File) (*os.File, error) {
	fd, err := unix.FcntlInt(terminal.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	// NewFile registers an already nonblocking descriptor with Go's poller, including on macOS.
	pollable := os.NewFile(uintptr(fd), terminal.Name())
	if err := pollable.SetWriteDeadline(time.Time{}); err != nil {
		_ = pollable.Close()
		return nil, err
	}
	_ = terminal.Close()
	return pollable, nil
}

func (p *ptyLogin) Read(data []byte) (int, error) { return p.terminal.Read(data) }

func (p *ptyLogin) Write(data []byte) (int, error) {
	if err := p.terminal.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return 0, err
	}
	return p.terminal.Write(data)
}

func (p *ptyLogin) Resize(columns, rows uint16) error {
	connection, err := p.terminal.SyscallConn()
	if err != nil {
		return err
	}
	var resizeErr error
	err = connection.Control(func(fd uintptr) {
		resizeErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Col: columns, Row: rows})
	})
	if err != nil {
		return err
	}
	return resizeErr
}

func (p *ptyLogin) Close() error { return p.terminal.Close() }

func (p *ptyLogin) Wait() (int, error) {
	err := p.cmd.Wait()
	return p.cmd.ProcessState.ExitCode(), err
}
