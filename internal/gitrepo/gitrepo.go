// Package gitrepo reads folders as git does when it looks for a repository: which it takes for a git directory, where a .git file or link leads, where a git directory keeps its objects and config, which folder git takes for its working tree's root, and the settings a config file sets.
package gitrepo

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/regularfile"
)

// Found is a repository git may use when it looks for one: the folder it takes for its working tree's root, and its git directory, "" when the folder holds none.
type Found struct {
	Root, GitDir string
}

// Discover is where git may look for its repository from start, nearest first: each .git folder on the way that is shaped like a repository but that git passes over, since a command that makes its objects or refs searchable makes git take it, and then the repository git takes, whose root Root returns. common, when set, is an absolute GIT_COMMON_DIR, where git looks for a candidate's objects and refs in place of its own.
func Discover(start, common string) []Found {
	real := fspath.CanonicalizeAncestor(start)
	repository := func(dir string, ok func(string) bool) bool {
		if common == "" {
			return validHead(filepath.Join(dir, "HEAD")) && holdsObjects(CommonDir(dir), ok)
		}
		return validHead(filepath.Join(dir, "HEAD")) && holdsObjects(common, ok)
	}
	var out []Found
	for dir := real; ; dir = filepath.Dir(dir) {
		dotGit := filepath.Join(dir, ".git")
		if info, err := os.Stat(dotGit); err == nil {
			switch {
			case info.Mode().IsRegular():
				// git uses a .git file, or stops when it names no repository.
				target, _ := LinkTarget(dotGit)
				return append(out, Found{Root: dir, GitDir: target})
			case info.IsDir() && repository(dotGit, searchable):
				return append(out, Found{Root: dir, GitDir: dotGit})
			case info.IsDir() && repository(dotGit, exists):
				out = append(out, Found{Root: dir, GitDir: dotGit})
			}
		}
		if repository(dir, searchable) {
			return append(out, Found{Root: dir, GitDir: dir})
		}
		if repository(dir, exists) {
			out = append(out, Found{Root: dir, GitDir: dir})
		}
		if filepath.Dir(dir) == dir {
			return append(out, Found{Root: real})
		}
	}
}

// Root is the folder git takes for its working tree's root, and moves to, when it looks for its repository from start: the nearest folder at or above start's real path holding a .git file, or a .git folder git takes for a repository, or that is itself one; start's real path when none is. git walks the real path, after links, and passes over a .git folder it doesn't take for a repository, as IsGitDir reads it. common is as Discover reads it.
func Root(start, common string) string {
	found := Discover(start, common)
	return found[len(found)-1].Root
}

// IsGitDir reports a folder git takes for a repository, as its is_git_directory does: a HEAD naming a branch or a commit, and objects and refs it can search, in the folder or in the common directory its commondir file names.
func IsGitDir(dir string) bool {
	return validHead(filepath.Join(dir, "HEAD")) && holdsObjects(CommonDir(dir), searchable)
}

// ShapedLikeGitDir reports a folder that IsGitDir takes, or would once its objects or refs could be searched: any entry by those names counts.
func ShapedLikeGitDir(dir string) bool {
	return validHead(filepath.Join(dir, "HEAD")) && holdsObjects(CommonDir(dir), exists)
}

func holdsObjects(common string, ok func(path string) bool) bool {
	return ok(filepath.Join(common, "objects")) && ok(filepath.Join(common, "refs"))
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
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

// LinkTarget is the git directory a .git link leads to, or a .git file names on its gitdir: line, canonicalized; false when git couldn't use it either.
func LinkTarget(dotGit string) (string, bool) {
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
	data, ok := regularfile.ReadCapped(path, 4096)
	return string(data), ok
}
