//go:build windows

package process

// RestrictiveUmask is a no-op on Windows, which has no Unix file creation mask.
func RestrictiveUmask() (restore func()) {
	return func() {}
}
