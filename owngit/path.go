package owngit

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/env"
)

var pinned struct {
	sync.Mutex
	byPath map[string]string
}

// Path is the git pw runs for itself: the first on PATH, through an absolute folder, outside the folders a command piko sandboxes can write, where one could leave a git for pw to run unsandboxed. Those are the temp folders, both products' caches, a git work tree but the home folder's own and a Homebrew prefix's, a Python virtualenv and node_modules. It is found once for each PATH, through symlinks, and again once the git found is gone, as an upgrade removes Homebrew's old version; it is "git", for exec to look up, where none is found or on Windows.
func Path() string {
	if runtime.GOOS == "windows" {
		return "git"
	}
	search := env.Path()
	pinned.Lock()
	defer pinned.Unlock()
	if git, ok := pinned.byPath[search]; ok && (git == "git" || exists(git)) {
		return git
	}
	git := find(search, avoidedFolders())
	if pinned.byPath == nil {
		pinned.byPath = map[string]string{}
	}
	pinned.byPath[search] = git
	return git
}

// avoid are the folders whose every file a sandboxed command may write, resolved, and home, the one folder whose own git work tree, such as a repository of dotfiles, doesn't count.
type avoid struct {
	trees []string
	home  string
}

// avoidedFolders are the folders Path skips; tests stand in for them, as every folder a test makes is in the temp folder.
var avoidedFolders = avoided

func avoided() avoid {
	var a avoid
	for _, dir := range []string{os.TempDir(), "/tmp"} {
		a.trees = append(a.trees, resolved(dir))
	}
	if cache, err := appdirs.CachePath(); err == nil {
		a.trees = append(a.trees, resolved(cache))
	}
	if cache, err := appdirs.OtherCachePath(); err == nil {
		a.trees = append(a.trees, resolved(cache))
	}
	if home, err := os.UserHomeDir(); err == nil {
		a.home = resolved(home)
	}
	return a
}

func find(search string, a avoid) string {
	for _, dir := range filepath.SplitList(search) {
		// exec refuses a program found through a relative folder.
		if !filepath.IsAbs(dir) || a.writable(filepath.Clean(dir)) {
			continue
		}
		git, err := filepath.EvalSymlinks(filepath.Join(dir, "git"))
		if err != nil || a.writable(filepath.Dir(git)) {
			continue
		}
		if info, err := os.Stat(git); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return git
		}
	}
	return "git"
}

// writable reports dir lying where a sandboxed command may write: in one of the trees, or in a git work tree, virtualenv or node_modules, which a workspace holds.
func (a avoid) writable(dir string) bool {
	dir = resolved(dir)
	if slices.ContainsFunc(a.trees, func(tree string) bool { return within(dir, tree) }) {
		return true
	}
	for d := dir; ; d = filepath.Dir(d) {
		if filepath.Base(d) == "node_modules" || exists(filepath.Join(d, "pyvenv.cfg")) || workTree(d, a.home) {
			return true
		}
		if filepath.Dir(d) == d {
			return false
		}
	}
}

// workTree reports d holding a git work tree a workspace could be: not the home folder's own, such as a repository of dotfiles, nor a Homebrew prefix's, which on Apple silicon holds every program Homebrew installs.
func workTree(d, home string) bool {
	return d != home && exists(filepath.Join(d, ".git")) && !exists(filepath.Join(d, "bin", "brew"))
}

func resolved(path string) string {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}
	return filepath.Clean(path)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}
