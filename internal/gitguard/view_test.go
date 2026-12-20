package gitguard

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/fspath"
)

// setTestHome gives the test a home of its own, which holds the global git config the tests write and pw's state directory.
func setTestHome(t testing.TB) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir reads USERPROFILE on Windows
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	return home
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git unavailable: %v %s", err, out)
		}
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func openGitView(t *testing.T, dir string) *View {
	t.Helper()
	view, err := NewView(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(view.Close)
	return view
}

func TestGitViewReadsWorktreeWithoutLiveConfig(t *testing.T) {
	setTestHome(t)
	repo := fspath.Canonicalize(t.TempDir())
	gitInit(t, repo)
	writeTestFile(t, filepath.Join(repo, "tracked"), "committed\n")
	runGit(t, repo, "add", "tracked")
	runGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "tracked")
	root := filepath.Join(t.TempDir(), "linked")
	runGit(t, repo, "worktree", "add", "-qb", "feature/view", root)
	root = fspath.Canonicalize(root)
	global := filepath.Join(t.TempDir(), "global-ignore")
	writeTestFile(t, global, "*.local\n")
	runGit(t, root, "config", "--global", "core.excludesFile", global)
	writeTestFile(t, filepath.Join(repo, ".git", "info", "exclude"), "*.private\n")
	for _, name := range []string{"keep.local", "keep.private", "visible"} {
		writeTestFile(t, filepath.Join(root, name), name)
	}
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	index := runGit(t, root, "rev-parse", "--path-format=absolute", "--git-path", "index")
	oldIndex, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	view := openGitView(t, sub)
	if view.Root != root {
		t.Fatalf("view root %s, want %s", view.Root, root)
	}
	// A setting added after the view was opened cannot reach its git commands.
	runGit(t, root, "config", "view.marker", "written later")
	if _, err := view.Run(t.Context(), "config", "--get", "view.marker"); !ViewExit(err, 1) {
		t.Fatalf("private config lookup: %v", err)
	}
	writeTestFile(t, filepath.Join(root, "tracked"), "working tree\n")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"rev-parse", "--abbrev-ref", "HEAD"}, "feature/view\n"},
		{[]string{"cat-file", "blob", "HEAD:tracked"}, "committed\n"},
		{[]string{"diff", "--name-only", "HEAD"}, "tracked\n"},
		{[]string{"status", "--porcelain"}, " M tracked\n?? visible\n"},
		{[]string{"ls-files", "--others", "--exclude-standard", "-z"}, "visible\x00"},
	} {
		if got, err := view.Run(t.Context(), tc.args...); err != nil || got != tc.want {
			t.Errorf("%v = %q, %v; want %q", tc.args, got, err, tc.want)
		}
	}
	if after, err := os.ReadFile(index); err != nil || !bytes.Equal(oldIndex, after) {
		t.Errorf("display changed the original index: %v", err)
	}
	cmd := view.Command(t.Context(), "status")
	for _, env := range []string{"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1"} {
		if !slices.Contains(cmd.Env, env) {
			t.Errorf("view missing %s", env)
		}
	}
	view.Close()
	if _, err := os.Stat(view.private); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private view not removed: %v", err)
	}
}

func TestGitViewDeclinesRedirectedWorktree(t *testing.T) {
	setTestHome(t)
	repo := t.TempDir()
	gitInit(t, repo)
	runGit(t, repo, "config", "core.worktree", t.TempDir())
	if v, err := NewView(t.Context(), repo); err == nil || errors.Is(err, ErrNotGitWorktree) {
		if v != nil {
			v.Close()
		}
		t.Errorf("redirected worktree: %v", err)
	}
}

func TestGitViewAcceptsAWorkspaceSpelledInAnotherCase(t *testing.T) {
	setTestHome(t)
	parent := fspath.Canonicalize(t.TempDir())
	repo := filepath.Join(parent, "CaseRepo")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	spelled := filepath.Join(parent, "caserepo")
	if _, err := os.Stat(spelled); err != nil {
		t.Skip("case-sensitive filesystem")
	}
	gitInit(t, repo)
	if v, err := NewView(t.Context(), spelled); err != nil {
		t.Fatalf("view of %s: %v", spelled, err)
	} else {
		v.Close()
	}
}

func TestGitViewReadsSplitIndex(t *testing.T) {
	setTestHome(t)
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			repo := t.TempDir()
			runGit(t, repo, "init", "--object-format="+format, "-q")
			writeTestFile(t, filepath.Join(repo, "note"), "staged\n")
			runGit(t, repo, "add", "note")
			runGit(t, repo, "update-index", "--split-index")
			base := runGit(t, repo, "rev-parse", "--path-format=absolute", "--shared-index-path")
			stamp := time.Unix(1000000000, 0)
			if err := os.Chtimes(base, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			view := openGitView(t, repo)
			if out, err := view.Run(t.Context(), "status", "--porcelain"); err != nil || out != "A  note\n" {
				t.Errorf("split index status = %q, %v", out, err)
			}
			if out, err := view.Run(t.Context(), "diff", "--cached", "--name-only"); err != nil || out != "note\n" {
				t.Errorf("split index diff = %q, %v", out, err)
			}
			if info, err := os.Stat(base); err != nil || !info.ModTime().Equal(stamp) {
				t.Errorf("display touched the original shared index: %v", err)
			}
		})
	}
}

func TestGitViewHomeWorktreeOmitsPrivateState(t *testing.T) {
	home := setTestHome(t)
	gitInit(t, home)
	state, err := appdirs.StateDir()
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(state, "tracked-state"), "pw state")
	writeTestFile(t, filepath.Join(home, "staged"), "user file")
	runGit(t, home, "add", "--", filepath.Join(state, "tracked-state"), "staged")
	v := openGitView(t, home)
	openGitView(t, home) // A concurrent view must also stay out of the result.
	writeTestFile(t, filepath.Join(home, "visible"), "user file")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"status", "--porcelain"}, "A  staged\n?? visible\n"},
		{[]string{"ls-files", "--others", "--exclude-standard"}, "visible\n"},
		{[]string{"diff", "--cached", "--name-only", "--"}, "staged\n"},
	} {
		if out, err := v.Run(t.Context(), tc.args...); err != nil || out != tc.want {
			t.Errorf("%v = %q, %v; want %q", tc.args, out, err, tc.want)
		}
	}
}

func TestGitViewVersionFloor(t *testing.T) {
	for version, want := range map[string]bool{
		"git version 2.37.8": false, "git version 2.38.0": true, "git version 2.43.5": true,
		"git version 2.50.1 (Apple Git-155)": true, "unrecognized version": false,
	} {
		if got := gitViewSupportsVersion(version); got != want {
			t.Errorf("%q supported = %v, want %v", version, got, want)
		}
	}
}

func TestGitViewUnbornSHA256(t *testing.T) {
	setTestHome(t)
	repo := t.TempDir()
	runGit(t, repo, "init", "--object-format=sha256", "-q")
	writeTestFile(t, filepath.Join(repo, "new"), "new file")
	runGit(t, repo, "add", "new")
	v := openGitView(t, repo)
	if obj, err := v.Run(t.Context(), "hash-object", "-t", "tree", "--stdin"); err != nil || len(strings.TrimSpace(obj)) != 64 {
		t.Fatalf("hash in SHA-256 worktree: %q, %v", obj, err)
	}
	if out, err := v.Run(t.Context(), "status", "--porcelain"); err != nil || out != "A  new\n" {
		t.Fatalf("unborn status = %q, %v", out, err)
	}
}
