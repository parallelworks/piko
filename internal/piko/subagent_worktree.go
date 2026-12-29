package piko

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/owngit"
)

// subagentWorktree is a temporary git worktree an isolated child runs in.
type subagentWorktree struct {
	// dir is the worktree checkout root (the git-managed directory removal keys
	// on). workspace is where the child actually runs — the same subpath within
	// the checkout that the parent's workspace holds within its repo, so a
	// session launched from a repo subdirectory keeps relative paths working.
	dir       string
	workspace string
	startHead string
	// hook marks one a WorktreeCreate hook made, which stays when the child finishes.
	hook bool
}

// subagentWorktreeTempPrefix names the MkdirTemp parent addSubagentWorktree
// creates. It is the only evidence that a directory is a throwaway worktree
// rather than a real checkout, so both removal and revival key on it.
const subagentWorktreeTempPrefix = "pw-subagent-"

// subagentWorktreesDir is the folder in pw's state holding them.
const subagentWorktreesDir = "code-subagents"

// isSubagentWorktreePath reports whether dir sits inside a throwaway worktree
// addSubagentWorktree produced: <state>/code-subagents/pw-subagent-*/wt (or a subpath of it,
// when the child runs in a repo subdirectory).
func isSubagentWorktreePath(dir string) bool {
	return subagentWorktreeRoot(dir) != ""
}

// subagentWorktreeRoot returns the worktree checkout root (<state>/code-subagents/pw-subagent-*/wt)
// containing dir, or "" when dir is not inside one of our temp worktrees. It
// walks up so a child workspace nested below the checkout root still resolves,
// and requires the exact <pw-subagent-*>/wt layout addSubagentWorktree produces
// so a real checkout that merely sits under a pw-subagent-named directory is not
// mistaken for a throwaway worktree.
func subagentWorktreeRoot(dir string) string {
	for d := filepath.Clean(dir); ; {
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		if filepath.Base(d) == "wt" && strings.HasPrefix(filepath.Base(parent), subagentWorktreeTempPrefix) {
			return d
		}
		d = parent
	}
}

// addIsolationWorktree makes the worktree an isolated subagent runs in: with the WorktreeCreate hooks when there are
// any, else a temporary one git makes at the commit worktree.baseRef names.
func (a *Agent) addIsolationWorktree(ctx context.Context, taskID string) (subagentWorktree, error) {
	if a.hooks.HasHooks(hooks.WorktreeCreate) {
		wt, err := a.hookWorktree(ctx, "agent-"+taskID)
		if err != nil {
			return subagentWorktree{}, err
		}
		return subagentWorktree{dir: wt.Root, workspace: wt.Dir, hook: true}, nil
	}
	// git worktree add runs the repository's hooks and the programs its config names.
	if reason := a.unacceptedRepositoryChange(a.cwd()); reason != "" {
		return subagentWorktree{}, fmt.Errorf("adding a worktree %s", reason)
	}
	return addSubagentWorktree(ctx, a.cwd(), config.Load(a.cwd()).WorktreeBaseRef())
}

// isolationStart is the commit a temporary worktree of dir's repository would start at now.
func isolationStart(ctx context.Context, dir string) string {
	base, err := worktreeBase(ctx, dir, config.Load(dir).WorktreeBaseRef(), false)
	if err != nil {
		return ""
	}
	commit, err := gitrepo.Output(ctx, dir, "rev-parse", "--verify", "--quiet", base+"^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(commit)
}

// addSubagentWorktree creates a detached temporary worktree of the workspace
// repo at the commit baseRef names, so an isolated child's edits cannot touch
// the shared tree.
func addSubagentWorktree(ctx context.Context, workspace, baseRef string) (subagentWorktree, error) {
	base, err := worktreeBase(ctx, workspace, baseRef, true)
	if err != nil {
		return subagentWorktree{}, fmt.Errorf("not a git repository (or no commits): %s", workspace)
	}
	// In pw's state, not the temp folder, where a sandboxed command could rewrite the worktree's .git to point git at hooks it wrote.
	parent, err := appdirs.MkdirStateTemp(subagentWorktreesDir, subagentWorktreeTempPrefix+"*")
	if err != nil {
		return subagentWorktree{}, err
	}
	// The worktree lives in a subpath of the MkdirTemp directory, which is
	// created 0700 and never deleted while in use — deleting it and letting
	// git re-create the path would let another local user plant it in between.
	dir := filepath.Join(parent, "wt")
	if out, err := exec.CommandContext(ctx, owngit.Path(), owngit.Args("-C", workspace, "worktree", "add", "--detach", dir, base)...).CombinedOutput(); err != nil {
		_ = os.RemoveAll(parent)
		return subagentWorktree{}, fmt.Errorf("git worktree add: %s", strings.TrimSpace(string(out)))
	}
	head := gitHead(ctx, dir)
	// git checks out the whole repository, so a session launched from a repo
	// subdirectory must run the child at the matching subpath — otherwise its
	// workspace silently widens to the repo root and every relative path the
	// delegator hands it resolves against the wrong directory.
	workspaceDir := worktreeChildDir(ctx, workspace, dir)
	// Gitignored files such as AGENTS.local.md exist only in the delegating checkout.
	source := gitrepo.Root(ctx, workspace)
	if root := subagentWorktreeRoot(source); root != "" {
		source = subagentWorktreeSource(root)
	}
	_ = os.Symlink(source, filepath.Join(parent, subagentSourceLink))
	return subagentWorktree{dir: dir, workspace: workspaceDir, startHead: head}, nil
}

const subagentSourceLink = "source"

// subagentWorktreeSource returns the checkout the worktree at root was delegated from, or "".
func subagentWorktreeSource(root string) string {
	source, _ := os.Readlink(filepath.Join(filepath.Dir(root), subagentSourceLink))
	return source
}

// worktreeChildDir maps the parent workspace's position within its repo onto the
// fresh worktree checkout. It uses git's own repo-relative prefix (which sidesteps
// symlinked temp roots like macOS /var → /private/var that defeat filepath.Rel),
// and falls back to the checkout root whenever the subpath can't be resolved or
// doesn't exist there, so isolation never points a child at a missing directory.
func worktreeChildDir(ctx context.Context, workspace, worktreeRoot string) string {
	prefix, err := exec.CommandContext(ctx, owngit.Path(), owngit.ReadArgs("-C", workspace, "rev-parse", "--show-prefix")...).Output()
	if err != nil {
		return worktreeRoot
	}
	rel := strings.TrimSpace(string(prefix))
	if rel == "" {
		return worktreeRoot
	}
	child := filepath.Join(worktreeRoot, filepath.FromSlash(rel))
	if st, err := os.Stat(child); err != nil || !st.IsDir() {
		return worktreeRoot
	}
	return child
}

// removeSubagentWorktreeIfClean removes the worktree when it has no uncommitted
// changes and no new commits; a dirty or advanced worktree is kept so its work
// survives for the user to inspect.
func removeSubagentWorktreeIfClean(ctx context.Context, workspace string, wt subagentWorktree, unaccepted func(dir string) string) bool {
	// `git worktree remove --force` deletes the directory it is pointed at, so
	// refuse anything that is not one of our temp worktrees: a caller holding a
	// stale or mis-derived path must never be able to delete a real checkout.
	if !isSubagentWorktreePath(wt.dir) {
		return false
	}
	// --untracked-files=normal so a user's status.showUntrackedFiles=no config
	// (inherited via the shared worktree gitconfig) can't hide a child's new,
	// uncommitted files and let --force delete them. Deliberately NOT --ignored:
	// a throwaway sandbox routinely fills gitignored caches (node_modules/,
	// __pycache__/, dist/) that a build leaves behind, and treating those as work
	// to keep would leave every such worktree unreapable — leaking the temp
	// checkout and its git-worktree registration in the user's repo forever.
	// Tracked edits and new commits are still preserved.
	// git status runs the repository's filters outside any sandbox, so a worktree whose repository names a program the session hasn't accepted is kept.
	if ownGitRefused(unaccepted, wt.dir) != "" {
		return false
	}
	status, err := exec.CommandContext(ctx, owngit.Path(), owngit.ReadArgs("-C", wt.dir, "status", "--porcelain", "--untracked-files=normal")...).Output()
	if err != nil || len(bytes.TrimSpace(status)) > 0 {
		return false
	}
	head, err := exec.CommandContext(ctx, owngit.Path(), owngit.ReadArgs("-C", wt.dir, "rev-parse", "HEAD")...).Output()
	if err != nil || strings.TrimSpace(string(head)) != wt.startHead {
		return false
	}
	return forceRemoveSubagentWorktree(ctx, workspace, wt.dir) == nil
}

// forceRemoveSubagentWorktree deletes the worktree checkout at dir, work and all, with its temp parent.
func forceRemoveSubagentWorktree(ctx context.Context, workspace, dir string) error {
	if out, err := exec.CommandContext(ctx, owngit.Path(), owngit.Args("-C", workspace, "worktree", "remove", "--force", dir)...).CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree remove: %w: %s", err, bytes.TrimSpace(out))
	}
	_ = os.Remove(filepath.Join(filepath.Dir(dir), subagentSourceLink))
	_ = os.Remove(filepath.Dir(dir))
	return nil
}

// trackSubagentWorktree records an isolated child's worktree on the session
// root so /clear can reap the clean ones.
func (a *Agent) trackSubagentWorktree(id string, wt subagentWorktree) {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	if a.subagentWorktrees == nil {
		a.subagentWorktrees = map[string]subagentWorktree{}
	}
	a.subagentWorktrees[id] = wt
}

// untrackSubagentWorktree forgets a worktree already removed on a failed spawn
// path, so a later reap doesn't run git against a deleted directory.
func (a *Agent) untrackSubagentWorktree(id string) {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	delete(a.subagentWorktrees, id)
}

// gitHead returns the repository HEAD for dir, or "" outside a repo.
func gitHead(ctx context.Context, dir string) string {
	out, err := exec.CommandContext(ctx, owngit.Path(), owngit.ReadArgs("-C", dir, "rev-parse", "HEAD")...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
