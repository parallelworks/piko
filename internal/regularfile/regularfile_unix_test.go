//go:build !windows

package regularfile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestReadFileReadsWhatAnswersAtOnce(t *testing.T) {
	dir := t.TempDir()
	want := bytes.Repeat([]byte("contents\n"), 10_000)
	path, link := filepath.Join(dir, "file"), filepath.Join(dir, "link")
	if err := os.WriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, link} {
		if got, err := ReadFile(name); err != nil || !bytes.Equal(got, want) {
			t.Errorf("ReadFile(%s) = %d bytes, %v, want %d", name, len(got), err, len(want))
		}
	}
	if got, err := ReadFile(os.DevNull); err != nil || len(got) != 0 {
		t.Errorf("ReadFile(%s) = %q, %v", os.DevNull, got, err)
	}
	if _, err := ReadFile(dir); !errors.Is(err, syscall.EISDIR) {
		t.Errorf("ReadFile of a folder: %v", err)
	}
	if _, err := ReadFile(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ReadFile of a missing file: %v", err)
	}
}

// Opening a pipe would let in a program that waits to write to it, and then break its write.
func TestOpenLeavesAPipeUnopened(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := OpenWith(pipe, func(int) (*os.File, error) {
		t.Error("the pipe was opened")
		return nil, os.ErrInvalid
	})
	if !errors.Is(err, ErrNotRegular) {
		t.Errorf("err = %v, want %v", err, ErrNotRegular)
	}
}

func TestOpenRefusesAPipePutThereSince(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := OpenWith(path, func(flag int) (*os.File, error) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		if flag&syscall.O_NONBLOCK == 0 {
			t.Fatal("the open would wait for the pipe")
		}
		return os.OpenFile(path, flag, 0)
	})
	if !errors.Is(err, ErrNotRegular) {
		f.Close()
		t.Errorf("err = %v, want %v", err, ErrNotRegular)
	}
}
