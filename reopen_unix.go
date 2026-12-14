//go:build !windows

package piko

import (
	"context"
	"syscall"
)

// reopenProcess replaces this process with exe, so the reopened window keeps the terminal and process id.
func reopenProcess(_ context.Context, exe string, argv, env []string) error {
	return syscall.Exec(exe, argv, env)
}
