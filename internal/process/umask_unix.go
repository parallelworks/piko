//go:build !windows

package process

import "syscall"

// RestrictiveUmask sets a 0177 umask so a socket is born 0600, closing the
// race window between Listen and a later Chmod; the caller restores it. The
// umask is process-global, so any file another goroutine creates inside the
// window is masked too: callers must not run this alongside concurrent work.
func RestrictiveUmask() (restore func()) {
	old := syscall.Umask(0o177)
	return func() { syscall.Umask(old) }
}
