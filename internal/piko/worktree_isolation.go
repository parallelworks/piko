package piko

import (
	"fmt"
	"slices"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/shellscan"
)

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
