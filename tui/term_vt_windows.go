//go:build windows

package tui

import (
	"os"

	"golang.org/x/sys/windows"
)

// withVT runs fn with the console interpreting escape sequences, and skips it where the console
// can't, so a sequence never prints as text. Bubble Tea restores the console's own mode on exit.
func withVT(f *os.File, fn func()) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) != nil {
		fn() // not a console, such as a terminal emulator's pty
		return true
	}
	if mode&windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING == 0 {
		if windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) != nil {
			return false
		}
		defer windows.SetConsoleMode(h, mode) //nolint:errcheck
	}
	fn()
	return true
}
