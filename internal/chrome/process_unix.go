//go:build !windows

package chrome

import (
	"errors"
	"syscall"
)

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	// EPERM is another user's process, which is alive.
	return err == nil || errors.Is(err, syscall.EPERM)
}
