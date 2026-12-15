package atomicfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A filesystem that refuses chmod, as GPFS and some FUSE mounts do, still takes a write, at the mode the file was created with: perm, or the narrower one the umask left.
func TestWriteFileAtomicNeedsNoChmodForTheModeItCreatesWith(t *testing.T) {
	prev := chmodTemp
	var chmodded int
	chmodTemp = func(f *os.File, _ os.FileMode) error {
		chmodded++
		return &fs.PathError{Op: "chmod", Path: f.Name(), Err: syscall.EPERM}
	}
	t.Cleanup(func() { chmodTemp = prev })

	dir := t.TempDir()
	perms := []os.FileMode{0o600, 0o644, 0o666}
	for _, perm := range perms {
		created := createdMode(t, perm)
		chmodded = 0
		path := filepath.Join(dir, perm.String())
		if err := WriteFile(path, []byte("data"), perm); err != nil {
			t.Fatalf("write at %v where chmod is refused = %v", perm, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != created {
			t.Errorf("mode = %v, want %v, the mode a file created at %v gets", info.Mode().Perm(), created, perm)
		}
		if tried := chmodded > 0; tried != (created != perm) {
			t.Errorf("chmod tried = %v for %v created as %v", tried, perm, created)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != len(perms) {
		t.Errorf("dir holds %d entries, want the %d files and no temps", len(entries), len(perms))
	}
}

func TestIsTempName(t *testing.T) {
	for _, test := range []struct {
		name string
		want bool
	}{
		{".index.json.pw-tmp-123", true},
		{"..config.pw-tmp-0", true},
		{".file.pw-tmp-name.pw-tmp-123", true},
		{".pw-tmp-123", true},
		{"index.json.pw-tmp-123", false},
		{".config-2", false},
		{".index.json.pw-tmp-", false},
		{".index.json.pw-tmp-123.bak", false},
		{".index.json.pw-tmp-１２３", false},
	} {
		if got := IsTempName(test.name); got != test.want {
			t.Errorf("IsTempName(%q) = %t, want %t", test.name, got, test.want)
		}
	}
}

func TestWriteFileCleansUpAfterFailedRename(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	err := WriteFile(target, []byte("data"), 0o600)
	if linkErr, ok := errors.AsType[*os.LinkError](err); !ok || linkErr.Op != "rename" {
		t.Fatalf("write over directory returned %v, want a rename error", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "target" || !entries[0].IsDir() {
		t.Errorf("directory holds %v, want only the original target directory", entries)
	}
}

// createdMode is the mode a file created at perm gets under this process's umask.
func createdMode(t *testing.T, perm os.FileMode) os.FileMode {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(t.TempDir(), "probe"), os.O_RDWR|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}
