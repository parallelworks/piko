//go:build !windows

// Package loginpath reads the PATH a login shell sets up, which processes
// started over non-interactive SSH sessions lack.
package loginpath

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// The markers isolate the value from banners login profiles print to stdout.
const (
	begin = "__PW_PATH_BEGIN__"
	end   = "__PW_PATH_END__"
)

// Read returns the entries of bash's login PATH; site profiles can hang, so callers bound ctx.
func Read(ctx context.Context) ([]string, error) {
	cmd := exec.CommandContext(ctx, "bash", "-lc", `printf '`+begin+`%s`+end+`' "$PATH"`)
	// A hung profile command (e.g. module init waiting on a license server)
	// survives a kill of bash alone and keeps stdout open past the deadline.
	// Its own session also keeps profiles off the launching terminal.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// A process the profile backgrounds inherits stdout and would otherwise
	// block Output until it exits.
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	// Both markers mean the PATH printed in full, even when the wait ended on
	// WaitDelay or the profile left a failing exit status.
	_, tail, began := strings.Cut(string(out), begin)
	path, _, ended := strings.Cut(tail, end)
	if began && ended {
		return filepath.SplitList(path), nil
	}
	if err != nil {
		return nil, err
	}
	return nil, errors.New("login shell did not print its PATH")
}

// NewEntries returns the absolute entries of candidates that are not
// already in current, deduplicated and in order.
func NewEntries(current, candidates []string) []string {
	have := make(map[string]bool, len(current))
	for _, dir := range current {
		have[dir] = true
	}
	var missing []string
	for _, dir := range candidates {
		if dir == "" || !filepath.IsAbs(dir) || have[dir] {
			continue
		}
		have[dir] = true
		missing = append(missing, dir)
	}
	return missing
}
