//go:build windows

// Package procgroup runs subprocesses in their own process group so a
// timeout/cancel can kill the whole tree, including backgrounded children.
package procgroup

import (
	"os"
	"os/exec"
)

// Set is a no-op on Windows, which has no POSIX process groups.
func Set(_ *exec.Cmd) {}

// Kill kills the command's process (the best available on Windows
// without job objects).
func Kill(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

// KillPID is Kill for a command another process started, whose pid the caller knows is still that command's.
func KillPID(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer func() { _ = p.Release() }()
	return p.Kill()
}

func Interrupt(cmd *exec.Cmd) error { return Kill(cmd) }
