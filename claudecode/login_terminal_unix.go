//go:build !windows

package claudecode

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func LoginTerminalSupported() bool { return true }

func prepareLoginTerminal(terminal *os.File) (*os.File, error) {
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

func resizeLoginTerminal(terminal *os.File, columns, rows uint16) error {
	connection, err := terminal.SyscallConn()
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
