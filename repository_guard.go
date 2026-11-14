package code

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

// unprotectedRepositoryReason confirms a git call that would use a repository outside any .git directory, whose config could name a program to run that no review saw written.
const unprotectedRepositoryReason = "runs git on a repository whose config pw code doesn't protect"

// gitCall is where a git call looks for its repository, beyond the directories the command runs from, and what it runs there.
type gitCall struct {
	// dir is where -C moves it, "" when it stays.
	dir string
	// gitDir is the repository --git-dir or a GIT_DIR the command sets points it at, "" when git looks for one.
	gitDir string
	// commonDir is where a GIT_COMMON_DIR the command sets points git for its config, "" when it doesn't.
	commonDir string
	// unknown is set when a wrapper moves it or fills in its arguments as it runs.
	unknown bool
	// computed is set when a word after git is only known as it runs.
	computed bool
	// cwd is where git starts looking for its repository: the last -C, or where the command runs it.
	cwd string
	// config are the settings -c, --config-env or GIT_TEMPLATE_DIR give it, as key=value.
	config []string
	// workTree is where --work-tree or a GIT_WORK_TREE the command sets puts its working tree, "" when neither does.
	workTree string
	// indexFile is a GIT_INDEX_FILE the command sets, as given: git reads a relative one from the working tree's root.
	indexFile string
	// sub is its subcommand, "" for none, and args what follows it.
	sub  string
	args []string
}

func gitCallFrom(args []string, pwd string) gitCall {
	var call gitCall
	dir, gitDir, workTree := pwd, "", ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			call.sub, call.args = arg, args[i+1:]
			break
		}
		name, value, inline := strings.Cut(arg, "=")
		if !inline {
			if !permissions.GitGlobalFlagTakesValue(arg) {
				continue
			}
			if i++; i == len(args) {
				break
			}
			value = args[i]
		}
		switch name {
		case "-C":
			dir = absPath(dir, value)
			call.dir = dir
		case "--git-dir":
			gitDir = value
		case "--work-tree":
			workTree = value
		case "-c", "--config-env":
			call.config = append(call.config, value)
		}
	}
	call.cwd = dir
	// git moves for every -C before it reads --git-dir or --work-tree, so a relative one is read from the last.
	if gitDir != "" {
		call.gitDir = absPath(dir, gitDir)
	}
	if workTree != "" {
		call.workTree = absPath(dir, workTree)
	}
	return call
}

// movesOrFills reports a wrapper word that runs git elsewhere or with arguments only known as it runs: env -C, sudo -D, xargs.
func movesOrFills(word string) bool {
	return filepath.Base(word) == "xargs" || word == "-C" || word == "-D" || strings.HasPrefix(word, "--chdir")
}

var gitWord = regexp.MustCompile(`(^|[^A-Za-z0-9_.-])git([^A-Za-z0-9_.-]|$)`)

// unprotectedRepositoryUse is unprotectedRepository except in a local bypass, the user's own standing yes, as the configuration guard is.
func unprotectedRepositoryUse(engine *permissions.Engine, command string, env map[string]string, workspace, workdir string) string {
	if engine.Mode() == permissions.ModeBypass && !engine.RemoteTurn() {
		return ""
	}
	return unprotectedRepository(command, env, workspace, workdir)
}

// unprotectedRepository says why a git call in command, run with these environment overrides, could run what a repository's config names without review: the repository it finds or is pointed at lies outside any .git directory and isn't the workspace's own, so pw code never confirmed a write to its config. "" when every git call uses one pw code protects.
func unprotectedRepository(command string, env map[string]string, workspace, workdir string) string {
	read := shellPaths(command, workdir, env)
	// A command name only known as it runs could be git too; only a command whose text says git is asked about.
	if read.opaque != "" && (len(read.gitCalls) > 0 || gitWord.MatchString(command)) {
		return fmt.Sprintf("%s: pw code can't tell which repository it uses, as %s", unprotectedRepositoryReason, read.opaque)
	}
	if len(read.gitCalls) == 0 {
		return ""
	}
	if read.unknownDir || slices.ContainsFunc(read.gitCalls, func(c gitCall) bool { return c.unknown }) {
		return unprotectedRepositoryReason + ": it runs from a directory pw code can't read before it runs"
	}
	// Only the workspace's own git directories: the .aws beside them holds files a checkout brings.
	trusted := workspaceGitRoots(workspace)
	unprotected := func(path string) (string, bool) {
		dir := canonicalizeAncestor(path)
		return dir, !inGitDir(dir) && !underAnyRoot(dir, trusted)
	}
	// repos are the protected repositories git may use, whose config and hooks are read below.
	var repos []repository
	// A subshell or popd can take git back to any directory the command passed through, so each is checked.
	starts := slices.Clone(read.dirs)
	for _, call := range read.gitCalls {
		if dir := notYetMade(call); dir != "" {
			return fmt.Sprintf("%s: it runs git in %s, which doesn't exist until the command runs", unprotectedRepositoryReason, dir)
		}
		if call.commonDir != "" {
			dir, bad := unprotected(call.commonDir)
			if bad {
				return fmt.Sprintf("%s: it points git's common directory, which holds its config, at %s, outside any .git directory", unprotectedRepositoryReason, dir)
			}
			repos = append(repos, repository{gitDir: dir})
		}
		if call.gitDir != "" {
			dir, bad := unprotected(call.gitDir)
			if bad {
				return fmt.Sprintf("%s: it points git at %s, outside any .git directory", unprotectedRepositoryReason, dir)
			}
			// Pointed at a repository and given no working tree, git takes the directory it runs in for one.
			repos = append(repos, repository{gitDir: dir, workTree: cmp.Or(call.workTree, call.cwd)})
			continue
		}
		if call.dir != "" {
			starts = append(starts, call.dir)
		}
	}
	for _, start := range starts {
		found, problem := discoveredRepository(start, trusted)
		if problem != "" {
			return unprotectedRepositoryReason + ": " + problem
		}
		if found.gitDir != "" {
			repos = append(repos, found)
		}
	}
	// The workspace's own repository is the user's; another's config and hooks may have come with files no review read, such as an archive's.
	use := gitHookUse(read.gitCalls)
	var set commandGit
	for _, call := range read.gitCalls {
		if call.indexFile != "" {
			set.indexFiles = append(set.indexFiles, call.indexFile)
		}
		if call.workTree != "" {
			set.workTrees = append(set.workTrees, call.workTree)
		}
	}
	for _, repo := range repos {
		if underAnyRoot(repo.gitDir, trusted) {
			continue
		}
		if what := programmedRepository(repo, use, set); what != "" {
			return programmedRepositoryReason + ": " + what
		}
	}
	return ""
}

// notYetMade is where a git call looks for its repository when nothing is there yet, so an earlier part of the command, such as tar xf, makes it after pw code has read it; "" when it exists or the call makes the repository itself.
func notYetMade(call gitCall) string {
	if call.sub == "" || call.sub == "init" || call.sub == "clone" {
		return ""
	}
	dirs := []string{call.commonDir, call.gitDir}
	if call.gitDir == "" {
		dirs = append(dirs, call.cwd)
	}
	for _, dir := range dirs {
		if _, err := os.Stat(dir); dir != "" && err != nil {
			return dir
		}
	}
	return ""
}

// repository is a git directory git would use, with the root of its working tree when known.
type repository struct {
	gitDir, workTree string
}

// discoveredRepository looks up from start as git does for its repository, and returns the one it finds or says what makes it unprotected: a .git file or link that leads outside any .git directory, or a folder shaped like a bare repository. The zero repository when there is none.
func discoveredRepository(start string, trusted []string) (found repository, problem string) {
	for dir := canonicalizeAncestor(start); ; dir = filepath.Dir(dir) {
		dotGit := filepath.Join(dir, ".git")
		if info, err := os.Lstat(dotGit); err == nil {
			switch {
			case info.IsDir():
				// git passes over a .git folder that holds no repository.
				if gitDirectory(dotGit) {
					return repository{gitDir: dotGit, workTree: dir}, ""
				}
			case info.Mode()&os.ModeSymlink != 0 || info.Mode().IsRegular():
				target, ok := gitLinkTarget(dotGit)
				if !ok {
					return repository{}, ""
				}
				if inGitDir(target) || underAnyRoot(target, trusted) {
					return repository{gitDir: target, workTree: dir}, ""
				}
				return repository{}, fmt.Sprintf("%s leads to %s, outside any .git directory", dotGit, target)
			}
		}
		if gitDirectory(dir) && !inGitDir(dir) && !underAnyRoot(dir, trusted) {
			return repository{}, dir + " is shaped like a bare repository"
		}
		if filepath.Dir(dir) == dir {
			return repository{}, ""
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
	return canonicalizeAncestor(target), true
}

// objectName is a HEAD git reads as a commit: an object name at its start, whatever follows, in either case and either hash.
var objectName = regexp.MustCompile(`^[0-9a-fA-F]{40}`)

// gitDirectory reports a folder git would take for a repository, as its is_git_directory does: a HEAD naming a branch or a commit, and objects and refs in the folder or in the common directory its commondir file names. git only needs objects and refs to be reachable, so any entry by those names counts, wider than git when one isn't executable.
func gitDirectory(dir string) bool {
	if !validHead(filepath.Join(dir, "HEAD")) {
		return false
	}
	common := gitCommonDir(dir)
	for _, sub := range []string{"objects", "refs"} {
		if _, err := os.Stat(filepath.Join(common, sub)); err != nil {
			return false
		}
	}
	return true
}

// gitCommonDir is the folder holding a git directory's objects, refs, config and hooks: the one its commondir file names, or itself.
func gitCommonDir(dir string) string {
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
	data, ok := readBytesCapped(path, limit)
	return string(data), ok
}

// readBytesCapped is readFileCapped without copying the bytes into a string.
func readBytesCapped(path string, limit int64) ([]byte, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit))
	return data, err == nil
}
