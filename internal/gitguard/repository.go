// Package gitguard checks what git could run in a command without review: a program a repository's config, hooks or submodules name, git config a command writes that names one, and the git config that switches nested repositories' programs off in the agent's shell. It also holds the baseline of what the workspace's own repository names, so that anything it gains is asked about, and opens a read-only view of a Git worktree.
package gitguard

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/internal/shellscan"
)

// UnprotectedRepositoryReason confirms a git call that would use a repository outside any .git directory, whose config could name a program to run that no review saw written.
const UnprotectedRepositoryReason = "runs git on a repository whose config piko doesn't protect"

// UnprotectedRepositoryUse is UnprotectedRepository except in bypass, which a remote turn has only under a bypass ceiling, as the configuration guard is.
func UnprotectedRepositoryUse(engine *permissions.Engine, command string, overrides map[string]string, workspace, workdir string) string {
	if engine.TurnMode() == permissions.ModeBypass {
		return ""
	}
	return UnprotectedRepository(command, overrides, workspace, workdir)
}

// UnprotectedRepository says why a git call in command, run with these environment overrides, could run what a repository's config names without review: the repository it finds or is pointed at lies outside any .git directory and isn't the workspace's own, so piko never confirmed a write to its config. "" when every git call uses one piko protects.
func UnprotectedRepository(command string, overrides map[string]string, workspace, workdir string) string {
	read := shellscan.Read(command, workdir, overrides)
	// A command name only known as it runs could be git too; only a command whose text says git is asked about.
	if read.Opaque != "" && (len(read.GitCalls) > 0 || shellscan.MentionsGit(command)) {
		return fmt.Sprintf("%s: piko can't tell which repository it uses, as %s", UnprotectedRepositoryReason, read.Opaque)
	}
	if len(read.GitCalls) == 0 {
		return ""
	}
	if read.UnknownDir || slices.ContainsFunc(read.GitCalls, func(c shellscan.GitCall) bool { return c.Unknown }) {
		return UnprotectedRepositoryReason + ": it runs from a directory piko can't read before it runs"
	}
	// Only the workspace's own git directories: the .aws beside them holds files a checkout brings.
	trusted := WorkspaceGitRoots(workspace)
	unprotected := func(path string) (string, bool) {
		dir := fspath.CanonicalizeAncestor(path)
		return dir, !InGitDir(dir) && !fspath.UnderAnyRoot(dir, trusted)
	}
	// repos are the protected repositories git may use, whose config and hooks are read below.
	var repos []Repository
	// A subshell or popd can take git back to any directory the command passed through, so each is checked.
	starts := slices.Clone(read.Dirs)
	for _, call := range read.GitCalls {
		if dir := notYetMade(call); dir != "" {
			return fmt.Sprintf("%s: it runs git in %s, which doesn't exist until the command runs", UnprotectedRepositoryReason, dir)
		}
		for _, common := range call.CommonDirs {
			dir, bad := unprotected(common)
			if bad {
				return fmt.Sprintf("%s: it points git's common directory, which holds its config, at %s, outside any .git directory", UnprotectedRepositoryReason, dir)
			}
			repos = append(repos, Repository{GitDir: dir})
		}
		if call.GitDir != "" {
			dir, bad := unprotected(call.GitDir)
			if bad {
				return fmt.Sprintf("%s: it points git at %s, outside any .git directory", UnprotectedRepositoryReason, dir)
			}
			// Pointed at a repository and given no working tree, git takes the directory it runs in for one.
			repos = append(repos, Repository{GitDir: dir, WorkTree: cmp.Or(call.WorkTree, call.Cwd)})
			continue
		}
		if call.Dir != "" {
			starts = append(starts, call.Dir)
		}
	}
	for _, start := range starts {
		// The config of a .git folder git passes over is read too: the command can make git take it.
		passed, found, problem := discoveredRepositories(start, trusted)
		if problem != "" {
			return UnprotectedRepositoryReason + ": " + problem
		}
		repos = append(repos, passed...)
		if found.GitDir != "" {
			repos = append(repos, found)
		}
	}
	// The workspace's own repository is the user's; another's config and hooks may have come with files no review read, such as an archive's.
	use := gitHookUse(read.GitCalls)
	var set commandGit
	for _, call := range read.GitCalls {
		if call.IndexFile != "" {
			set.indexFiles = append(set.indexFiles, call.IndexFile)
		}
		if call.WorkTree != "" {
			set.workTrees = append(set.workTrees, call.WorkTree)
		}
	}
	for _, repo := range repos {
		if fspath.UnderAnyRoot(repo.GitDir, trusted) {
			continue
		}
		if what := programmedRepository(repo, use, set); what != "" {
			return ProgrammedRepositoryReason + ": " + what
		}
	}
	return ""
}

// notYetMade is where a git call looks for its repository when nothing is there yet, so an earlier part of the command, such as tar xf, makes it after piko has read it; "" when it exists or the call makes the repository itself.
func notYetMade(call shellscan.GitCall) string {
	if call.Sub == "" || call.Sub == "init" || call.Sub == "clone" {
		return ""
	}
	dirs := append(slices.Clone(call.CommonDirs), call.GitDir)
	if call.GitDir == "" {
		dirs = append(dirs, call.Cwd)
	}
	for _, dir := range dirs {
		if _, err := os.Stat(dir); dir != "" && err != nil {
			return dir
		}
	}
	return ""
}

// Repository is a git directory git would use, with the root of its working tree when known.
type Repository struct {
	GitDir, WorkTree string
}

// discoveredRepository looks up from start as git does for its repository, and returns the one it finds or says what makes it unprotected: a .git file or link that leads outside any .git directory, or a folder shaped like a bare repository. The zero repository when there is none.
func discoveredRepository(start string, trusted []string) (found Repository, problem string) {
	_, found, problem = discoveredRepositories(start, trusted)
	return found, problem
}

// discoveredRepositories is discoveredRepository with, nearest first, each .git folder on the way that is shaped like a repository but that git passes over: a command that makes its objects or refs searchable makes git take it.
func discoveredRepositories(start string, trusted []string) (passed []Repository, found Repository, problem string) {
	for dir := fspath.CanonicalizeAncestor(start); ; dir = filepath.Dir(dir) {
		dotGit := filepath.Join(dir, ".git")
		if info, err := os.Lstat(dotGit); err == nil {
			switch {
			case info.IsDir():
				// git passes over a .git folder it doesn't take for a repository, so the one it finds may lie further up.
				if gitrepo.IsGitDir(dotGit) {
					return passed, Repository{GitDir: dotGit, WorkTree: dir}, ""
				}
				if gitrepo.ShapedLikeGitDir(dotGit) {
					passed = append(passed, Repository{GitDir: dotGit, WorkTree: dir})
				}
			case info.Mode()&os.ModeSymlink != 0 || info.Mode().IsRegular():
				target, ok := gitrepo.LinkTarget(dotGit)
				if !ok {
					return passed, Repository{}, ""
				}
				if InGitDir(target) || fspath.UnderAnyRoot(target, trusted) {
					return passed, Repository{GitDir: target, WorkTree: dir}, ""
				}
				return passed, Repository{}, fmt.Sprintf("%s leads to %s, outside any .git directory", dotGit, target)
			}
		}
		if gitrepo.ShapedLikeGitDir(dir) && !InGitDir(dir) && !fspath.UnderAnyRoot(dir, trusted) {
			return passed, Repository{}, dir + " is shaped like a bare repository"
		}
		if filepath.Dir(dir) == dir {
			return passed, Repository{}, ""
		}
	}
}

// readFileCapped reads up to limit bytes of a regular file, following links; a FIFO is never opened, as reading one would block until a writer comes.
func readFileCapped(path string, limit int64) (string, bool) {
	data, ok := regularfile.ReadCapped(path, limit)
	return string(data), ok
}
