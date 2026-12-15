//go:build !windows

package process

import (
	"context"
	"syscall"
)

// Reopen replaces this process with exe, so the reopened window keeps the terminal and process id.
func Reopen(_ context.Context, exe string, argv, env []string) error {
	return syscall.Exec(exe, argv, env)
}
