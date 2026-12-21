package piko

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/owngit"
)

// sessionWorktree is a worktree piko made: dir is the checkout root, parent the topmost folder made to hold it and
// branch the branch made for it, if any.
type sessionWorktree struct {
	source string
	dir    string
	parent string
	branch string
}

// sessionWorktreesDir is where earlier releases' agents list w made worktrees; sessions made then still work there.
func sessionWorktreesDir() (string, error) {
	return appdirs.StatePath("code-worktrees")
}

// gitAddWorktree checks out base in a new worktree at dir: on a new branch without an upstream when branch is set,
// else detached.
func gitAddWorktree(ctx context.Context, source, dir, branch, base string) error {
	args := []string{"-C", source, "worktree", "add", "--detach", dir, base}
	if branch != "" {
		args = []string{"-C", source, "worktree", "add", "--no-track", "-b", branch, dir, base}
	}
	// Uncancelled: killed mid-checkout, git leaves a locked half-made worktree
	// that neither prune nor a plain remove clears.
	if out, err := exec.CommandContext(context.WithoutCancel(ctx), owngit.Path(), owngit.Args(args...)...).CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree add: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// removeChecked deletes the worktree, the branch made for it and the empty
// folders that held it, reporting what git refused.
func (w sessionWorktree) removeChecked(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	var errs []error
	if out, err := exec.CommandContext(ctx, owngit.Path(), owngit.Args("-C", w.source, "worktree", "remove", "--force", w.dir)...).CombinedOutput(); err != nil {
		errs = append(errs, fmt.Errorf("git worktree remove: %s", strings.TrimSpace(string(out))))
	}
	if w.branch != "" {
		if out, err := exec.CommandContext(ctx, owngit.Path(), owngit.Args("-C", w.source, "branch", "-D", w.branch)...).CombinedOutput(); err != nil {
			errs = append(errs, fmt.Errorf("git branch -D: %s", strings.TrimSpace(string(out))))
		}
	}
	removeEmptyFolders(w.dir, cmp.Or(w.parent, filepath.Dir(w.dir)))
	return errors.Join(errs...)
}

// removeEmptyFolders removes the empty folders holding dir, up to and including top.
func removeEmptyFolders(dir, top string) {
	for d := filepath.Dir(dir); fspath.UnderRoot(d, top) && d != filepath.Dir(d); d = filepath.Dir(d) {
		if os.Remove(d) != nil {
			return
		}
	}
}
