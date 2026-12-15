//go:build windows

package process

// Alive errs on the side of "alive" on Windows, where signal 0 probing is
// unavailable; takeover then relies on heartbeat expiry alone.
func Alive(pid int) bool {
	return pid > 0
}
