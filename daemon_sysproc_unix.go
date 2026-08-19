//go:build !windows

package code

import "syscall"

// daemonSysProcAttr detaches the daemon into its own session so it survives
// the launching terminal.
func daemonSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
