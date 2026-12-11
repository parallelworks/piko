//go:build !windows

package code

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/loginpath"
	"github.com/parallelworks/core/internal/env"
	"github.com/parallelworks/core/internal/logger"
)

// daemonSysProcAttr detaches the daemon into its own session so it survives
// the launching terminal.
func daemonSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// daemonEnv adds the login shell's PATH entries, which a daemon `pw piko attach` starts over SSH lacks.
func daemonEnv(ctx context.Context) []string {
	environ := os.Environ()
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	login, err := loginpath.Read(readCtx)
	if err != nil {
		logger.Ctx(ctx).Debug().Err(err).Msg("Could not read login shell PATH")
		return environ
	}
	current := filepath.SplitList(env.Path())
	missing := loginpath.NewEntries(current, login)
	if len(missing) == 0 {
		return environ
	}
	path := strings.Join(append(current, missing...), string(os.PathListSeparator))
	return mergeEnv(environ, func(name string) bool { return name == "PATH" }, map[string]string{"PATH": path})
}
