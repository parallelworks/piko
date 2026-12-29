package gitguard

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/testhome"
)

func openView(t *testing.T, dir string) *View {
	t.Helper()
	view, err := NewView(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(view.Close)
	return view
}

func TestViewReadsWorktreeWithoutLiveConfig(t *testing.T) {
	testhome.Set(t)
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	testhome.WriteFile(t, filepath.Join(repo, "tracked"), "committed\n")
	testhome.Git(t, repo, "add", "tracked")
	testhome.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "tracked")
	root := filepath.Join(t.TempDir(), "linked")
	testhome.Git(t, repo, "worktree", "add", "-qb", "feature/view", root)
	root = fspath.Canonicalize(root)
	global := filepath.Join(t.TempDir(), "global-ignore")
	testhome.WriteFile(t, global, "*.local\n")
	testhome.Git(t, root, "config", "--global", "core.excludesFile", global)
	testhome.WriteFile(t, filepath.Join(repo, ".git", "info", "exclude"), "*.private\n")
	for _, name := range []string{"keep.local", "keep.private", "visible"} {
		testhome.WriteFile(t, filepath.Join(root, name), name)
	}
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	index := testhome.Git(t, root, "rev-parse", "--path-format=absolute", "--git-path", "index")
	oldIndex, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	view := openView(t, sub)
	if view.root != root {
		t.Fatalf("view root %s, want %s", view.root, root)
	}
	// A setting added after the view was opened cannot reach its git commands.
	testhome.Git(t, root, "config", "view.marker", "written later")
	if _, err := view.Run(t.Context(), "config", "--get", "view.marker"); !gitViewExit(err, 1) {
		t.Fatalf("private config lookup: %v", err)
	}
	testhome.WriteFile(t, filepath.Join(root, "tracked"), "working tree\n")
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

func TestViewDeclinesRedirectedWorktree(t *testing.T) {
	testhome.Set(t)
	repo := t.TempDir()
	testhome.InitGit(t, repo)
	testhome.Git(t, repo, "config", "core.worktree", t.TempDir())
	if v, err := NewView(t.Context(), repo); err == nil || errors.Is(err, ErrNotWorktree) {
		if v != nil {
			v.Close()
		}
		t.Errorf("redirected worktree: %v", err)
	}
}

func TestViewAcceptsAWorkspaceSpelledInAnotherCase(t *testing.T) {
	testhome.Set(t)
	parent := fspath.Canonicalize(t.TempDir())
	repo := filepath.Join(parent, "CaseRepo")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	spelled := filepath.Join(parent, "caserepo")
	if _, err := os.Stat(spelled); err != nil {
		t.Skip("case-sensitive filesystem")
	}
	testhome.InitGit(t, repo)
	if v, err := NewView(t.Context(), spelled); err != nil {
		t.Fatalf("view of %s: %v", spelled, err)
	} else {
		v.Close()
	}
}

func TestViewReadsSplitIndex(t *testing.T) {
	testhome.Set(t)
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			repo := t.TempDir()
			testhome.Git(t, repo, "init", "--object-format="+format, "-q")
			testhome.WriteFile(t, filepath.Join(repo, "note"), "staged\n")
			testhome.Git(t, repo, "add", "note")
			testhome.Git(t, repo, "update-index", "--split-index")
			base := testhome.Git(t, repo, "rev-parse", "--path-format=absolute", "--shared-index-path")
			stamp := time.Unix(1000000000, 0)
			if err := os.Chtimes(base, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			view := openView(t, repo)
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

func TestViewHomeWorktreeOmitsPrivateState(t *testing.T) {
	home := testhome.Set(t)
	testhome.InitGit(t, home)
	state, err := appdirs.StateDir()
	if err != nil {
		t.Fatal(err)
	}
	testhome.WriteFile(t, filepath.Join(state, "tracked-state"), "pw state")
	testhome.WriteFile(t, filepath.Join(home, "staged"), "user file")
	testhome.Git(t, home, "add", "--", filepath.Join(state, "tracked-state"), "staged")
	v := openView(t, home)
	openView(t, home) // A concurrent view must also stay out of the result.
	testhome.WriteFile(t, filepath.Join(home, "visible"), "user file")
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

func TestViewVersionFloor(t *testing.T) {
	for version, want := range map[string]bool{
		"git version 2.37.8": false, "git version 2.38.0": true, "git version 2.43.5": true,
		"git version 2.50.1 (Apple Git-155)": true, "unrecognized version": false,
	} {
		if got := gitViewSupportsVersion(version); got != want {
			t.Errorf("%q supported = %v, want %v", version, got, want)
		}
	}
}

func TestViewUnbornSHA256(t *testing.T) {
	testhome.Set(t)
	repo := t.TempDir()
	testhome.Git(t, repo, "init", "--object-format=sha256", "-q")
	testhome.WriteFile(t, filepath.Join(repo, "new"), "new file")
	testhome.Git(t, repo, "add", "new")
	v := openView(t, repo)
	if obj, err := v.Run(t.Context(), "hash-object", "-t", "tree", "--stdin"); err != nil || len(strings.TrimSpace(obj)) != 64 {
		t.Fatalf("hash in SHA-256 worktree: %q, %v", obj, err)
	}
	if out, err := v.Run(t.Context(), "status", "--porcelain"); err != nil || out != "A  new\n" {
		t.Fatalf("unborn status = %q, %v", out, err)
	}
}
