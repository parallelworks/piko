package piko

import (
	"bytes"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// openedPath is f's path as the filesystem spells it. macOS opens a file by another case or Unicode spelling of its
// name, and by a firmlink such as /System/Volumes/Data/Users, none of which resolving symbolic links corrects.
func openedPath(f *os.File, _ string) (string, error) {
	buf := make([]byte, unix.PathMax)
	// Neither x/sys nor the standard library wraps fcntl with a pointer argument.
	_, _, errno := syscall.Syscall(unix.SYS_FCNTL, f.Fd(), unix.F_GETPATH, uintptr(unsafe.Pointer(&buf[0]))) //nolint:staticcheck // see above
	if errno != 0 {
		return "", errno
	}
	name, _, _ := bytes.Cut(buf, []byte{0})
	return string(name), nil
}
