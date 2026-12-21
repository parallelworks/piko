// Package gitguard checks what git could run in a command without review: a program a repository's config, hooks or submodules name, git config a command writes that names one, and the git config that switches nested repositories' programs off in the agent's shell. It also opens a read-only view of a Git worktree.
package gitguard

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/internal/shellscan"
)

// UnprotectedRepositoryReason confirms a git call that would use a repository outside any .git directory, whose config could name a program to run that no review saw written.
const UnprotectedRepositoryReason = "runs git on a repository whose config piko doesn't protect"

var gitWord = regexp.MustCompile(`(^|[^A-Za-z0-9_.-])git([^A-Za-z0-9_.-]|$)`)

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
	if read.Opaque != "" && (len(read.GitCalls) > 0 || gitWord.MatchString(command)) {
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
		if call.CommonDir != "" {
			dir, bad := unprotected(call.CommonDir)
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
		found, problem := DiscoveredRepository(start, trusted)
		if problem != "" {
			return UnprotectedRepositoryReason + ": " + problem
		}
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
	dirs := []string{call.CommonDir, call.GitDir}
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

// DiscoveredRepository looks up from start as git does for its repository, and returns the one it finds or says what makes it unprotected: a .git file or link that leads outside any .git directory, or a folder shaped like a bare repository. The zero repository when there is none.
func DiscoveredRepository(start string, trusted []string) (found Repository, problem string) {
	for dir := fspath.CanonicalizeAncestor(start); ; dir = filepath.Dir(dir) {
		dotGit := filepath.Join(dir, ".git")
		if info, err := os.Lstat(dotGit); err == nil {
			switch {
			case info.IsDir():
				// git passes over a .git folder that holds no repository.
				if gitDirectory(dotGit) {
					return Repository{GitDir: dotGit, WorkTree: dir}, ""
				}
			case info.Mode()&os.ModeSymlink != 0 || info.Mode().IsRegular():
				target, ok := gitLinkTarget(dotGit)
				if !ok {
					return Repository{}, ""
				}
				if InGitDir(target) || fspath.UnderAnyRoot(target, trusted) {
					return Repository{GitDir: target, WorkTree: dir}, ""
				}
				return Repository{}, fmt.Sprintf("%s leads to %s, outside any .git directory", dotGit, target)
			}
		}
		if gitDirectory(dir) && !InGitDir(dir) && !fspath.UnderAnyRoot(dir, trusted) {
			return Repository{}, dir + " is shaped like a bare repository"
		}
		if filepath.Dir(dir) == dir {
			return Repository{}, ""
		}
	}
}

// gitLinkTarget is the git directory a .git link leads to, or a .git file names on its gitdir: line, canonicalized; false when git couldn't use it either.
func gitLinkTarget(dotGit string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(dotGit)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(resolved)
	switch {
	case err != nil:
		return "", false
	case info.IsDir():
		return resolved, true
	case !info.Mode().IsRegular():
		// Opening a FIFO would block until a writer comes.
		return "", false
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "", false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<16))
	if err != nil {
		return "", false
	}
	target, ok := strings.CutPrefix(string(data), "gitdir:")
	if !ok {
		return "", false
	}
	if target = strings.TrimSpace(target); !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(dotGit), target)
	}
	return fspath.CanonicalizeAncestor(target), true
}

// objectName is a HEAD git reads as a commit: an object name at its start, whatever follows, in either case and either hash.
var objectName = regexp.MustCompile(`^[0-9a-fA-F]{40}`)

// gitDirectory reports a folder git would take for a repository, as its is_git_directory does: a HEAD naming a branch or a commit, and objects and refs in the folder or in the common directory its commondir file names. git only needs objects and refs to be reachable, so any entry by those names counts, wider than git when one isn't executable.
func gitDirectory(dir string) bool {
	if !validHead(filepath.Join(dir, "HEAD")) {
		return false
	}
	common := CommonDir(dir)
	for _, sub := range []string{"objects", "refs"} {
		if _, err := os.Stat(filepath.Join(common, sub)); err != nil {
			return false
		}
	}
	return true
}

// CommonDir is the folder holding a git directory's objects, refs, config and hooks: the one its commondir file names, or itself.
func CommonDir(dir string) string {
	named, ok := readSmallFile(filepath.Join(dir, "commondir"))
	if named = strings.TrimRight(named, "\r\n"); !ok || named == "" {
		return dir
	}
	if !filepath.IsAbs(named) {
		named = filepath.Join(dir, named)
	}
	return named
}

// validHead reports a HEAD git accepts: a link into refs/, which it doesn't follow, or a file naming a branch after ref: or starting with an object name.
func validHead(head string) bool {
	info, err := os.Lstat(head)
	if err != nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(head)
		return err == nil && strings.HasPrefix(target, "refs/")
	}
	data, ok := readSmallFile(head)
	if !ok {
		return false
	}
	// git reads at most 255 bytes of it.
	data = data[:min(len(data), 255)]
	if ref, ok := strings.CutPrefix(data, "ref:"); ok && strings.HasPrefix(strings.TrimLeft(ref, " \t\n\v\f\r"), "refs/") {
		return true
	}
	return objectName.MatchString(data)
}

// readSmallFile reads up to 4 KiB of a regular file, following links; a FIFO is never opened, as reading one would block until a writer comes.
func readSmallFile(path string) (string, bool) {
	return readFileCapped(path, 4096)
}

// readFileCapped reads up to limit bytes of a regular file, as readSmallFile does.
func readFileCapped(path string, limit int64) (string, bool) {
	data, ok := regularfile.ReadCapped(path, limit)
	return string(data), ok
}
