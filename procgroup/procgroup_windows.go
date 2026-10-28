//go:build windows

// Package procgroup runs subprocesses in their own process group so a
// timeout/cancel can kill the whole tree, including backgrounded children.
package procgroup

import "os/exec"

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

func Interrupt(cmd *exec.Cmd) error { return Kill(cmd) }
