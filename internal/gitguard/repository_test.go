package gitguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gitDirectory takes a folder for a repository wherever git does, as in shapes a plain clone can deliver; checked against git 2.55.
func TestGitDirectoryReadsLikeGit(t *testing.T) {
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
	if err := os.Symlink("../refhead", at("linked/HEAD")); err != nil {
		t.Fatal(err)
	}

	// .git/logs has a HEAD starting with an object name and a refs folder, but no objects.
	write(at("logs/HEAD"), strings.Repeat("0", 40)+" "+strings.Repeat("a", 40)+" me 0 +0000\tclone\n", 0o644)
	mkdirs(at("logs/refs"))

	for dir, want := range map[string]bool{"files": true, "commondir": true, "detached": true, "linked": false, "logs": false, "common": false} {
		if got := gitDirectory(at(dir)); got != want {
			t.Errorf("gitDirectory(%s) = %v, want %v", dir, got, want)
		}
	}
}

func writeGitFile(t *testing.T, dir, gitDir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
