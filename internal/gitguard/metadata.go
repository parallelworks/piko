package gitguard

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitrepo"
)

// InGitDir reports a path with a .git component, the metadata of any repository, nested or not: git runs its hooks and the programs its config names later without review.
func InGitDir(path string) bool {
	for c := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		if runtime.GOOS == "windows" {
			// NTFS reads .git::$INDEX_ALLOCATION as .git.
			c, _, _ = strings.Cut(c, ":")
		}
		// Windows drops trailing dots and spaces, and a case-insensitive filesystem makes .GIT the same folder.
		if strings.EqualFold(strings.TrimRight(c, ". "), ".git") {
			return true
		}
	}
	return false
}

// WorkspaceGitRoots are the git directories of the repository the workspace is in, from the nearest .git above it.
func WorkspaceGitRoots(workspace string) []string {
	if dotGit := DotGitAbove(workspace); dotGit != "" {
		return MetadataRoots(dotGit)
	}
	return nil
}

// DotGitAbove is the .git of the repository holding dir, under dir's resolved path, or "".
func DotGitAbove(dir string) string {
	for dir = fspath.Canonicalize(dir); ; dir = filepath.Dir(dir) {
		dotGit := filepath.Join(dir, ".git")
		if _, err := os.Lstat(dotGit); err == nil {
			return dotGit
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
}

// MetadataRoots are .git and, when it is a file as in a linked worktree, the git directory it names and the common one holding the hooks and config. A path that not every program reads as git does gives each of its readings, git's last.
func MetadataRoots(dotGit string) []string {
	roots := []string{fspath.CanonicalizeAncestor(dotGit)}
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return roots
	}
	for _, gitDir := range gitrepo.LinkPaths(string(data)) {
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(filepath.Dir(dotGit), gitDir)
		}
		roots = append(roots, fspath.CanonicalizeAncestor(gitDir))
		if common, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
			for _, commonDir := range gitrepo.NamedPaths(string(common)) {
				if !filepath.IsAbs(commonDir) {
					commonDir = filepath.Join(gitDir, commonDir)
				}
				roots = append(roots, fspath.CanonicalizeAncestor(commonDir))
			}
		}
	}
	return roots
}
