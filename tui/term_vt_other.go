//go:build !windows

package tui

import "os"

func withVT(_ *os.File, fn func()) bool {
	fn()
	return true
}
