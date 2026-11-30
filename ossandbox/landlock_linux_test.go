//go:build linux

package ossandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

func TestLandlockWriteAccess(t *testing.T) {
	for _, abi := range []int{-1, 0, 1, 2} {
		if mask, err := landlockWriteAccess(abi); err == nil || mask != 0 {
			t.Errorf("ABI %d: mask %#x, error %v; want no usable mask", abi, mask, err)
		}
	}
	// UAPI bits 1 and 4–14: no execute, reads, or socket resolution. ABI 5 adds bit 15 (device ioctl).
	for _, tc := range []struct {
		abi  int
		want uint64
	}{{3, 0x7ff2}, {4, 0x7ff2}, {5, 0xfff2}, {6, 0xfff2}, {100, 0xfff2}} {
		if mask, err := landlockWriteAccess(tc.abi); err != nil || mask != tc.want {
			t.Errorf("ABI %d: mask %#x, error %v; want %#x", tc.abi, mask, err, tc.want)
		}
	}
}

func TestLandlockWorkspace(t *testing.T) {
	const child = "--landlock-workspace-child"
	inChild := os.Args[len(os.Args)-1] == child
	abi, err := landlockABI()
	if err != nil {
		if !inChild && ((abi > 0 && abi < 3) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EPERM)) {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	if !inChild {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "workspace", "subdir"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "notes"), []byte("notes"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("workspace", filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestLandlockWorkspace$", "--", child)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("Landlock workspace child: %v\n%s", err, out)
		}
		return
	}

	dir, err := unix.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(dir, "workspace")
	runtime.LockOSThread()
	for _, bad := range []string{"workspace", workspace + "/.", dir + "/notes", dir + "/link", dir + "/link/subdir", dir + "/link/missing"} {
		if err := applyLandlock(abi, []string{workspace, bad}); err == nil {
			t.Fatalf("accepted invalid writable root %q", bad)
		}
	}
	if err := applyLandlock(abi, []string{workspace, dir + "/missing"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("missing", 0o700); !errors.Is(err, unix.EACCES) {
		t.Fatalf("make a missing writable root: got %v, want EACCES", err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "output"), []byte("ok"), 0o600); err != nil {
		t.Fatalf("write workspace output: %v", err)
	}
	if data, err := os.ReadFile("notes"); err != nil || string(data) != "notes" {
		t.Fatalf("read sibling file: %q, %v", data, err)
	}
	if err := os.Truncate("notes", 0); !errors.Is(err, unix.EACCES) {
		t.Fatalf("truncate sibling file: got %v, want EACCES", err)
	}
	if err := os.WriteFile("new-notes", []byte("notes"), 0o600); !errors.Is(err, unix.EACCES) {
		t.Fatalf("create sibling file: got %v, want EACCES", err)
	}
}
