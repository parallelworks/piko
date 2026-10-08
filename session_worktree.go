package code

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/parallelworks/core/internal/paths"
)

// sessionWorktree is a worktree a new session was started in: dir is the
// checkout root, workspace the session's directory inside it.
type sessionWorktree struct {
	source    string
	dir       string
	workspace string
}

func sessionWorktreesDir() (string, error) {
	state, err := paths.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(state, "code-worktrees"), nil
}

// addSessionWorktree checks out the default branch of the workspace's
// repository, detached, in a new worktree under the state dir. It is the
// user's to keep once a session runs in it.
func addSessionWorktree(ctx context.Context, workspace string) (sessionWorktree, error) {
	root := gitRoot(ctx, workspace)
	if root == "" {
		return sessionWorktree{}, fmt.Errorf("not a git repository: %s", workspace)
	}
	base, ok := defaultBranchRef(ctx, workspace)
	if !ok {
		return sessionWorktree{}, fmt.Errorf("no default branch found in %s", root)
	}
	worktrees, err := sessionWorktreesDir()
	if err != nil {
		return sessionWorktree{}, err
	}
	if err := os.MkdirAll(worktrees, 0o700); err != nil {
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
	// Uncancelled: killed mid-checkout, git leaves a locked half-made worktree
	// that neither prune nor a plain remove clears.
	if out, err := exec.CommandContext(context.WithoutCancel(ctx), "git", "-C", workspace, "worktree", "add", "--detach", dir, base).CombinedOutput(); err != nil {
		_ = os.RemoveAll(parent)
		return sessionWorktree{}, fmt.Errorf("git worktree add: %s", strings.TrimSpace(string(out)))
	}
	wt := sessionWorktree{source: workspace, dir: dir}
	if err := ctx.Err(); err != nil {
		wt.remove(ctx)
		return sessionWorktree{}, err
	}
	wt.workspace = worktreeChildDir(ctx, workspace, dir)
	return wt, nil
}

// remove deletes a worktree no session ever ran in, such as one whose
// session was refused; the zero value removes nothing.
func (w sessionWorktree) remove(ctx context.Context) {
	if w.dir == "" {
		return
	}
	_ = exec.CommandContext(context.WithoutCancel(ctx), "git", "-C", w.source, "worktree", "remove", "--force", w.dir).Run()
	_ = os.Remove(filepath.Dir(w.dir))
}

// defaultBranchRef names the commit a new worktree starts from: a remote's
// HEAD, origin's first, else the first of origin/main, origin/master, main and
// master that exists.
func defaultBranchRef(ctx context.Context, workspace string) (string, bool) {
	remotes, _ := runGitCmd(ctx, workspace, "remote")
	names := strings.Fields(remotes)
	for i, name := range names {
		if name == "origin" {
			names[0], names[i] = names[i], names[0]
		}
	}
	for _, name := range names {
		if ref, err := runGitCmd(ctx, workspace, "symbolic-ref", "--quiet", "refs/remotes/"+name+"/HEAD"); err == nil {
			return strings.TrimSpace(ref), true
		}
	}
	for _, ref := range []string{"refs/remotes/origin/main", "refs/remotes/origin/master", "refs/heads/main", "refs/heads/master"} {
		if _, err := runGitCmd(ctx, workspace, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			return ref, true
		}
	}
	return "", false
}
