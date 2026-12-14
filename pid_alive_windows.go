//go:build windows

package piko

// pidAlive errs on the side of "alive" on Windows, where signal 0 probing is
// unavailable; takeover then relies on heartbeat expiry alone.
func pidAlive(pid int) bool {
	return pid > 0
}
