package logincli

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// openPath is what this process has open as fd, "" when that has no path.
func openPath(fd int) string {
	path := make([]byte, unix.PathMax)
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), unix.F_GETPATH, uintptr(unsafe.Pointer(&path[0]))); errno != 0 {
		return ""
	}
	return unix.ByteSliceToString(path)
}
