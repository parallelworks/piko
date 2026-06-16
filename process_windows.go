//go:build windows

package code

import "os/exec"

// setProcessGroup is a no-op on Windows, which has no POSIX process groups.
func setProcessGroup(_ *exec.Cmd) {}

// killProcessGroup kills the command's process (the best available on Windows
// without job objects).
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
