package atomicfile

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

// An edited script stays executable, and others can read a new file.
func TestReplaceKeepsAFilesMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps no such modes")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(script, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{script: 0o755, filepath.Join(dir, "new.txt"): 0o644} {
		if err := Replace(path, []byte("new")); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %v, want %v", filepath.Base(path), info.Mode().Perm(), want)
		}
	}
}

// A killed write leaves its temporary file in the user's folder. A later process's first write there removes it, but
// neither one that can still be in flight nor a file that only looks like one.
func TestReplaceRemovesWhatAKilledWriteLeft(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	stale := now.Add(-2 * TempStaleAfter)
	for name, written := range map[string]time.Time{".notes.txt.pw-tmp-1": stale, ".notes.txt.pw-tmp-2": now, ".notes-2": stale} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("half"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, written, written); err != nil {
			t.Fatal(err)
		}
	}
	if err := Replace(filepath.Join(dir, "notes.txt"), []byte("new")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{".notes-2", ".notes.txt.pw-tmp-2", "notes.txt"}; !slices.Equal(names, want) {
		t.Errorf("the folder holds %q, want %q", names, want)
	}
}
