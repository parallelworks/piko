package code

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/parallelworks/core/cmd/cli/internal/owngit"
	"github.com/parallelworks/core/internal/paths"
)

// sessionWorktree is a worktree pw code made: dir is the checkout root, workspace the session's directory inside it,
// parent the topmost folder made to hold it and branch the branch made for it, if any.
type sessionWorktree struct {
	source    string
	dir       string
	workspace string
	parent    string
	branch    string
}

func sessionWorktreesDir() (string, error) {
	return paths.StatePath("code-worktrees")
}

// addSessionWorktree checks out the commit worktree.baseRef names, detached, in a new worktree under the state dir. It
// is the user's to keep once a session runs in it.
func addSessionWorktree(ctx context.Context, workspace string) (sessionWorktree, error) {
	root := gitRoot(ctx, workspace)
	if root == "" {
		return sessionWorktree{}, fmt.Errorf("not a git repository: %s", workspace)
	}
	base, err := worktreeBase(ctx, workspace, LoadSettings(workspace).WorktreeBaseRef(), true)
	if err != nil {
		return sessionWorktree{}, err
	}
	worktrees, err := sessionWorktreesDir()
	if err != nil {
		return sessionWorktree{}, err
	}
	if err := paths.EnsureDir(worktrees); err != nil {
		return sessionWorktree{}, err
	}
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return sessionWorktree{}, err
	}
	// Mkdir, not MkdirAll: an existing parent holds another session's
	// worktree, which the cleanup below would delete with this one.
	parent := filepath.Join(worktrees, hex.EncodeToString(suffix))
	if err := os.Mkdir(parent, 0o700); err != nil {
		return sessionWorktree{}, err
	}
	dir := filepath.Join(parent, filepath.Base(root))
	if err := gitAddWorktree(ctx, workspace, dir, "", base); err != nil {
		_ = os.RemoveAll(parent)
		return sessionWorktree{}, err
	}
	wt := sessionWorktree{source: workspace, dir: dir, parent: parent}
	if err := ctx.Err(); err != nil {
		wt.remove(ctx)
		return sessionWorktree{}, err
	}
	wt.workspace = worktreeChildDir(ctx, workspace, dir)
	return wt, nil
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

// remove deletes a worktree no session ever ran in, such as one whose
// session was refused; the zero value removes nothing.
func (w sessionWorktree) remove(ctx context.Context) {
	_ = w.removeChecked(ctx)
}

// removeChecked deletes the worktree, the branch made for it and the empty
// folders that held it, reporting what git refused.
func (w sessionWorktree) removeChecked(ctx context.Context) error {
	if w.dir == "" {
		return nil
	}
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
	for d := filepath.Dir(dir); underRoot(d, top) && d != filepath.Dir(d); d = filepath.Dir(d) {
		if os.Remove(d) != nil {
			return
		}
	}
}
