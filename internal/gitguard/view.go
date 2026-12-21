package gitguard

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitindex"
	"github.com/parallelworks/piko/owngit"
)

// ErrNotWorktree is NewView's error for a directory in no Git worktree.
var ErrNotWorktree = errors.New("not a Git worktree")

// View is a read-only view of a Git worktree: git run through it reads the worktree's files and a private copy of its metadata, never the repository's live config.
type View struct {
	root, private, git, excludeState string
	env, settings                    []string
}

// NewView opens a view of the worktree holding dir, which the caller closes; ErrNotWorktree when dir is in none.
// Only metadata probes see the original config. In particular, never enumerate filter names and then run against live config.
func NewView(ctx context.Context, dir string) (*View, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	v := &View{git: owngit.Path(), root: dir}
	if !filepath.IsAbs(v.git) {
		return nil, errors.New("no pinned Git executable for the read-only view")
	}
	for key, value := range env.Present([]string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_SHALLOW_FILE"}) {
		if value != "" {
			return nil, fmt.Errorf("read-only Git view does not support %s", key)
		}
	}
	v.env = env.Merge(env.Child(), func(name string) bool {
		return strings.HasPrefix(name, "GIT_") && !strings.HasPrefix(name, "GIT_CONFIG_")
	}, map[string]string{"LC_ALL": "C", "GIT_NO_LAZY_FETCH": "1", "GIT_ALLOW_PROTOCOL": "", "GIT_TERMINAL_PROMPT": "0"})
	version, err := v.Run(ctx, "--version")
	if err != nil {
		return nil, err
	}
	if !gitViewSupportsVersion(version) {
		return nil, errors.New("read-only Git view requires Git 2.38 or newer")
	}
	layout, err := v.Run(ctx, "rev-parse", "--path-format=absolute", "--show-toplevel", "--absolute-git-dir", "--git-common-dir", "--show-object-format")
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			why := string(exit.Stderr)
			if exit.ExitCode() == 128 && (strings.HasPrefix(why, "fatal: not a git repository (") || strings.HasPrefix(why, "fatal: cannot use bare repository '") || why == "fatal: this operation must be run in a work tree\n") {
				return nil, ErrNotWorktree
			}
		}
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(layout, "\n"), "\n")
	if len(fields) != 4 || !filepath.IsAbs(fields[0]) || !filepath.IsAbs(fields[1]) || !filepath.IsAbs(fields[2]) || (fields[3] != "sha1" && fields[3] != "sha256") {
		return nil, errors.New("unsupported Git repository layout")
	}
	v.root = filepath.Clean(fields[0])
	// core.worktree must not redirect a display of this checkout to some other directory. Compared as files: on macOS the workspace may be spelled in another case than the one Git reports.
	if dot := DotGitAbove(dir); dot == "" || !sameDirectory(filepath.Dir(dot), v.root) {
		return nil, errors.New("unsupported redirected Git worktree")
	}
	gitDir, common, format := fields[1], fields[2], fields[3]
	settings, err := v.comparisonSettings(ctx)
	if err != nil {
		return nil, err
	}
	head, packed, err := v.headFiles(ctx, format, gitDir == common)
	if err != nil {
		return nil, err
	}
	// pw's sandbox can write the system temp directory, even in another session.
	state, err := appdirs.StateDir()
	if err != nil {
		return nil, err
	}
	if state = fspath.Canonicalize(state); fspath.UnderRoot(state, v.root) {
		rel, err := filepath.Rel(v.root, state)
		if err != nil || rel == "." {
			return nil, errors.New("cannot display pw's own state directory as a Git worktree")
		}
		// A dotfiles worktree can contain pw state, including concurrent views. Never enumerate it for display.
		v.excludeState = ":(top,literal,exclude)" + filepath.ToSlash(rel)
	}
	private, err := appdirs.MkdirStateTemp("code-git-view", "")
	if err != nil {
		return nil, err
	}
	v.private, v.settings = private, settings
	if err := v.populate(gitDir, common, format, head, packed); err != nil {
		v.Close()
		return nil, err
	}
	v.env = env.Merge(v.env, func(name string) bool { return strings.HasPrefix(name, "GIT_CONFIG_") }, map[string]string{
		"GIT_DIR": private, "GIT_WORK_TREE": v.root, "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
	})
	return v, nil
}

// Only pass fixed, comparison-only keys to the private Git. Values stay single argv elements, not config-file text.
var gitViewCoreKeys = []string{"attributesfile", "autocrlf", "eol", "excludesfile", "filemode", "ignorecase", "precomposeunicode", "sparsecheckout", "sparsecheckoutcone", "symlinks"}

func (v *View) comparisonSettings(ctx context.Context) ([]string, error) {
	pattern := `^core\.(` + strings.Join(gitViewCoreKeys, "|") + `)$`
	out, err := v.Run(ctx, "config", "--includes", "--null", "--get-regexp", pattern)
	if gitViewExit(err, 1) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var settings []string
	for entry := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
		key, value, hasValue := strings.Cut(entry, "\n")
		sub, ok := strings.CutPrefix(key, "core.")
		if !ok || !slices.Contains(gitViewCoreKeys, sub) {
			return nil, errors.New("invalid comparison setting in Git config")
		}
		if hasValue {
			key += "=" + value
		}
		settings = append(settings, "-c", key)
	}
	return settings, nil
}

func sameDirectory(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

func gitViewSupportsVersion(version string) bool {
	// safe.bareRepository needs 2.38; GIT_CONFIG_GLOBAL needs 2.32.
	var major, minor int
	_, err := fmt.Sscanf(version, "git version %d.%d", &major, &minor)
	return err == nil && (major > 2 || major == 2 && minor >= 38)
}

func (v *View) headFiles(ctx context.Context, format string, main bool) (head, packed string, err error) {
	// Porcelain uses full OIDs from the ref store, without looking up, peeling, or abbreviating an object.
	out, err := v.Run(ctx, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", "", err
	}
	for i, record := range strings.Split(strings.TrimSuffix(out, "\x00\x00"), "\x00\x00") {
		fields := strings.Split(record, "\x00")
		if main && i != 0 || !main && fields[0] != "worktree "+v.root {
			continue
		}
		if len(fields) < 3 {
			break
		}
		oid, ok := strings.CutPrefix(fields[1], "HEAD ")
		b, err := hex.DecodeString(oid)
		if !ok || err != nil || (format == "sha1" && len(b) != 20) || (format == "sha256" && len(b) != 32) {
			break
		}
		unborn := strings.Trim(oid, "0") == ""
		if fields[2] == "detached" && !unborn {
			return oid + "\n", "", nil
		}
		ref, ok := strings.CutPrefix(fields[2], "branch ")
		if !ok || !strings.HasPrefix(ref, "refs/heads/") || strings.ContainsAny(ref, "\r\n ") {
			break
		}
		head = "ref: " + ref + "\n"
		if unborn {
			return head, "", nil
		}
		// A packed record avoids using a repository-controlled refname as a path to write.
		return head, oid + " " + ref + "\n", nil
	}
	return "", "", errors.New("cannot identify Git worktree HEAD")
}

func (v *View) populate(gitDir, common, format, head, packed string) error {
	for _, dir := range []string{"objects/info", "refs", "info"} {
		if err := os.MkdirAll(filepath.Join(v.private, dir), 0o700); err != nil {
			return err
		}
	}
	files := map[string]string{"HEAD": head, "objects/info/alternates": filepath.Join(common, "objects") + "\n"}
	if format == "sha256" {
		files["config"] = "[core]\nrepositoryFormatVersion = 1\n[extensions]\nobjectFormat = sha256\n"
	}
	if packed != "" {
		files["packed-refs"] = packed
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(v.private, name), []byte(data), 0o600); err != nil {
			return err
		}
	}
	for _, src := range []struct{ dir, name string }{
		{gitDir, "index"}, {gitDir, "info/sparse-checkout"}, {common, "info/exclude"}, {common, "info/attributes"}, {common, "shallow"},
	} {
		if err := copyGitViewFile(filepath.Join(src.dir, src.name), filepath.Join(v.private, src.name)); err != nil {
			return err
		}
	}
	// Read the link from the snapshot: Git would freshen the original shared index if asked for its path.
	hashLen := 20
	if format == "sha256" {
		hashLen = 32
	}
	if shared, ok := gitindex.SharedIndex(filepath.Join(v.private, "index"), hashLen); ok && shared != "" {
		name := "sharedindex." + shared
		return copyGitViewFile(filepath.Join(gitDir, name), filepath.Join(v.private, name))
	}
	return nil
}

func copyGitViewFile(src, dst string) error {
	f, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	// No size cap: the copy streams, and Git itself reads an index of any size.
	if !st.Mode().IsRegular() {
		return errors.New("unsupported Git metadata file")
	}
	dest, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(dest, io.LimitReader(f, st.Size()+1))
	closeErr := dest.Close()
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if n != st.Size() {
		return errors.New("Git metadata changed while being read")
	}
	// Preserve nanosecond precision: Git compares the index mtime to each entry to detect racily clean files.
	return os.Chtimes(dst, st.ModTime(), st.ModTime())
}

// Close removes the view's private copy of the repository's metadata.
func (v *View) Close() { _ = os.RemoveAll(v.private) }

// Root is the top of the worktree the view shows, where its git commands run.
func (v *View) Root() string { return v.root }

// Command is git with these arguments, run in Root against the view's private metadata; status, diff and ls-files leave out pw's state directory when the worktree holds it.
func (v *View) Command(ctx context.Context, args ...string) *exec.Cmd {
	// Older Git ignores GIT_NO_LAZY_FETCH. No probe traverses objects, the view has no promisor remote, and GIT_ALLOW_PROTOCOL permits no transports.
	options := []string{"--no-pager", "--no-optional-locks", "--no-replace-objects"}
	options = append(options, v.settings...)
	if len(args) > 0 {
		switch args[0] {
		case "status":
			args = slices.Concat([]string{"status", "--ignore-submodules=dirty"}, args[1:])
		case "diff":
			args = slices.Concat([]string{"diff", "--no-ext-diff", "--no-textconv", "--submodule=short", "--ignore-submodules=dirty"}, args[1:])
		}
		if v.excludeState != "" && (args[0] == "diff" || args[0] == "status" || args[0] == "ls-files") {
			if !slices.Contains(args, "--") {
				args = append(args, "--")
			}
			args = append(args, v.excludeState)
		}
	}
	cmd := exec.CommandContext(ctx, v.git, owngit.ReadArgs(append(options, args...)...)...)
	cmd.Dir, cmd.Env = v.root, v.env
	return cmd
}

// Run runs Command and returns its standard output; when git exits non-zero, the error is its *exec.ExitError.
func (v *View) Run(ctx context.Context, args ...string) (string, error) {
	out, err := v.Command(ctx, args...).Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func gitViewExit(err error, n int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == n
}
