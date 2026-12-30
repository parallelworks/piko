package logincli

import (
	"os"
	"strconv"
)

// openPath is what this process has open as fd, "" when that has no path.
func openPath(fd int) string {
	path, _ := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
	return path
}
