//go:build windows

package process

import (
	"context"
	"syscall"
)

// detachedProcess is DETACHED_PROCESS, which syscall does not export.
const detachedProcess = 0x00000008

// DaemonSysProcAttr detaches the daemon from the launching console, the Windows
// counterpart of Setsid: attached, it dies with the terminal that started it,
// which is the one thing `daemon start` exists to avoid.
func DaemonSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | detachedProcess}
}

// DaemonEnv inherits the environment: Windows has no login shell PATH to add.
func DaemonEnv(context.Context) []string { return nil }
