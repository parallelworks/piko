package piko

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/shellscan"
	"github.com/parallelworks/piko/owngit"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
)

// SessionWorktree is the worktree EnterWorktree moved a session or subagent into.
type SessionWorktree struct {
	// Root is the worktree's checkout root and Dir the directory in it the agent works in.
	Root string `json:"root"`
	Dir  string `json:"dir"`
	// Name is set for a worktree EnterWorktree created or reopened by name, which ExitWorktree may remove. Branch is the
	// branch git made for it; Hook marks one a WorktreeCreate hook made.
	Name   string `json:"name,omitempty"`
	Branch string `json:"branch,omitempty"`
	Hook   bool   `json:"hook,omitempty"`
}

func (w *SessionWorktree) root() string {
	if w == nil {
		return ""
	}
	return w.Root
}

// activeWorktree is the agent's worktree with the checkouts it must stay out of while it works there.
type activeWorktree struct {
	SessionWorktree
	mains    []string
	instance string
}

func (w *activeWorktree) isolation() *worktreeIsolation {
	return &worktreeIsolation{root: w.Root, mains: w.mains}
}

// worktreeIsolation keeps an agent that entered a worktree out of the checkouts it left.
type worktreeIsolation struct {
	root  string
	mains []string
}

func (iso *worktreeIsolation) blocks(path string) bool {
	if iso == nil || path == "" {
		return false
	}
	p := fspath.CanonicalizeAncestor(path)
	return fspath.UnderAnyRoot(p, iso.mains) && !fspath.UnderRoot(p, iso.root)
}

// refuseWrite is the file tools' refusal for a write into a checkout the session left.
func (iso *worktreeIsolation) refuseWrite(path string) string {
	if !iso.blocks(path) {
		return ""
	}
	return fmt.Sprintf("Error: %s is in the main checkout, and this session works in the worktree at %s. Edit the worktree's copy, or leave the worktree with ExitWorktree first.", path, iso.root)
}

// refuseShell says why a command can't run: it runs in, moves to or points git at a checkout the session left, or
// piko can't tell from its text where it moves or what it runs. Which files a command writes is left to the
// permission mode.
func (iso *worktreeIsolation) refuseShell(command string, overrides map[string]string, workdir string) string {
	if iso == nil {
		return ""
	}
	if iso.blocks(workdir) {
		return fmt.Sprintf("the command would run in the main checkout %s, and this session works in the worktree at %s. Run it in the worktree, or leave the worktree with ExitWorktree first.", workdir, iso.root)
	}
	read := shellscan.Read(command, workdir, overrides)
	if read.UnreadConfig {
		return fmt.Sprintf("piko can't verify that this command keeps git inside the worktree at %s, as git may take its working tree from a repository's config: %s.", iso.root, read.Opaque)
	}
	if read.Opaque != "" {
		return fmt.Sprintf("piko can't verify that this command keeps git inside the worktree at %s: %s. Split it into plain, separate commands whose names and git options are spelled out, run from the worktree.", iso.root, read.Opaque)
	}
	for _, dir := range read.Dirs[1:] {
		if iso.blocks(dir) {
			return fmt.Sprintf("the command changes to %s in the main checkout, and this session works in the worktree at %s.", dir, iso.root)
		}
	}
	for _, dir := range read.GitDirs {
		if iso.blocks(dir) {
			return fmt.Sprintf("the command points git at %s in the main checkout, and this session works in the worktree at %s.", dir, iso.root)
		}
	}
	if read.UnknownDir {
		return fmt.Sprintf("the command changes to a directory piko can't read before it runs, which could be the main checkout this session left for the worktree at %s. Set workdir instead.", iso.root)
	}
	if at := slices.IndexFunc(read.GitCalls, func(c shellscan.GitCall) bool { return c.MovedBy != "" }); at >= 0 {
		return fmt.Sprintf("%s, so git could run in the main checkout this session left for the worktree at %s. Set workdir instead, and give git its options directly.", read.GitCalls[at].MovedBy, iso.root)
	}
	if slices.ContainsFunc(read.GitCalls, func(c shellscan.GitCall) bool { return c.ShellAlias }) {
		return fmt.Sprintf("git's subcommand is, or may be, an alias the command defines, and an alias the command defines runs a shell command or has text only known as it runs. git runs that from its working tree's root and piko doesn't read it, so it could point git at the main checkout this session left for the worktree at %s. Run the aliases' commands directly instead.", iso.root)
	}
	return ""
}

// worktreeHost moves an agent between where it started and a worktree.
type worktreeHost interface {
	enterWorktree(ctx context.Context, name, path string) (string, error)
	exitWorktree(ctx context.Context, action string, discard bool) (string, error)
	// entersOnly is set for a subagent, which can enter a worktree under .agents/worktrees but not create one.
	entersOnly() bool
	leavesWorktrees() bool
}

func (a *Agent) entersOnly() bool { return a.depth > 0 }

// worktreeChangedMsg tells the daemon the session's directory moved, so its state shows the new one.
type worktreeChangedMsg struct{}

const (
	worktreeBranchPrefix = "worktree-"
	maxWorktreeName      = 64
	enterWorktreeReason  = "moves the session's working directory, write access and project configuration to a worktree outside .agents/worktrees"
	// A fresh worktree fetches the remote's default branch when the repository went this long without a fetch, for at most worktreeFetchTimeout.
	worktreeFetchInterval = 24 * time.Hour
	worktreeFetchTimeout  = 5 * time.Second
)

var worktreeNameSegment = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func validateWorktreeName(name string) error {
	if len(name) > maxWorktreeName {
		return fmt.Errorf("worktree name is longer than %d characters", maxWorktreeName)
	}
	for seg := range strings.SplitSeq(name, "/") {
		if seg == "." || seg == ".." || !worktreeNameSegment.MatchString(seg) {
			return fmt.Errorf("worktree name %q: each /-separated part may hold only letters, digits, dots, underscores and dashes", name)
		}
	}
	return nil
}

func randomWorktreeName(prefix string) (string, error) {
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b), nil
}

// cwd is where the agent works: the worktree it entered, or the directory it started in.
func (a *Agent) cwd() string {
	if wt := a.worktree.Load(); wt != nil {
		return wt.Dir
	}
	return a.workspace
}

// WorktreeDir is the session's directory in the worktree it entered, or "" while it works where it launched.
func (a *Agent) WorktreeDir() string {
	if wt := a.worktree.Load(); wt != nil {
		return wt.Dir
	}
	return ""
}

func (a *Agent) worktreeRecord() *SessionWorktree {
	if wt := a.worktree.Load(); wt != nil {
		rec := wt.SessionWorktree
		return &rec
	}
	return nil
}

// borrowed is the worktree for a copy of the session to work in, as if it had entered it by path: removing it stays
// with the session that made it, whose work it holds.
func (w *SessionWorktree) borrowed() *SessionWorktree {
	if w == nil {
		return nil
	}
	return &SessionWorktree{Root: w.Root, Dir: w.Dir, Hook: w.Hook}
}

// isolation is what keeps this agent out of the checkouts it left: its own while it works in a worktree it entered,
// else whatever held where it was spawned.
func (a *Agent) isolation() *worktreeIsolation {
	if wt := a.worktree.Load(); wt != nil {
		return wt.isolation()
	}
	return a.spawnIsolation
}

// worktreeTools hosts EnterWorktree and ExitWorktree, for an agent with a session to record where it works.
func (a *Agent) worktreeTools() worktreeHost {
	if a.sessionId == "" {
		return nil
	}
	return a
}

// leavesWorktrees reports whether the agent gets ExitWorktree: all but a subagent isolated in a worktree of its own.
func (a *Agent) leavesWorktrees() bool {
	return a.depth == 0 || !a.isolatedChild
}

// mainCheckoutRoot is the root of the main checkout of dir's repository, which its linked worktrees hang off, or ""
// outside git.
func mainCheckoutRoot(ctx context.Context, dir string) string {
	if common, err := gitrepo.Output(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
		if common = strings.TrimSpace(common); filepath.Base(common) == ".git" {
			return fspath.Canonicalize(filepath.Dir(common))
		}
	}
	if root := gitrepo.Root(ctx, dir); root != "" {
		return fspath.Canonicalize(root)
	}
	return ""
}

// managedWorktreesDir is where EnterWorktree makes worktrees: .agents/worktrees in the main checkout of dir's
// repository.
func managedWorktreesDir(ctx context.Context, dir string) string {
	if root := mainCheckoutRoot(ctx, dir); root != "" {
		return filepath.Join(root, ".agents", "worktrees")
	}
	return ""
}

// worktreeMains are the checkouts an agent in a worktree stays out of: the repository it started in and, when that is
// itself a linked worktree, the main checkout it links to. Outside git it is the directory it started in.
func worktreeMains(ctx context.Context, start string) []string {
	var mains []string
	for _, dir := range []string{gitrepo.Root(ctx, start), mainCheckoutRoot(ctx, start)} {
		if dir == "" {
			continue
		}
		if dir = fspath.Canonicalize(dir); !slices.Contains(mains, dir) {
			mains = append(mains, dir)
		}
	}
	if len(mains) == 0 {
		mains = append(mains, fspath.Canonicalize(start))
	}
	return mains
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func listWorktrees(ctx context.Context, dir string) []string {
	out, err := gitrepo.Output(ctx, dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil
	}
	var roots []string
	for line := range strings.SplitSeq(out, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			roots = append(roots, fspath.Canonicalize(p))
		}
	}
	return roots
}

// symlinkBelow is the first symlink path runs through inside root, or "": a symlink committed to the repository
// could aim a worktree outside it.
func symlinkBelow(root, path string) string {
	if root == "" || !filepath.IsAbs(path) {
		return ""
	}
	cur := filepath.VolumeName(path) + string(filepath.Separator)
	rest := strings.TrimPrefix(filepath.Clean(path), cur)
	for part := range strings.SplitSeq(rest, string(filepath.Separator)) {
		if part == "" {
			continue
		}
		next := filepath.Join(cur, part)
		info, err := os.Lstat(next)
		if err != nil {
			return ""
		}
		if info.Mode()&os.ModeSymlink != 0 && fspath.UnderRoot(fspath.Canonicalize(cur), root) {
			return next
		}
		cur = next
	}
	return ""
}

func (a *Agent) enterWorktree(ctx context.Context, name, path string) (string, error) {
	if name != "" && path != "" {
		return "", errors.New("name and path are mutually exclusive")
	}
	if a.depth > 0 && path == "" {
		return "Error: a subagent can't create a worktree. Enter one that already exists under .agents/worktrees with path.", nil
	}
	a.worktreeMu.Lock()
	defer a.worktreeMu.Unlock()
	current := a.worktree.Load()
	if path != "" {
		next, msg, err := a.existingWorktree(ctx, path, current)
		if next == nil {
			return msg, err
		}
		a.switchWorktree(ctx, next)
		return fmt.Sprintf("Switched to the worktree at %s; work continues in %s. Use ExitWorktree with action \"keep\" to return to %s.", next.Root, next.Dir, a.workspace), nil
	}
	if current != nil {
		return fmt.Sprintf("Error: this session already works in the worktree at %s. Switch to another with path, or leave this one with ExitWorktree before creating a new one.", current.Root), nil
	}
	next, reopened, err := a.createWorktree(ctx, name)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	a.switchWorktree(ctx, next)
	switch {
	case next.Hook:
		return fmt.Sprintf("The WorktreeCreate hook created the worktree at %s, and the session now works in it. Use ExitWorktree to leave it.", next.Root), nil
	case reopened:
		return fmt.Sprintf("Reopened the existing worktree at %s, and the session now works in it. Use ExitWorktree to leave it.", next.Root), nil
	}
	return fmt.Sprintf("Created worktree at %s on branch %s. The session now works in the worktree. Use ExitWorktree to leave it.", next.Root, next.Branch), nil
}

// enterNewWorktree moves a session that has not started into the named worktree as EnterWorktree does, and reports
// whether it made the worktree rather than reopening one.
func (a *Agent) enterNewWorktree(ctx context.Context, name string) (bool, error) {
	a.worktreeMu.Lock()
	defer a.worktreeMu.Unlock()
	next, reopened, err := a.createWorktree(ctx, name)
	if err != nil {
		return false, err
	}
	a.switchWorktree(ctx, next)
	return !reopened, nil
}

// createWorktree makes the named worktree: with the WorktreeCreate hooks when there are any, else with git. A git
// worktree of that name that already exists is reopened.
func (a *Agent) createWorktree(ctx context.Context, name string) (*activeWorktree, bool, error) {
	if name == "" {
		generated, err := randomWorktreeName("wt-")
		if err != nil {
			return nil, false, err
		}
		name = generated
	} else if err := validateWorktreeName(name); err != nil {
		return nil, false, err
	}
	if a.hooks.HasHooks(hooks.WorktreeCreate) {
		wt, err := a.hookWorktree(ctx, name)
		return wt, false, err
	}
	return a.gitWorktree(ctx, name)
}

func (a *Agent) gitWorktree(ctx context.Context, name string) (*activeWorktree, bool, error) {
	main := mainCheckoutRoot(ctx, a.workspace)
	if main == "" {
		return nil, false, fmt.Errorf("%s is not in a git repository; a WorktreeCreate hook can make worktrees outside git", a.workspace)
	}
	dir := filepath.Join(main, ".agents", "worktrees", filepath.FromSlash(name))
	if link := symlinkBelow(main, dir); link != "" {
		return nil, false, fmt.Errorf("%s is a symlink, which could aim the worktree outside the repository; remove it and try again", link)
	}
	wt := &activeWorktree{Root: dir, Name: name, Branch: worktreeBranchPrefix + name, mains: worktreeMains(ctx, a.workspace)}
	baseRef := config.Load(a.workspace).WorktreeBaseRef()
	if _, err := os.Lstat(dir); err == nil {
		if !slices.Contains(listWorktrees(ctx, a.workspace), dir) {
			return nil, false, fmt.Errorf("%s exists but is not a worktree of this repository; pick another name", dir)
		}
		wt.Dir = worktreeChildDir(ctx, a.workspace, dir)
		return wt, true, nil
	}
	// The fetch and git worktree add below run the repository's hooks and the programs its config names.
	if reason := a.unacceptedRepositoryChange(a.workspace); reason != "" {
		return nil, false, fmt.Errorf("adding a worktree %s. A Bash command asks about it; once that is approved, try again", reason)
	}
	base, err := worktreeBase(ctx, a.workspace, baseRef, true)
	if err != nil {
		return nil, false, err
	}
	rec, err := addNamedWorktree(ctx, a.workspace, main, name, base)
	if err != nil {
		return nil, false, err
	}
	rec.Dir = worktreeChildDir(ctx, a.workspace, rec.Root)
	return &activeWorktree{SessionWorktree: rec, mains: wt.mains}, false, nil
}

// addNamedWorktree checks base out on a new branch in the worktree for name under .agents/worktrees of main, the main
// checkout of source's repository.
func addNamedWorktree(ctx context.Context, source, main, name, base string) (SessionWorktree, error) {
	wt := SessionWorktree{Root: filepath.Join(main, ".agents", "worktrees", filepath.FromSlash(name)), Name: name, Branch: worktreeBranchPrefix + name}
	if err := os.MkdirAll(filepath.Dir(wt.Root), 0o755); err != nil {
		return SessionWorktree{}, err
	}
	removal := wt.removal(source)
	if err := gitAddWorktree(ctx, source, wt.Root, wt.Branch, base); err != nil {
		// Only the folders: what git refused may be another session's worktree of the same name.
		removeEmptyFolders(wt.Root, removal.parent)
		return SessionWorktree{}, err
	}
	return wt, nil
}

// forkWorktree makes the worktree for a copy of a session that launched in workspace, of the repository whose main
// checkout is main, and works in dir: a new one on a branch of its own at the commit dir is at, with the copy in the
// same directory of it that the session works in.
func forkWorktree(ctx context.Context, workspace, main, dir string) (*SessionWorktree, error) {
	head, err := worktreeBase(ctx, dir, settings.WorktreeBaseHead, false)
	if err != nil {
		return nil, err
	}
	name, err := randomWorktreeName("fork-")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(main, ".agents", "worktrees", name)
	if link := symlinkBelow(main, path); link != "" {
		return nil, fmt.Errorf("%s is a symlink, which could aim the worktree outside the repository", link)
	}
	// A fork never reopens a worktree, which would put the copy where another session works.
	if _, err := os.Lstat(path); err == nil {
		return nil, fmt.Errorf("%s already exists", path)
	}
	wt, err := addNamedWorktree(ctx, workspace, main, name, head)
	if err != nil {
		return nil, err
	}
	wt.Dir = worktreeChildDir(ctx, dir, wt.Root)
	return &wt, nil
}

// removal is how a worktree git made for EnterWorktree goes away: with its branch and the folders its name made below
// .agents/worktrees.
func (w SessionWorktree) removal(source string) sessionWorktree {
	top := w.Root
	for range strings.Count(w.Name, "/") {
		top = filepath.Dir(top)
	}
	return sessionWorktree{source: source, dir: w.Root, parent: top, branch: w.Branch}
}

// worktreeBase is the commit a new worktree branches from: with baseRef "head" the HEAD of dir, else origin's
// default branch (origin/HEAD), kept current first when fetch is set, and dir's HEAD when origin has none.
func worktreeBase(ctx context.Context, dir, baseRef string, fetch bool) (string, error) {
	if baseRef != settings.WorktreeBaseHead {
		if fetch {
			refreshOriginHead(ctx, dir)
		}
		if ref, err := gitrepo.Output(ctx, dir, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil {
			ref = strings.TrimSpace(ref)
			if _, err := gitrepo.Output(ctx, dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
				return ref, nil
			}
		}
	}
	head, err := gitrepo.Output(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return "", fmt.Errorf("%s has no commit to start a worktree from", dir)
	}
	return strings.TrimSpace(head), nil
}

// refreshOriginHead keeps origin's default branch current: it asks origin which branch that is when the repository
// hasn't recorded it, and fetches the branch when the repository went worktreeFetchInterval without a fetch. Both
// together take at most worktreeFetchTimeout and never ask for a password, passphrase or host key.
func refreshOriginHead(ctx context.Context, dir string) {
	if _, err := gitrepo.Output(ctx, dir, "remote", "get-url", "origin"); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, worktreeFetchTimeout)
	defer cancel()
	ref, err := gitrepo.Output(ctx, dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		if quietGit(ctx, dir, "remote", "set-head", "origin", "--auto") != nil {
			return
		}
		if ref, err = gitrepo.Output(ctx, dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err != nil {
			return
		}
	}
	if fetchedWithin(ctx, dir, worktreeFetchInterval) {
		return
	}
	if branch, ok := strings.CutPrefix(strings.TrimSpace(ref), "origin/"); ok && branch != "" {
		_ = quietGit(ctx, dir, "fetch", "--quiet", "--no-tags", "origin", branch)
	}
}

// fetchedWithin reports whether dir's repository was fetched within d, by its own FETCH_HEAD or its main checkout's.
func fetchedWithin(ctx context.Context, dir string, d time.Duration) bool {
	var files []string
	if own, err := gitrepo.Output(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", "FETCH_HEAD"); err == nil {
		files = append(files, strings.TrimSpace(own))
	}
	if common, err := gitrepo.Output(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
		files = append(files, filepath.Join(strings.TrimSpace(common), "FETCH_HEAD"))
	}
	return slices.ContainsFunc(files, func(f string) bool {
		info, err := os.Stat(f)
		return err == nil && time.Since(info.ModTime()) < d
	})
}

// quietGit runs git with no terminal to ask on: a prompt for credentials or a new host key fails the call instead.
func quietGit(ctx context.Context, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, owngit.Path(), owngit.Args(args...)...)
	cmd.Dir = dir
	cmd.Env = append(env.Child(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never", "SSH_ASKPASS_REQUIRE=never")
	if env.GitSSHCommand() == "" {
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	cmd.WaitDelay = time.Second
	return cmd.Run()
}

// hookWorktree has the WorktreeCreate hooks make the worktree in place of git, and checks the path they name.
func (a *Agent) hookWorktree(ctx context.Context, name string) (*activeWorktree, error) {
	ranIn := a.subagentRoot().cwd()
	out := a.dispatchHook(ctx, hooks.WorktreeCreate, hooks.WorktreeCreateInput(name))
	if len(out.HookErrors) > 0 {
		return nil, fmt.Errorf("the WorktreeCreate hook failed: %s", out.HookErrors[0].Summary)
	}
	if out.WorktreePath == "" {
		return nil, errors.New("the WorktreeCreate hook named no worktree path")
	}
	dir, err := hookWorktreePath(ranIn, out.WorktreePath, mainCheckoutRoot(ctx, a.workspace))
	if err != nil {
		return nil, err
	}
	mains := worktreeMains(ctx, a.workspace)
	if slices.Contains(mains, dir) {
		return nil, fmt.Errorf("the WorktreeCreate hook named %s, the checkout the session started in, not a separate worktree", dir)
	}
	return &activeWorktree{Root: dir, Dir: dir, Name: name, Hook: true, mains: mains}, nil
}

// hookWorktreePath is the directory a WorktreeCreate hook named, a relative path read from where the hook ran. It
// refuses an absolute path holding . or .., a path through a symlink inside the repository, and anything not a
// directory.
func hookWorktreePath(ranIn, path, repoRoot string) (string, error) {
	if filepath.IsAbs(fspath.Native(path)) {
		for seg := range strings.SplitSeq(filepath.ToSlash(path), "/") {
			if seg == "." || seg == ".." {
				return "", fmt.Errorf("the WorktreeCreate hook named %s, an absolute path with a %q part; return a normalized path", path, seg)
			}
		}
	}
	dir := fspath.Abs(ranIn, path)
	if link := symlinkBelow(repoRoot, dir); link != "" {
		return "", fmt.Errorf("the WorktreeCreate hook named %s, which runs through the symlink %s inside the repository; return a path that doesn't", path, link)
	}
	if !isDirectory(dir) {
		return "", fmt.Errorf("the WorktreeCreate hook named %s, which is not a directory piko can enter", dir)
	}
	return fspath.Canonicalize(dir), nil
}

// existingWorktree checks a path EnterWorktree may switch into. A nil worktree comes with what to tell the model, or
// the rejection of the approval it needed.
func (a *Agent) existingWorktree(ctx context.Context, path string, current *activeWorktree) (*activeWorktree, string, error) {
	dir := fspath.Canonicalize(fspath.Abs(a.cwd(), path))
	if !isDirectory(dir) {
		return nil, fmt.Sprintf("Error: %s is not a directory.", dir), nil
	}
	root := ""
	if top := gitrepo.Root(ctx, dir); top != "" {
		root = fspath.Canonicalize(top)
	}
	if root == "" || !slices.Contains(listWorktrees(ctx, a.workspace), root) {
		return nil, fmt.Sprintf("Error: %s is not in a worktree of the repository at %s (see git worktree list).", dir, a.workspace), nil
	}
	mains := worktreeMains(ctx, a.workspace)
	if slices.Contains(mains, root) {
		return nil, fmt.Sprintf("Error: %s is the checkout this agent started in. Use ExitWorktree to return to it.", root), nil
	}
	if current != nil && current.Root == root {
		return nil, fmt.Sprintf("Already working in the worktree at %s.", root), nil
	}
	managed := false
	if dirs := managedWorktreesDir(ctx, a.workspace); dirs != "" {
		managed = fspath.UnderRoot(root, dirs)
	}
	if !managed {
		switch {
		case a.depth > 0:
			return nil, fmt.Sprintf("Error: a subagent can only enter a worktree under %s.", managedWorktreesDir(ctx, a.workspace)), nil
		case current != nil:
			return nil, fmt.Sprintf("Error: from a worktree, the session can only switch into another under .agents/worktrees. Leave this one with ExitWorktree before entering %s.", root), nil
		}
		if err := a.approveWorktreePath(ctx, root); err != nil {
			return nil, "", err
		}
	}
	return &activeWorktree{Root: root, Dir: dir, mains: mains}, "", nil
}

// approveWorktreePath asks a person before the session moves into a worktree outside .agents/worktrees; only bypass
// skips it, and the auto reviewer never answers it.
func (a *Agent) approveWorktreePath(ctx context.Context, root string) error {
	mode := a.engine.Mode()
	if a.engine.RemoteTurn() {
		mode = permissions.Clamp(mode, a.engine.RemoteCeiling())
	}
	if mode == permissions.ModeBypass {
		return nil
	}
	hooks.NotifyPermissionPrompt(a.hooks, "EnterWorktree", enterWorktreeReason)
	command := "EnterWorktree " + root
	if rej := approval.Refusal(a.confirm(ctx, "EnterWorktree", command, enterWorktreeReason), command, enterWorktreeReason); rej != nil {
		return rej
	}
	return nil
}

func (a *Agent) exitWorktree(ctx context.Context, action string, discard bool) (string, error) {
	out, err := a.leaveWorktree(ctx, action, discard, a.engine.RemoteTurn())
	return out.message, err
}

// leaveWorktree is exitWorktree with its outcome.
func (a *Agent) leaveWorktree(ctx context.Context, action string, discard, remote bool) (worktreeExit, error) {
	if action != "keep" && action != "remove" {
		return worktreeExit{}, fmt.Errorf("action must be \"keep\" or \"remove\", not %q", action)
	}
	a.worktreeMu.Lock()
	defer a.worktreeMu.Unlock()
	return a.exitWorktreeLocked(ctx, action, discard, "", "", remote)
}

// worktreeExit is what leaving a worktree did: the sentence the model and the terminal read, and the outcome for a
// caller that says it in its own words.
type worktreeExit struct {
	message string
	outcome serverapi.WorktreeExitOutcome
}

func (a *Agent) exitWorktreeLocked(ctx context.Context, action string, discard bool, expectedRoot, expectedInstance string, remote bool) (worktreeExit, error) {
	wt := a.worktree.Load()
	if (expectedRoot != "" || expectedInstance != "") && (expectedRoot == "" || expectedInstance == "" || wt == nil || wt.Root != expectedRoot || wt.instance != expectedInstance || (action == "remove" && wt.Name == "")) {
		return worktreeExit{"Worktree changed; it was not removed.", serverapi.WorktreeChanged}, nil
	}
	if wt == nil {
		return worktreeExit{fmt.Sprintf("No worktree session is active, so nothing changed. Work continues in %s.", a.workspace), serverapi.WorktreeChanged}, nil
	}
	// Automatic cleanup cannot establish that other sessions or handoff peers have left this root.
	if expectedRoot != "" && action == "remove" && !discard {
		return worktreeExit{"Worktree not removed: other sessions may still be using it.", serverapi.WorktreeRefused}, nil
	}
	if action == "keep" {
		a.switchWorktree(ctx, nil)
		return worktreeExit{fmt.Sprintf("Left the worktree at %s, which stays on disk. Work continues in %s again.", wt.Root, a.workspace), serverapi.WorktreeLeft}, nil
	}
	if wt.Name == "" {
		return worktreeExit{fmt.Sprintf("Error: ExitWorktree removes only a worktree EnterWorktree created by name, and %s was entered by path. Use action \"keep\".", wt.Root), serverapi.WorktreeRefused}, nil
	}
	if n := a.shellTasks.Running(); n > 0 {
		return worktreeExit{fmt.Sprintf("Error: %d background command(s) are still running. Stop them with KillShell before removing the worktree they may be using.", n), serverapi.WorktreeBusy}, nil
	}
	unaccepted := func(dir string) string { return a.unacceptedRepositoryChangeForOrigin(dir, remote) }
	// A matching worktree instance and permission to discard files do not authorize a remote request to run repository programs.
	if remote || (expectedRoot == "" && !wt.Hook) {
		if reason := unaccepted(a.workspace); reason != "" {
			return worktreeExit{"Error: removing the worktree " + reason + ". A Bash command asks about it; once that is approved, try again, or use action \"keep\".", serverapi.WorktreeRefused}, nil
		}
	}
	if !discard {
		if wt.Hook {
			return worktreeExit{"Error: the WorktreeCreate hook made this worktree, so piko can't check it for work that removing it would delete. Confirm with the user, then call again with discard_changes: true, or use action \"keep\".", serverapi.WorktreeRefused}, nil
		}
		if changes := worktreeChanges(ctx, wt.SessionWorktree, unaccepted); changes != "" {
			return worktreeExit{"Error: the worktree holds work that removing it would delete:\n" + changes + "\nConfirm with the user, then call again with discard_changes: true, or use action \"keep\".", serverapi.WorktreeRefused}, nil
		}
	}
	a.switchWorktree(ctx, nil)
	if err := a.removeWorktree(ctx, wt.SessionWorktree); err != nil {
		return worktreeExit{fmt.Sprintf("Left the worktree; work continues in %s again. Removing %s failed, so it stays on disk: %v", a.workspace, wt.Root, err), serverapi.WorktreeRemoveFailed}, nil
	}
	if wt.Hook {
		return worktreeExit{fmt.Sprintf("Removed the worktree at %s. Work continues in %s again.", wt.Root, a.workspace), serverapi.WorktreeRemoved}, nil
	}
	return worktreeExit{fmt.Sprintf("Removed the worktree at %s and its branch %s. Work continues in %s again.", wt.Root, wt.Branch, a.workspace), serverapi.WorktreeRemoved}, nil
}

// removeWorktree deletes a worktree EnterWorktree created. One a hook made goes through the WorktreeRemove hooks, or
// as git worktree remove --force would remove it when there are none, and keeps any branch the hook made.
func (a *Agent) removeWorktree(ctx context.Context, wt SessionWorktree) error {
	if !wt.Hook {
		return wt.removal(a.workspace).removeChecked(ctx)
	}
	if !a.hooks.HasHooks(hooks.WorktreeRemove) {
		return sessionWorktree{source: a.workspace, dir: wt.Root, parent: wt.Root}.removeChecked(ctx)
	}
	out := a.dispatchHook(ctx, hooks.WorktreeRemove, hooks.WorktreeRemoveInput(wt.Root))
	if _, err := os.Lstat(wt.Root); len(out.HookErrors) > 0 && err == nil {
		return fmt.Errorf("the WorktreeRemove hook failed: %s", out.HookErrors[0].Summary)
	}
	return nil
}

// worktreeWork is what removing a created worktree would delete: its uncommitted files and the commits no other branch,
// tag or remote has, the first worktreeWorkShown of each as git lists them, and what git could not read.
type worktreeWork struct {
	fileCount, commitCount int
	files, commits         []string
	failures               []string
}

const worktreeWorkShown = 20

func readWorktreeWork(ctx context.Context, wt SessionWorktree, unaccepted func(dir string) string) worktreeWork {
	var w worktreeWork
	if reason := ownGitRefused(unaccepted, wt.Root); reason != "" {
		w.failures = append(w.failures, "its status was not read, since reading it "+reason)
	} else if status, err := gitrepo.Output(ctx, wt.Root, "-c", "core.quotePath=false", "status", "--porcelain", "--untracked-files=all"); err != nil {
		w.failures = append(w.failures, fmt.Sprintf("its status could not be read: %v", err))
	} else {
		w.fileCount, w.files = shownLines(status)
	}
	revs := []string{"HEAD"}
	if wt.Branch != "" {
		if _, err := gitrepo.Output(ctx, wt.Root, "rev-parse", "--verify", "--quiet", "refs/heads/"+wt.Branch); err == nil {
			revs = append(revs, "refs/heads/"+wt.Branch)
		}
		revs = append(revs, "--not", "--exclude="+wt.Branch)
	} else {
		revs = append(revs, "--not")
	}
	revs = append(revs, "--branches", "--remotes", "--tags", "--")
	count, err := gitrepo.Output(ctx, wt.Root, append([]string{"rev-list", "--count"}, revs...)...)
	if err != nil {
		w.failures = append(w.failures, fmt.Sprintf("its commits could not be read: %v", err))
		return w
	}
	if w.commitCount, _ = strconv.Atoi(strings.TrimSpace(count)); w.commitCount > 0 {
		log, _ := gitrepo.Output(ctx, wt.Root, append([]string{"log", "--format=%h %s", "-n", strconv.Itoa(worktreeWorkShown)}, revs...)...)
		_, w.commits = shownLines(log)
	}
	return w
}

// shownLines counts git's output lines and keeps the first worktreeWorkShown.
func shownLines(out string) (int, []string) {
	out = strings.TrimRight(out, "\n")
	if strings.TrimSpace(out) == "" {
		return 0, nil
	}
	lines := strings.Split(out, "\n")
	return len(lines), lines[:min(len(lines), worktreeWorkShown)]
}

// String is the summary the model reads.
func (w worktreeWork) String() string {
	var b strings.Builder
	for _, failure := range w.failures {
		fmt.Fprintf(&b, "- %s\n", failure)
	}
	if w.fileCount > 0 {
		fmt.Fprintf(&b, "Uncommitted files:\n%s\n", moreLines(w.files, w.fileCount))
	}
	if w.commitCount > 0 {
		fmt.Fprintf(&b, "%d commit(s) no other branch, tag or remote has:\n%s\n", w.commitCount, moreLines(w.commits, w.commitCount))
	}
	return strings.TrimSpace(b.String())
}

func moreLines(shown []string, total int) string {
	s := strings.Join(shown, "\n")
	if total > len(shown) {
		s += fmt.Sprintf("\n… and %d more", total-len(shown))
	}
	return s
}

// worktreeChanges lists what removing a created worktree would lose: uncommitted files and commits no other branch,
// tag or remote has.
func worktreeChanges(ctx context.Context, wt SessionWorktree, unaccepted func(dir string) string) string {
	return readWorktreeWork(ctx, wt, unaccepted).String()
}

// switchWorktree points the agent at next, or back where it started when next is nil: its tools, file picker,
// system prompt and, for the session, hooks and project configuration follow, and the header records where it works
// so a resume returns there.
func (a *Agent) switchWorktree(ctx context.Context, next *activeWorktree) {
	if next != nil {
		next.instance = randomHex(16)
	}
	a.worktree.Store(next)
	a.followWorktree(ctx)
	a.rebuildSystemPrompt(ctx)
	a.recordProjectInstructions()
	a.updateSessionHeader(func(*Session) {})
	if a.depth == 0 && a.uiSend != nil {
		a.uiSend(worktreeChangedMsg{})
	}
}

// followWorktree moves what reads the agent's directory to where it now works. A subagent's move stays its own: the
// session's hooks and configuration stay where the session works.
func (a *Agent) followWorktree(ctx context.Context) {
	a.pinWorkspaceSandbox()
	a.rebuildTools()
	if a.depth == 0 {
		a.hooks.SetCwd(a.cwd())
		a.followProjectConfig(ctx)
	}
	a.fileListMu.Lock()
	a.fileList, a.fileListAt = nil, time.Time{}
	a.fileListMu.Unlock()
}

// restoreWorktree returns a resumed agent to the worktree it worked in. One that is gone or no longer a worktree of
// the repository leaves it where it started, with a notice saying so.
func (a *Agent) restoreWorktree(ctx context.Context, rec *SessionWorktree) {
	a.worktreeMu.Lock()
	defer a.worktreeMu.Unlock()
	var next *activeWorktree
	a.worktreeNotice = ""
	if rec != nil {
		if a.worktreeNotice = lostWorktree(ctx, *rec, a.workspace); a.worktreeNotice == "" {
			next = &activeWorktree{SessionWorktree: *rec, mains: worktreeMains(ctx, a.workspace), instance: randomHex(16)}
		}
	}
	if next == nil && a.worktree.Load() == nil {
		return
	}
	a.worktree.Store(next)
	a.followWorktree(ctx)
}

// lostWorktree says why a session that launched in workspace can't return to rec, or "" when it can.
func lostWorktree(ctx context.Context, rec SessionWorktree, workspace string) string {
	switch {
	case !isDirectory(rec.Dir):
		return missingWorktreeNotice(rec.Root, workspace)
	case !rec.Hook && !slices.Contains(listWorktrees(ctx, workspace), fspath.Canonicalize(rec.Root)):
		return fmt.Sprintf("%s is no longer a worktree of the repository at %s, so the session continues there instead.", rec.Root, workspace)
	}
	return ""
}

func missingWorktreeNotice(root, workspace string) string {
	return fmt.Sprintf("Your worktree %s no longer exists, so the session continues in %s.", root, workspace)
}

// leaveMissingWorktree returns the agent to where it started when the worktree it works in was deleted since its last
// turn, with what to tell the user, or "" when it still works where it did.
func (a *Agent) leaveMissingWorktree(ctx context.Context) string {
	a.worktreeMu.Lock()
	defer a.worktreeMu.Unlock()
	wt := a.worktree.Load()
	if wt == nil || isDirectory(wt.Dir) {
		return ""
	}
	a.switchWorktree(ctx, nil)
	return missingWorktreeNotice(wt.Root, a.workspace)
}

// WorktreeState is the session's worktree with what removing it would delete.
func (a *Agent) WorktreeState(ctx context.Context, remote bool) serverapi.SessionWorktree {
	wt := a.worktree.Load()
	if wt == nil {
		return serverapi.SessionWorktree{}
	}
	out := worktreeState(ctx, wt.SessionWorktree, func(dir string) string {
		return a.unacceptedRepositoryChangeForOrigin(dir, remote)
	})
	out.Instance = wt.instance
	return out
}

func worktreeState(ctx context.Context, wt SessionWorktree, unaccepted func(dir string) string) serverapi.SessionWorktree {
	out := serverapi.SessionWorktree{Root: wt.Root, Name: wt.Name, Branch: wt.Branch, Hook: wt.Hook, Removable: wt.Name != "" && !wt.Hook}
	// A hook's worktree that isn't its own checkout would report the status of the repository around it.
	if wt.Name != "" && (!wt.Hook || fspath.Canonicalize(gitrepo.Root(ctx, wt.Root)) == fspath.Canonicalize(wt.Root)) {
		work := readWorktreeWork(ctx, wt, unaccepted)
		out.FileCount, out.Files, out.CommitCount, out.Commits = work.fileCount, work.files, work.commitCount, work.commits
		out.Unchecked = len(work.failures) > 0
	}
	return out
}

// savedWorktree is the worktree a session's header says it works in, with the directory it launched in, or nil when
// that worktree is gone, as resuming the session would find.
func savedWorktree(ctx context.Context, id string) (*SessionWorktree, string, error) {
	header, err := lastSessionHeader(id)
	if err == nil && header == nil {
		header, _, _, _, err = loadSessionEntries(id)
	}
	if err != nil {
		return nil, "", err
	}
	if rec := header.Worktree; rec != nil && lostWorktree(ctx, *rec, header.Workspace) == "" {
		return rec, header.Workspace, nil
	}
	return nil, header.Workspace, nil
}

// TakeWorktreeNotice returns, once, what resuming said about a worktree the session could not return to.
func (a *Agent) TakeWorktreeNotice() string {
	a.worktreeMu.Lock()
	defer a.worktreeMu.Unlock()
	notice := a.worktreeNotice
	a.worktreeNotice = ""
	return notice
}

// workingWorktree is the worktree the agent works in: its own, or the session's when the agent works inside it.
func (a *Agent) workingWorktree() *activeWorktree {
	if wt := a.worktree.Load(); wt != nil {
		return wt
	}
	wt := a.subagentRoot().worktree.Load()
	if wt == nil || !fspath.UnderRoot(fspath.Canonicalize(a.cwd()), wt.Root) {
		return nil
	}
	return wt
}

// worktreeBranch is the branch git made for the worktree the agent works in, "" for one entered by path or a hook made.
func (a *Agent) worktreeBranch() string {
	if wt := a.workingWorktree(); wt != nil {
		return wt.Branch
	}
	return ""
}

// worktreePrompt tells the model it works in a worktree, which the working directory alone doesn't say.
func (a *Agent) worktreePrompt() string {
	wt := a.workingWorktree()
	if wt == nil {
		return ""
	}
	mains := strings.Join(wt.mains, " and ")
	return fmt.Sprintf("\n\n# Worktree\nYou work in a git worktree at %s, an isolated copy of the repository at %s. Run commands from the worktree and edit its files; edits, commands and git calls aimed at %s are refused until ExitWorktree.", wt.Root, mains, mains)
}
