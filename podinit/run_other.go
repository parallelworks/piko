//go:build !unix

package podinit

import "fmt"

// Run is the container's init on Unix; nowhere else does pw code run in a container.
func Run(argv []string, opts Options) int {
	fmt.Fprintln(opts.stderr(), "pw code pod run only runs on Linux")
	return 1
}
