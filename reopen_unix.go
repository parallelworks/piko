//go:build !windows

package code

import (
	"context"
	"os"
	"syscall"
)

// reopenProcess replaces this process with exe, so the reopened window keeps the terminal and process id.
func reopenProcess(_ context.Context, exe string, argv []string) error {
	return syscall.Exec(exe, argv, os.Environ())
}
