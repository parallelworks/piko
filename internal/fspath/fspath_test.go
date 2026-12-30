package fspath

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestResolveSandboxed(t *testing.T) {
	tests := []struct {
		name      string
		workspace string
		requested string
		want      string
		wantErr   bool
	}{
		{"relative path", "/workspace", "src/main.go", "/workspace/src/main.go", false},
		{"absolute within workspace", "/workspace", "/workspace/src/main.go", "/workspace/src/main.go", false},
		{"workspace root", "/workspace", ".", "/workspace", false},
		{"traversal escape", "/workspace", "../../etc/passwd", "", true},
		{"absolute escape", "/workspace", "/etc/passwd", "", true},
		{"nested traversal", "/workspace", "src/../../etc/passwd", "", true},
		{"dot-dot at boundary", "/workspace", "../workspace-other/file", "", true},
		{"workspace itself", "/workspace", "/workspace", "/workspace", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolveSandboxed(tt.workspace, tt.requested)
			if (err != nil) != tt.wantErr {
				t.Errorf("ResolveSandboxed() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !tt.wantErr && got != tt.want {
				t.Errorf("ResolveSandboxed() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGlobSlashes(t *testing.T) {
	for glob, want := range map[string]string{
		`C:\\Users\\me/.s*`: "C:/Users/me/.s*",
		`C:\Users\me/.s*`:   "C:/Users/me/.s*",
		`/c/a\*b/*`:         `/c/a\*b/*`,
		`C:/a\*b/*`:         `C:/a\*b/*`,
	} {
		if got := GlobSlashes(glob); got != want {
			t.Errorf("GlobSlashes(%q) = %q, want %q", glob, got, want)
		}
	}
}

func TestClimb(t *testing.T) {
	for p, want := range map[string]string{
		"/c/Users/../../d/x":       "/d/x",
		"/C:/Users/../../d/x":      "/d/x",
		"/mnt/c/Users/../../d/x":   "/d/x",
		"/c/..//d/../../e/link/..": "/e/link/..",
		"/c/..":                    "/",
		"/c/Users/../me":           "/c/Users/../me",
		"/usr/bin":                 "/usr/bin",
		"../c/x":                   "../c/x",
		"":                         "",
	} {
		if got := Climb(p); got != want {
			t.Errorf("Climb(%q) = %q, want %q", p, got, want)
		}
	}
}

func TestCutDrive(t *testing.T) {
	for p, want := range map[string][2]string{
		"C:/Users/me":               {"C:", "/Users/me"},
		"c:/Users/me":               {"C:", "/Users/me"},
		"/c/Users/me":               {"C:", "/Users/me"},
		"/C/Users/me":               {"C:", "/Users/me"},
		"/d":                        {"D:", "/"},
		"/d/":                       {"D:", "/"},
		"C:":                        {"C:", "/"},
		"/mnt/c/Users/me":           {"C:", "/Users/me"},
		"/cygdrive/c/Users/me":      {"C:", "/Users/me"},
		"/proc/cygdrive/c/Users/me": {"C:", "/Users/me"},
		"///C:/Users/me":            {"C:", "/Users/me"},
		"///c/Users/me":             {"C:", "/Users/me"},
		"//?/C:/Users/me":           {"C:", "/Users/me"},
		"//./C:/Users/me":           {"C:", "/Users/me"},
		"/../c/Users/me":            {"C:", "/Users/me"},
		"/usr/../c/Users/me":        {"C:", "/Users/me"},
		// A .. after the drive stays, for Walk to follow through links.
		"/c/link/../me":        {"C:", "/link/../me"},
		"/usr/../c/link/../me": {"C:", "/link/../me"},
	} {
		if drive, rest, ok := CutDrive(p); !ok || [2]string{drive, rest} != want {
			t.Errorf("CutDrive(%q) = %q, %q, %v, want %q", p, drive, rest, ok, want)
		}
	}
	for _, p := range []string{"", "/", "c", "c/Users/me", "./c/Users/me", "/cc/Users", "/usr/bin", "/mnt/data", "//c/share", "//server/c/Users", "C:Users"} {
		if drive, rest, ok := CutDrive(p); ok {
			t.Errorf("CutDrive(%q) = %q, %q, want no drive", p, drive, rest)
		}
	}
}

// TestResolveSandboxedSymlinkEscape verifies that a symlink inside the
// workspace pointing outside it cannot be used to read or write past the
// boundary — the canonicalized target is rejected.
func TestResolveSandboxedSymlinkEscape(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("top secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	// A symlink inside the workspace that points at the outside directory.
	link := filepath.Join(ws, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	// Reading through the symlink must be rejected.
	if _, err := ResolveSandboxed(ws, "escape/secret.txt"); err == nil {
		t.Error("expected symlink read escape to be rejected, got nil error")
	}
	// Writing a new file through the symlink must be rejected too.
	if _, err := ResolveSandboxed(ws, "escape/planted.txt"); err == nil {
		t.Error("expected symlink write escape to be rejected, got nil error")
	}
	// Writing through a symlinked ancestor with a not-yet-existent intermediate
	// directory must also be rejected: the immediate parent (escape/newsub) does
	// not exist, so a naive "resolve only the parent" check would fall back to the
	// lexical path and let the write escape.
	if _, err := ResolveSandboxed(ws, "escape/newsub/planted.txt"); err == nil {
		t.Error("expected symlink write escape through missing intermediate dir to be rejected, got nil error")
	}

	// A genuine in-workspace path still resolves, including one whose parent dirs
	// do not exist yet.
	if _, err := ResolveSandboxed(ws, "real.txt"); err != nil {
		t.Errorf("expected in-workspace path to resolve, got %v", err)
	}
	if _, err := ResolveSandboxed(ws, "newdir/nested/real.txt"); err != nil {
		t.Errorf("expected in-workspace path with new parent dirs to resolve, got %v", err)
	}
}

// Walk follows a link before the .. after it, as the filesystem does, where Abs cleans the .. away first.
func TestWalkFollowsLinksBeforeDotDot(t *testing.T) {
	root := Canonicalize(t.TempDir())
	if err := os.MkdirAll(filepath.Join(root, "far", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "far", "deep"), filepath.Join(root, "s")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, "none"), filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ dir, p, want string }{
		{root, "s/..", filepath.Join(root, "far")},
		{root, "s/../x/y", filepath.Join(root, "far", "x", "y")},
		{filepath.Join(root, "s"), "..", filepath.Join(root, "far")},
		{root, root + string(filepath.Separator) + "s" + string(filepath.Separator) + ".." + string(filepath.Separator) + "z", filepath.Join(root, "far", "z")},
		{root, "a/../b", filepath.Join(root, "b")},
		// A part that doesn't exist is kept by name, and what climbs back out of it reads links again.
		{root, "none/x/../../s/..", filepath.Join(root, "far")},
		{root, "s/none/../..", filepath.Join(root, "far")},
		{root, "dangling/x", filepath.Join(root, "dangling", "x")},
		{root, "dangling/../s/..", filepath.Join(root, "far")},
		{filepath.Join(root, "none", "x"), "../../s/..", filepath.Join(root, "far")},
	} {
		if got := Walk(c.dir, c.p); got != c.want {
			t.Errorf("Walk(%s, %s) = %s, want %s", c.dir, c.p, got, c.want)
		}
	}
	if got := Abs(root, "s/.."); got != root {
		t.Errorf("Abs(%s, s/..) = %s, want %s", root, got, root)
	}
}

func TestWithin(t *testing.T) {
	root := t.TempDir()
	sep := string(filepath.Separator)
	top := filepath.VolumeName(root) + sep
	for _, c := range []struct {
		name, root, path  string
		within, underRoot bool
	}{
		{"root itself", root, root, true, true},
		{"inside", root, filepath.Join(root, "a", "b"), true, true},
		{"arguments swapped", filepath.Join(root, "a"), root, false, false},
		{"sibling sharing a prefix", root, root + "-other", false, false},
		{"name starting with two dots", root, filepath.Join(root, "..a"), true, true},
		{"different case", filepath.Join(root, "Dir"), filepath.Join(root, "dir", "a"), runtime.GOOS == "windows", true},
		{"path climbs out", root, root + sep + ".." + sep + "x", false, true},
		{"path climbs back in", root, root + sep + ".." + sep + filepath.Base(root) + sep + "a", true, true},
		{"root not clean", root + sep + "a" + sep + "..", filepath.Join(root, "b"), true, false},
		{"filesystem root", top, root, true, false},
		{"relative path, absolute root", root, "a", false, false},
		{"both relative", "a", filepath.Join("a", "b"), true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Within(c.root, c.path); got != c.within {
				t.Errorf("Within(%q, %q) = %v, want %v", c.root, c.path, got, c.within)
			}
			if got := UnderRoot(c.path, c.root); got != c.underRoot {
				t.Errorf("UnderRoot(%q, %q) = %v, want %v", c.path, c.root, got, c.underRoot)
			}
		})
	}
}

// setHome sets the variables os.UserHomeDir reads: USERPROFILE on Windows, HOME elsewhere.
func setHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

func TestExpandTilde(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	for p, want := range map[string]string{
		"~":              home,
		"~/":             home,
		"~/a/../b":       filepath.Join(home, "b"),
		"~user/a":        "~user/a",
		`~\a`:            `~\a`,
		"a/~/b":          "a/~/b",
		"":               "",
		home + "/a/../b": home + "/a/../b",
	} {
		if got := ExpandTilde(p); got != want {
			t.Errorf("ExpandTilde(%q) = %q, want %q", p, got, want)
		}
	}
	setHome(t, "")
	for _, p := range []string{"~", "~/a"} {
		if got := ExpandTilde(p); got != p {
			t.Errorf("with no home directory, ExpandTilde(%q) = %q, want it as given", p, got)
		}
	}
}

func TestExpandFrom(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	setHome(t, home)
	sep := string(filepath.Separator)
	unclean := dir + sep + "a" + sep + ".." + sep + "b"
	for _, c := range []struct{ name, p, want, abs string }{
		{"relative", "a/../b", filepath.Join(dir, "b"), filepath.Join(dir, "b")},
		{"empty", "", dir, dir},
		{"home", "~", home, filepath.Join(dir, "~")},
		{"under home", "~/a", filepath.Join(home, "a"), filepath.Join(dir, "~", "a")},
		{"absolute, not clean", unclean, unclean, filepath.Join(dir, "b")},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ExpandFrom(dir, c.p); got != c.want {
				t.Errorf("ExpandFrom(%q, %q) = %q, want %q", dir, c.p, got, c.want)
			}
			if got := Abs(dir, c.p); got != c.abs {
				t.Errorf("Abs(%q, %q) = %q, want %q", dir, c.p, got, c.abs)
			}
		})
	}
}

func TestInEachTakesTheFolderAsItIs(t *testing.T) {
	names := []string{"plain", "a[1]", "a[", "[!a]"}
	if runtime.GOOS != "windows" {
		names = append(names, `a\b`, `a\`, "a*b", "a?b")
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), name)
			var want []string
			for _, in := range []string{".hidden", "b[2]", "c"} {
				want = append(want, filepath.Join(dir, in, "gitdir"))
			}
			for _, path := range append(want, filepath.Join(dir, "d", "other"), filepath.Join(dir, "file")) {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got := InEach(dir, "gitdir"); !slices.Equal(got, want) {
				t.Errorf("InEach = %q, want %q", got, want)
			}
		})
	}
	if got := InEach(filepath.Join(t.TempDir(), "missing"), "gitdir"); len(got) > 0 {
		t.Errorf("InEach of a missing folder = %q", got)
	}
}

// A caller that protects what it is given has to hear of a path that may be there.
func TestInEachKeepsWhatItCantCheck(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder this user can't enter")
	}
	for _, mode := range []os.FileMode{0, 0o600} {
		dir := t.TempDir()
		locked := filepath.Join(dir, "locked")
		if err := os.Mkdir(locked, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(locked, mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		if got, want := InEach(dir, "gitdir"), []string{filepath.Join(locked, "gitdir")}; !slices.Equal(got, want) {
			t.Errorf("InEach with a folder of mode %o = %q, want %q", mode, got, want)
		}
	}
}
