package gitrepo

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/owngit"
)

// Root is the top folder of the working tree dir is in, as git names it, white space at the end of the name included, or "" when git finds none.
func Root(ctx context.Context, dir string) string {
	out, err := Output(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	return filepath.Clean(strings.TrimSuffix(out, "\n"))
}

// Output runs git in dir, with the options owngit.ReadArgs gives git that only reads, and returns what it prints.
func Output(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, owngit.Path(), owngit.ReadArgs(args...)...)
	cmd.Dir = dir
	cmd.Env = env.Child()
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}
