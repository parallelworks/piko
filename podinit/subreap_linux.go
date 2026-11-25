package podinit

import (
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// subreap makes this process the one its descendants are orphaned to when it isn't the container's first process,
// as when the pod shares its process namespace.
func subreap(stderr io.Writer) {
	if os.Getpid() == 1 {
		return
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		fmt.Fprintf(stderr, "pw code pod run: processes orphaned in the container won't be reaped here: %v\n", err)
	}
}
