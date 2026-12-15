//go:build !windows

package process

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/loginpath"
	"github.com/rs/zerolog"
)

// DaemonSysProcAttr detaches the daemon into its own session so it survives
// the launching terminal.
func DaemonSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// DaemonEnv appends login PATH entries that may be missing when `pw piko attach` starts a daemon over SSH.
func DaemonEnv(ctx context.Context) []string {
	environ := os.Environ()
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	login, err := loginpath.Read(readCtx)
	if err != nil {
		zerolog.Ctx(ctx).Debug().Err(err).Msg("Could not read login shell PATH")
		return environ
	}
	current := filepath.SplitList(env.Path())
	missing := loginpath.NewEntries(current, login)
	if len(missing) == 0 {
		return environ
	}
	path := strings.Join(append(current, missing...), string(os.PathListSeparator))
	return env.Merge(environ, func(name string) bool { return name == "PATH" }, map[string]string{"PATH": path})
}
