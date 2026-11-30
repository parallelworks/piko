package code

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/ossandbox"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/internal/env"
	"github.com/parallelworks/core/cmd/cli/internal/owngit"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/parallelworks/core/internal/paths"
)

// sandboxCacheDir holds the build caches sandboxed commands write instead of the user's, so a command can't leave something the user's own builds pick up.
const sandboxCacheDir = "code-sandbox"

// shellSandboxPolicy describes the requested protection; not every backend can enforce it for paths that don't exist yet.
func shellSandboxPolicy(ctx context.Context, workspace string, writable []string, localhost bool) (ossandbox.Policy, error) {
	spelled, err := filepath.Abs(workspace)
	if err != nil {
		return ossandbox.Policy{}, err
	}
	ws := canonicalizePath(spelled)
	state, err := paths.StatePath()
	if err != nil {
		return ossandbox.Policy{}, err
	}
	cache, err := paths.CachePath(sandboxCacheDir)
	if err != nil {
		return ossandbox.Policy{}, err
	}
	goCache, npmCache := filepath.Join(cache, "go-build"), filepath.Join(cache, "npm")
	for _, dir := range []string{goCache, npmCache} {
		if err := paths.EnsureDir(dir); err != nil {
			return ossandbox.Policy{}, err
		}
	}
	p := ossandbox.Policy{
		StateDir:  canonicalizeAncestor(state),
		Localhost: localhost,
		Env:       map[string]string{"GOCACHE": goCache, "npm_config_cache": npmCache},
	}
	add := func(list *[]string, path string) {
		if path != "" && !slices.Contains(*list, path) {
			*list = append(*list, path)
		}
	}

	// spell are paths as pw or the user's git spell them, which the symlinks on the way to could send somewhere else.
	var spell []string
	protect := func(list *[]string, raw string) {
		add(list, canonicalizeAncestor(raw))
		spell = append(spell, raw)
	}

	add(&p.Writable, ws)
	add(&p.NoGit, ws)
	add(&p.Writable, canonicalizeAncestor(os.TempDir()))
	add(&p.Writable, canonicalizeAncestor("/tmp"))
	add(&p.Writable, canonicalizeAncestor(cache))
	for _, dir := range writable {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return ossandbox.Policy{}, err
		}
		add(&p.Writable, canonicalizeAncestor(abs))
		add(&p.NoGit, canonicalizeAncestor(abs))
	}
	// A program a sandboxed command put in a folder PATH searches, such as an activated virtualenv's bin, would run outside the sandbox the next time pw, a hook, an MCP server or an approved command looks one up.
	for _, dir := range filepath.SplitList(env.Path()) {
		if !filepath.IsAbs(dir) {
			continue
		}
		// A link on the way in a writable folder could be replaced by a folder of the command's own, wherever it leads now.
		if slices.ContainsFunc(symlinksAlong(dir), func(link string) bool { return underAnyRoot(link, p.Writable) }) {
			spell = append(spell, dir)
		}
		resolved := canonicalizeAncestor(dir)
		if !underAnyRoot(resolved, p.Writable) {
			continue
		}
		if slices.ContainsFunc(p.Writable, func(root string) bool { return underRoot(root, resolved) }) {
			return ossandbox.Policy{}, fmt.Errorf("PATH searches %s, which holds a folder sandboxed commands write, so a program one put there would run outside the sandbox; take it off PATH", dir)
		}
		if _, err := os.Stat(resolved); err != nil {
			// Held from the first folder missing on the way, as a link a command made there would lead the search somewhere it writes.
			for parent := filepath.Dir(resolved); parent != resolved; parent = filepath.Dir(resolved) {
				if _, err := os.Lstat(parent); err == nil {
					break
				}
				resolved = parent
			}
			add(&p.Dirs, resolved)
		}
		add(&p.Programs, resolved)
		spell = append(spell, dir)
	}
	// pw runs git outside the sandbox: a git a sandboxed command put where pw finds it would run there too.
	if git := owngit.Path(); git != "git" {
		if underAnyRoot(git, p.Writable) {
			return ossandbox.Policy{}, fmt.Errorf("pw runs %s, outside the sandbox, from a folder sandboxed commands can write", git)
		}
	} else if dir := writableGitSearch(p.Writable); dir != "" {
		return ossandbox.Policy{}, fmt.Errorf("pw looks for git, which it runs outside the sandbox, in %s, a folder sandboxed commands can write", dir)
	}
	// A commit, a hook or a submodule written in a repository's git state would run a program in the user's own git.
	// Not the temp folders or the cache: a .git a command wrote there would decide what every later sandbox protects.
	for _, root := range p.NoGit {
		for _, path := range repositoryGitPaths(ctx, root) {
			protect(&p.Git, path)
			// A submodule's missing folder, made empty as git leaves one not checked out.
			if _, err := os.Lstat(path); err != nil {
				add(&p.Dirs, canonicalizeAncestor(path))
			}
		}
	}
	// Seatbelt protects every .git in them by name; bubblewrap only those it is told of.
	if runtime.GOOS != "darwin" {
		for _, root := range p.NoGit {
			for _, dotGit := range nestedGitPaths(root) {
				spell = append(spell, dotGit)
				for _, path := range gitMetadataRoots(dotGit) {
					add(&p.Git, path)
				}
			}
		}
	}

	// The state directory is handled whole: its sockets hidden, nothing in it writable.
	configRoots := userConfigRoots(ws)
	for _, root := range slices.Concat(configRoots, userSettingsRoots(ws)) {
		if !underRoot(root, p.StateDir) {
			add(&p.Locked, root)
		}
	}
	spell = slices.Concat(spell, []string{state}, userSettingsPaths(), userConfigPaths())
	for _, root := range configRoots {
		add(&p.Dirs, root)
	}
	for _, name := range []string{gitSwitchOffDir, "code-tool-output", "plans"} {
		add(&p.StateReadable, filepath.Join(p.StateDir, name))
	}
	// pw code's own worktrees, a session's and an isolated subagent's, are in its state directory; the rest of it stays locked whatever the workspace.
	if dir := pwWorktreesDir(ws); dir != "" {
		add(&p.Unlocked, ws)
		// git reads the checkout from its root, above a workspace in one of its folders.
		if root := filepath.Dir(dotGitAbove(ws)); root != ws && underRoot(root, dir) {
			add(&p.StateReadable, root)
		}
	}

	for _, root := range workspaceConfigRoots(ws) {
		add(&p.Protected, root)
	}
	add(&p.Protected, canonicalizeAncestor(filepath.Join(ws, ".aws")))
	for _, dir := range []string{spelled, ws} {
		for _, name := range []string{".git", ".agents", ".mcp.json", ".aws"} {
			spell = append(spell, filepath.Join(dir, name))
		}
		spell = append(spell, settings.WorkspaceSkillRoots(dir)...)
		spell = append(spell, settings.ProjectSettingsPath(dir, "settings.local.json"))
	}
	// Only as spelled: a .agents or worktrees the command made a link would carve whatever it leads to, such as ~/.config/pw, out of the rules above.
	if worktrees := filepath.Join(ws, ".agents", "worktrees"); slices.Contains(protectedConfigExempt(ws), worktrees) {
		add(&p.Unprotected, worktrees)
	}

	// PW_CREDENTIALS_DIR can move the sign-in out of the configuration locked above.
	if cred, err := paths.CredentialsFile(); err == nil {
		spell = append(spell, cred)
		for _, root := range rootsAroundWorkspace(ws, []string{filepath.Dir(cred)}) {
			if !underRoot(root, p.StateDir) {
				add(&p.Locked, root)
				add(&p.Dirs, root)
			}
		}
	}
	for _, path := range spell {
		for _, link := range symlinksAlong(path) {
			add(&p.Links, link)
		}
	}
	return p, nil
}

// pwWorktreesDir is the folder of pw code's own worktrees in its state directory holding ws, resolved, or "".
func pwWorktreesDir(ws string) string {
	sessions, err := sessionWorktreesDir()
	if err != nil {
		return ""
	}
	subagents, err := paths.StatePath(subagentWorktreesDir)
	if err != nil {
		return ""
	}
	for _, dir := range []string{canonicalizeAncestor(sessions), canonicalizeAncestor(subagents)} {
		if underRoot(ws, dir) {
			return dir
		}
	}
	return ""
}

// symlinksAlong are path and the folders above it that are symlinks, each where the kernel finds it, in its folder's resolved path, as the sandbox matches paths.
func symlinksAlong(path string) []string {
	var links []string
	for p := filepath.Clean(path); filepath.Dir(p) != p; p = filepath.Dir(p) {
		if info, err := os.Lstat(p); err == nil && info.Mode()&os.ModeSymlink != 0 {
			links = append(links, filepath.Join(canonicalizePath(filepath.Dir(p)), filepath.Base(p)))
		}
	}
	return links
}

// writableGitSearch is a folder in writable that PATH searches for git up to the git it finds, or "", where pw pinned no git of its own: a git a sandboxed command put there would run outside the sandbox the next time pw reads a repository.
func writableGitSearch(writable []string) string {
	for _, dir := range filepath.SplitList(env.Path()) {
		// exec refuses a git found through a relative folder.
		if !filepath.IsAbs(dir) {
			continue
		}
		git := filepath.Join(dir, "git")
		if underAnyRoot(filepath.Clean(dir), writable) || underAnyRoot(canonicalizeAncestor(git), writable) || slices.ContainsFunc(symlinksAlong(git), func(link string) bool { return underAnyRoot(link, writable) }) {
			return dir
		}
		if info, err := os.Stat(git); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return ""
		}
	}
	return ""
}

// gitScanDepth and gitScanFolders bound the search for other repositories in a folder a sandboxed command can write, as Claude Code's sandbox bounds its own.
const (
	gitScanDepth   = 3
	gitScanFolders = 2000
)

// nestedGitPaths are the .git found in root down to gitScanDepth folders below it, skipping hidden folders and node_modules: other clones, whose hooks the user's own git would run.
func nestedGitPaths(root string) []string {
	var found []string
	folders := 0
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if path == root {
			return err
		}
		if err != nil {
			// A folder it can't read is skipped, not the rest of the search.
			return fs.SkipDir
		}
		if d.Name() == ".git" {
			found = append(found, path)
			return skipDir(d)
		}
		if !d.IsDir() {
			return nil
		}
		folders++
		depth := strings.Count(path[len(root):], string(filepath.Separator))
		if folders > gitScanFolders {
			return fs.SkipAll
		}
		if depth > gitScanDepth || strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" {
			return fs.SkipDir
		}
		return nil
	})
	return found
}

// skipDir skips d if it is a folder; a file it can't skip.
func skipDir(d fs.DirEntry) error {
	if d.IsDir() {
		return fs.SkipDir
	}
	return nil
}

// repositoryGitPaths are the git state of the repository holding dir, as spelled, as far as a command in dir could write it: its .git and the git directories it names, the .git of the repository's linked worktrees, and of the submodules under dir, theirs included.
func repositoryGitPaths(ctx context.Context, dir string) []string {
	var out []string
	add := func(path string) {
		if _, err := os.Lstat(path); err == nil && !slices.Contains(out, path) {
			out = append(out, path)
		}
	}
	dotGit := dotGitAbove(dir)
	if dotGit == "" {
		return nil
	}
	add(dotGit)
	roots := gitMetadataRoots(dotGit)
	for _, root := range roots {
		add(root)
	}
	// The common git directory is the last root; it records each linked worktree's .git in worktrees/<name>/gitdir, relative to that folder under worktree.useRelativePaths.
	records, _ := filepath.Glob(filepath.Join(roots[len(roots)-1], "worktrees", "*", "gitdir"))
	for _, record := range records {
		if data, err := os.ReadFile(record); err == nil {
			add(absPath(filepath.Dir(record), strings.TrimSpace(string(data))))
		}
	}
	// git status enters a submodule and runs what its config names, so a .git written there would run a program.
	for pending := []string{dir}; len(pending) > 0; pending = pending[1:] {
		listing, err := runGitCmd(ctx, pending[0], "ls-files", "--stage", "-z")
		if err != nil {
			continue
		}
		for entry := range strings.SplitSeq(listing, "\x00") {
			meta, path, ok := strings.Cut(entry, "\t")
			if !ok || !strings.HasPrefix(meta, "160000 ") {
				continue
			}
			sub := filepath.Join(pending[0], path)
			if _, err := os.Lstat(filepath.Join(sub, ".git")); err == nil {
				add(filepath.Join(sub, ".git"))
				pending = append(pending, sub)
			} else if !slices.Contains(out, sub) {
				// git status enters a submodule that isn't checked out as soon as a .git appears in it, its folder missing or not.
				out = append(out, sub)
			}
		}
	}
	return out
}

// shellSandbox is the OS sandbox a shell command pw code runs for the agent is confined in. err is why it couldn't be built, and the command then doesn't run.
type shellSandbox struct {
	policy              ossandbox.Policy
	method              ossandbox.Method
	err                 error
	ownerAllowsApproval bool
}

// shellSandboxAvailable is how this machine confines a command, or why it can't; tests stand in for a machine that can't.
var shellSandboxAvailable = ossandbox.Available

func sandboxEnabledFor(s settings.CodeSettings, mode permissions.Mode) bool {
	return mode != permissions.ModeBypass && s.SandboxEnabled(mode == permissions.ModeAuto)
}

// shellSandboxFor selects once: approval and execution must use the same sandbox.
func shellSandboxFor(ctx context.Context, workspace string, writable []string, mode permissions.Mode, leave bool) (sb *shellSandbox, unsandboxed string) {
	if leave || mode == permissions.ModeBypass {
		return nil, ""
	}
	s := LoadSettings(workspace)
	if !sandboxEnabledFor(s, mode) {
		return nil, ""
	}
	method, err := shellSandboxAvailable(ctx)
	if err != nil {
		// Only a sandbox the user or workspace asked for is worth a note on every command; auto's default just runs as before.
		if !s.SandboxEnabled(false) {
			return nil, ""
		}
		return nil, err.Error()
	}
	// A failure constructing the policy refuses the command rather than retrying outside.
	p, err := shellSandboxPolicy(ctx, workspace, writable, s.SandboxLocalhost())
	return &shellSandbox{policy: p, method: method, err: err, ownerAllowsApproval: s.SandboxAllowsApproval(mode == permissions.ModeAuto)}, ""
}

func (sb *shellSandbox) allowsApproval() bool {
	return sb != nil && sb.err == nil && sb.ownerAllowsApproval && sb.policy.AllowsApproval(sb.method)
}

// environ is env with what the sandbox gives a command under it, env winning.
func (sb *shellSandbox) environ(env map[string]string) map[string]string {
	if sb == nil {
		return env
	}
	out := sb.policy.Environ(sb.method)
	maps.Copy(out, env)
	return out
}

// shellProcess is the process running shell -c command in dir, under sb when it is set, and the sandboxed command, which the caller closes once it started.
func shellProcess(ctx context.Context, sb *shellSandbox, dir, shell, command string) (*exec.Cmd, ossandbox.Command, error) {
	if sb == nil {
		return exec.CommandContext(ctx, shell, "-c", command), ossandbox.Command{}, nil
	}
	if sb.err != nil {
		return nil, ossandbox.Command{}, fmt.Errorf("couldn't sandbox the command: %w", sb.err)
	}
	c, err := ossandbox.Wrap(ctx, sb.policy, shell, command, dir)
	if err != nil {
		return nil, ossandbox.Command{}, fmt.Errorf("couldn't sandbox the command: %w", err)
	}
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
	cmd.ExtraFiles = c.Files
	return cmd, c, nil
}

// unsandboxedNote tells the model, and the user reading along, that a command ran outside the sandbox the setting asked for.
func unsandboxedNote(reason string) string {
	if reason == "" {
		return ""
	}
	return "\n(This command ran outside the sandbox: " + reason + ")"
}
