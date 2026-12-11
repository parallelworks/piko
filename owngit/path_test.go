package owngit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGit writes an executable git in dir.
func fakeGit(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(dir, "git")
	if err := os.WriteFile(git, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return git
}

func mkfile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFindSkipsFoldersASandboxedCommandWrites(t *testing.T) {
	root := resolved(t.TempDir())
	home := filepath.Join(root, "home")
	repo := filepath.Join(root, "work", "proj")
	mkfile(t, filepath.Join(repo, ".git", "HEAD"))
	mkfile(t, filepath.Join(home, ".git", "HEAD"))
	mkfile(t, filepath.Join(root, "venv", "pyvenv.cfg"))
	scratch := filepath.Join(root, "scratch")

	inRepo := fakeGit(t, filepath.Join(repo, ".venv", "bin"))
	inVenv := fakeGit(t, filepath.Join(root, "venv", "bin"))
	inNodeModules := fakeGit(t, filepath.Join(root, "app", "node_modules", ".bin"))
	inScratch := fakeGit(t, filepath.Join(scratch, "bin"))
	system := fakeGit(t, filepath.Join(root, "usr", "bin"))
	homeBin := fakeGit(t, filepath.Join(home, ".local", "bin"))
	brew := filepath.Join(root, "homebrew")
	mkfile(t, filepath.Join(brew, ".git", "HEAD"))
	mkfile(t, filepath.Join(brew, "bin", "brew"))
	brewGit := fakeGit(t, filepath.Join(brew, "Cellar", "git", "2.55", "bin"))
	if err := os.Symlink(brewGit, filepath.Join(brew, "bin", "git")); err != nil {
		t.Fatal(err)
	}

	// A link in an ordinary folder to a git in the repository is the repository's.
	linkDir := filepath.Join(root, "links")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inRepo, filepath.Join(linkDir, "git")); err != nil {
		t.Fatal(err)
	}

	a := avoid{trees: []string{scratch}, home: home}
	join := func(gits ...string) string {
		var dirs []string
		for _, g := range gits {
			dirs = append(dirs, filepath.Dir(g))
		}
		return strings.Join(dirs, string(os.PathListSeparator))
	}
	for name, c := range map[string]struct {
		search, want string
	}{
		"past a repository, a virtualenv, node_modules, an avoided tree and a link": {
			search: "relative:" + join(inRepo, inVenv, inNodeModules, inScratch, filepath.Join(linkDir, "git"), system),
			want:   system,
		},
		"the home folder's own repository counts for nothing": {search: join(homeBin, system), want: homeBin},
		"nor a Homebrew prefix's":                             {search: join(filepath.Join(brew, "bin", "git"), system), want: brewGit},
		"none":                                                {search: join(inRepo, inScratch), want: "git"},
	} {
		if got := find(c.search, a); got != c.want {
			t.Errorf("%s: find = %s, want %s", name, got, c.want)
		}
	}
}

// standInAvoided has Path skip no folder, so a git in a test's temp folder counts.
func standInAvoided(t *testing.T) {
	t.Helper()
	avoidedFolders = func() avoid { return avoid{} }
	t.Cleanup(func() { avoidedFolders = avoided })
}

func TestPathIsFoundOnceForEachPath(t *testing.T) {
	standInAvoided(t)
	dir := resolved(t.TempDir())
	t.Setenv("PATH", dir)
	if got := Path(); got != "git" {
		t.Fatalf("Path = %s with no git on PATH", got)
	}
	fakeGit(t, dir)
	if got := Path(); got != "git" {
		t.Errorf("Path = %s after a git appeared, want git, as found for this PATH", got)
	}
}

func TestPathIsFoundAgainOnceItsGitIsGone(t *testing.T) {
	standInAvoided(t)
	old, current := resolved(t.TempDir()), resolved(t.TempDir())
	t.Setenv("PATH", old+string(os.PathListSeparator)+current)
	first := fakeGit(t, old)
	fakeGit(t, current)
	if got := Path(); got != first {
		t.Fatalf("Path = %s, want %s", got, first)
	}
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	if got, want := Path(), filepath.Join(current, "git"); got != want {
		t.Errorf("Path = %s once %s was removed, want %s", got, first, want)
	}
}
