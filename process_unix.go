//go:build !windows

package code

import (
	"os/exec"
	"syscall"
)

// setProcessGroup starts the command in its own process group so the whole group
// (the shell plus any children it spawns, including backgrounded ones) can be
// killed together.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessGroup SIGKILLs the command's entire process group. A negative pid
// targets the group, so a backgrounded child can't outlive a timeout/cancel.
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
