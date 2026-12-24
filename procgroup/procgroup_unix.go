//go:build !windows

// Package procgroup runs subprocesses in their own process group so a
// timeout/cancel can kill the whole tree, including backgrounded children.
package procgroup

import (
	"os/exec"
	"syscall"
)

// Set puts the command in its own process group so the shell and all children (including backgrounded) can be killed together.
func Set(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// Kill SIGKILLs the command's entire process group. A negative pid
// targets the group, so a backgrounded child can't outlive a timeout/cancel.
func Kill(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// KillPID is Kill for a command another process started with Set, whose pid the caller knows is still that command's.
func KillPID(pid int) error {
	if pid <= 1 {
		return syscall.EINVAL
	}
	return syscall.Kill(-pid, syscall.SIGKILL)
}

func Interrupt(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
}
