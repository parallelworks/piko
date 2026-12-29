//go:build !windows

package regularfile

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

func TestReadFileReadsARegularFile(t *testing.T) {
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
	// It stands in for /dev/zero, which a ReadFile that took devices would read without end.
	if got, err := ReadFile(os.DevNull); !errors.Is(err, ErrNotRegular) {
		t.Errorf("ReadFile(%s) = %q, %v, want %v", os.DevNull, got, err, ErrNotRegular)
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

// leased is how opening a file that another program holds a lease on fails with O_NONBLOCK.
func leased(path string) error { return &os.PathError{Op: "open", Path: path, Err: syscall.EAGAIN} }

func TestOpenRefusesAPipePutThereSince(t *testing.T) {
	for name, waits := range map[string]int{"before the open": 0, "while it waits for a lease": 2} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			opens := 0
			f, err := OpenWith(path, func(flag int) (*os.File, error) {
				if flag&syscall.O_NONBLOCK == 0 {
					t.Fatal("the open would wait for the pipe")
				}
				if opens++; opens <= waits {
					return nil, leased(path)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := syscall.Mkfifo(path, 0o600); err != nil {
					t.Fatal(err)
				}
				return os.OpenFile(path, flag, 0)
			})
			if !errors.Is(err, ErrNotRegular) || opens != waits+1 {
				f.Close()
				t.Errorf("err = %v after %d opens, want %v after %d", err, opens, ErrNotRegular, waits+1)
			}
		})
	}
}

// Linux ends a lease within 45 seconds, so an open that fails for longer is failing over something else.
func TestOpenGivesUpOnAFileThatStaysLeased(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := OpenUnchecked(func(int) (*os.File, error) { return nil, leased("file") })
		if waited := time.Since(start); !errors.Is(err, syscall.EAGAIN) || waited < 45*time.Second || waited > 2*time.Minute {
			t.Errorf("err = %v after %v", err, waited)
		}
	})
}

// With O_NONBLOCK left on it, a network filesystem can fail a read that would wait for another client.
func TestOpenedFileReadsAsOneOpenedPlainly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_NONBLOCK != 0 {
		t.Errorf("flags = %#x, %v, want O_NONBLOCK clear", flags, err)
	}
}

// A process that leads its session, as the daemon does, takes a terminal it opens for the session's own, and is ended when that terminal closes.
func TestOpenedTerminalIsNotTheSessionsOwn(t *testing.T) {
	const child = "PIKO_TEST_OPEN_TERMINAL"
	if name := os.Getenv(child); name != "" {
		if _, err := Open(name); !errors.Is(err, ErrNotRegular) {
			t.Errorf("err = %v, want %v", err, ErrNotRegular)
		}
		// This names the session's own terminal, and doesn't open without one.
		if f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
			f.Close()
			t.Error("the terminal became the session's own")
		}
		return
	}
	keyboard, terminal, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer keyboard.Close()
	defer terminal.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOpenedTerminalIsNotTheSessionsOwn$")
	cmd.Env = append(os.Environ(), child+"="+terminal.Name())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}
