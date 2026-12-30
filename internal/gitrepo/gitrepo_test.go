package gitrepo

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Discover looks up from the real path as git does: it passes over a .git folder git doesn't take for a repository, empty or with objects it can't search, stops at a .git file or a folder that is a repository itself, and, given a common directory, takes a .git folder with a HEAD for a repository when that directory holds objects and refs.
func TestDiscoverLooksUpAsGitDoes(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	at := func(name string) string { return filepath.Join(root, name) }
	repository := func(dir string) {
		t.Helper()
		for _, sub := range []string{"objects", "refs"} {
			if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mkdirs := func(paths ...string) {
		t.Helper()
		for _, p := range paths {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	repository(at("repo/.git"))
	mkdirs(at("repo/empty/.git"), at("repo/empty/in"), at("repo/linked/in"), at("repo/headonly/.git"), at("elsewhere"))
	if err := os.WriteFile(at("repo/linked/.git"), []byte("gitdir: ../.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at("repo/headonly/.git/HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repository(at("repo/bare.git"))
	mkdirs(at("repo/bare.git/objects/pack"))
	repository(at("common"))
	// unsearched's objects are a file that isn't executable, which git can't search.
	mkdirs(at("repo/unsearched/.git/refs"), at("repo/unsearched/in"))
	if err := os.WriteFile(at("repo/unsearched/.git/HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at("repo/unsearched/.git/objects"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	symlink(t, at("repo/empty/in"), at("elsewhere/link"))
	// Git for Windows searches any entry, so it stops at unsearched.
	unsearchedRoot := at("repo")
	if runtime.GOOS == "windows" {
		unsearchedRoot = at("repo/unsearched")
	}
	for _, c := range []struct{ start, common, want string }{
		{at("repo/empty/in"), "", at("repo")},
		{at("repo/unsearched/in"), "", unsearchedRoot},
		{at("repo/linked/in"), "", at("repo/linked")},
		{at("repo/bare.git/objects/pack"), "", at("repo/bare.git")},
		{at("elsewhere/link"), "", at("repo")},
		{at("repo/headonly"), "", at("repo")},
		{at("repo/headonly"), at("common"), at("repo/headonly")},
		{at("repo/empty/in"), at("missing"), at("repo/empty/in")},
	} {
		found := Discover(c.start, c.common)
		if got := found[len(found)-1].Root; got != c.want {
			t.Errorf("Discover(%s, %q) takes the root %s, want %s", c.start, c.common, got, c.want)
		}
	}
	// Discover lists a .git folder git passes over, nearest first, before the repository git takes.
	want := []Found{{Root: at("repo"), GitDir: at("repo/.git")}}
	if runtime.GOOS != "windows" {
		want = append([]Found{{Root: at("repo/unsearched"), GitDir: at("repo/unsearched/.git")}}, want...)
	}
	if got := Discover(at("repo/unsearched/in"), ""); !slices.Equal(got, want) {
		t.Errorf("Discover(repo/unsearched/in) = %v, want %v", got, want)
	}
	if got := Discover(at("repo/linked/in"), ""); !slices.Equal(got, []Found{{Root: at("repo/linked"), GitDir: at("repo/.git")}}) {
		t.Errorf("Discover(repo/linked/in) = %v, want the .git file's root and the folder it names", got)
	}
	if got := Discover(at("elsewhere"), ""); !slices.Equal(got, []Found{{Root: at("elsewhere")}}) {
		t.Errorf("Discover(elsewhere) = %v, want no repository", got)
	}
}

// IsGitDir takes a folder for a repository wherever git does, as in shapes a plain clone can deliver, and ShapedLikeGitDir takes one whose objects or refs git can't search too; checked against git 2.55 and 2.56.
func TestIsGitDirReadsLikeGit(t *testing.T) {
	root := t.TempDir()
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	mkdirs := func(paths ...string) {
		t.Helper()
		for _, p := range paths {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	at := func(name string) string { return filepath.Join(root, name) }

	write(at("files/HEAD"), "ref: refs/heads/main\n", 0o644)
	write(at("files/objects"), "", 0o755)
	write(at("files/refs"), "", 0o755)

	write(at("commondir/HEAD"), "ref: refs/heads/main\n", 0o644)
	write(at("commondir/commondir"), "../common\n", 0o644)
	mkdirs(at("common/objects"), at("common/refs"))

	write(at("detached/HEAD"), "ABCDEF0123456789ABCDEF0123456789ABCDEF01 trailing\n", 0o644)
	mkdirs(at("detached/objects"), at("detached/refs"))

	write(at("refhead"), "ref: refs/heads/main\n", 0o644)
	mkdirs(at("linked/objects"), at("linked/refs"))
	symlink(t, "../refhead", at("linked/HEAD"))

	// .git/logs has a HEAD starting with an object name and a refs folder, but no objects.
	write(at("logs/HEAD"), strings.Repeat("0", 40)+" "+strings.Repeat("a", 40)+" me 0 +0000\tclone\n", 0o644)
	mkdirs(at("logs/refs"))

	// git searches objects and refs with access(X_OK), which Git for Windows leaves out.
	write(at("unsearched/HEAD"), "ref: refs/heads/main\n", 0o644)
	write(at("unsearched/objects"), "", 0o644)
	mkdirs(at("unsearched/refs"))
	windows := runtime.GOOS == "windows"

	for dir, want := range map[string][2]bool{
		"files": {true, true}, "commondir": {true, true}, "detached": {true, true}, "linked": {false, false}, "logs": {false, false}, "common": {false, false},
		"unsearched": {windows, true},
	} {
		if got := [2]bool{IsGitDir(at(dir)), ShapedLikeGitDir(at(dir))}; got != want {
			t.Errorf("IsGitDir and ShapedLikeGitDir(%s) = %v, want %v", dir, got, want)
		}
	}
}

// symlink links newname to oldname, or skips the test where the runner can't make links, as on Windows without the privilege.
// git itself says which folder it takes, next to one that a program dropping white space takes.
func TestGitFilesAreReadAsGitReadsThem(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and folder names that end in white space")
	}
	for _, end := range []string{"", " ", "\t", "\v", "\f", "\u00a0", " \t", "\r ", "\r", "\n", "\x00 more"} {
		t.Run(fmt.Sprintf("%q", end), func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			at := func(name string) string { return filepath.Join(root, name) }
			write := func(path, text string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			runGitIn(t, root, "init", "-q", "main")
			runGitIn(t, at("main"), "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "c")
			runGitIn(t, at("main"), "worktree", "add", "-q", at("linked"))
			folder, _, _ := strings.Cut("store"+end, "\x00")
			for _, name := range slices.Compact([]string{"store", folder}) {
				if err := os.CopyFS(at(name), os.DirFS(at("main/.git"))); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(at("ws"), 0o700); err != nil {
				t.Fatal(err)
			}

			write(at("ws/.git"), "gitdir: "+at("store")+end+"\n")
			took := strings.TrimSuffix(gitOutputIn(t, at("ws"), "rev-parse", "--absolute-git-dir"), "\n")
			if got, ok := LinkTarget(at("ws/.git")); !ok || got != took {
				t.Errorf(".git file: LinkTarget = %q, %t, git takes %q", got, ok, took)
			}
			write(at("main/.git/worktrees/linked/commondir"), at("store")+end+"\n")
			took = strings.TrimSuffix(gitOutputIn(t, at("linked"), "rev-parse", "--path-format=absolute", "--git-common-dir"), "\n")
			if got := CommonDir(at("main/.git/worktrees/linked")); got != took {
				t.Errorf("commondir: CommonDir = %q, git takes %q", got, took)
			}
		})
	}
}

func TestLinkPathsGivesEachReading(t *testing.T) {
	for text, want := range map[string][]string{
		"gitdir: /a/store\n":        {"/a/store"},
		"gitdir: /a/store":          {"/a/store"},
		"gitdir: /a/store\r\n":      {"/a/store"},
		"gitdir: /a/store \n":       {"/a/store", "/a/store "},
		"gitdir:  store\n":          {"store", " store"},
		"gitdir: /a/store \x00/b\n": {"/a/store", "/a/store "},
		"gitdir:/a/store \n":        {"/a/store"},
		"\ngitdir: /a/store \n":     {"/a/store"},
		"ref: refs/heads/main\n":    nil,
		"":                          nil,
	} {
		if got := LinkPaths(text); !slices.Equal(got, want) {
			t.Errorf("LinkPaths(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestRootKeepsTheWhiteSpaceOfItsName(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and folder names that end in white space")
	}
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"plain", "proj ", " proj", "tab\t", "break\n", "in\nside"} {
		root := filepath.Join(top, name)
		sub := filepath.Join(root, "sub")
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		runGitIn(t, root, "init", "-q")
		if got := Root(t.Context(), sub); got != root {
			t.Errorf("Root = %q, want %q", got, root)
		}
	}
}

func symlink(t *testing.T, oldname, newname string) {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		t.Skipf("can't make a symbolic link: %v", err)
	}
}
