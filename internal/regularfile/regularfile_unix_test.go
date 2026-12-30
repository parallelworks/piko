//go:build !windows

package regularfile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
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
		if got, err := ReadFile(t.Context(), name); err != nil || !bytes.Equal(got, want) {
			t.Errorf("ReadFile(%s) = %d bytes, %v, want %d", name, len(got), err, len(want))
		}
	}
	// It stands in for /dev/zero, which a ReadFile that took devices would read without end.
	if got, err := ReadFile(t.Context(), os.DevNull); !errors.Is(err, ErrNotRegular) {
		t.Errorf("ReadFile(%s) = %q, %v, want %v", os.DevNull, got, err, ErrNotRegular)
	}
	if _, err := ReadFile(t.Context(), dir); !errors.Is(err, syscall.EISDIR) {
		t.Errorf("ReadFile of a folder: %v", err)
	}
	if _, err := ReadFile(t.Context(), filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ReadFile of a missing file: %v", err)
	}
}

// Opening a pipe would let in a program that waits to write to it, and then break its write.
func TestOpenLeavesAPipeUnopened(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := OpenWith(t.Context(), pipe, func(int) (*os.File, error) {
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
			f, err := OpenWith(t.Context(), path, func(flag int) (*os.File, error) {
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
		_, err := OpenUnchecked(t.Context(), func(int) (*os.File, error) { return nil, leased("file") })
		if waited := time.Since(start); !errors.Is(err, syscall.EAGAIN) || waited < 45*time.Second || waited > 2*time.Minute {
			t.Errorf("err = %v after %v", err, waited)
		}
	})
}

func TestOpenWaitsNoLongerThanItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		soon, cancel := context.WithTimeout(t.Context(), leasePoll+leasePoll/2)
		defer cancel()
		for _, tc := range []struct {
			ctx         context.Context
			err         error
			opens       int
			waitedUntil time.Duration
		}{
			{soon, context.DeadlineExceeded, 2, leasePoll + leasePoll/2},
			{NoWait, context.Canceled, 1, 0},
		} {
			start, opens := time.Now(), 0
			_, err := OpenUnchecked(tc.ctx, func(int) (*os.File, error) {
				opens++
				return nil, leased("file")
			})
			if waited := time.Since(start); !errors.Is(err, tc.err) || opens != tc.opens || waited != tc.waitedUntil {
				t.Errorf("err = %v after %d opens and %v, want %v after %d and %v", err, opens, waited, tc.err, tc.opens, tc.waitedUntil)
			}
		}
	})
}

// On macOS a file can be a link to /dev/fd/N, which opens the descriptor N of this process itself. Linux doesn't open a socket so.
func TestReadFileLeavesThisProcessesSocketsAlone(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	connected, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer connected.Close()
	for name, socket := range map[string]syscall.Conn{"listening": listener.(syscall.Conn), "connected": connected.(syscall.Conn)} {
		t.Run(name, func(t *testing.T) {
			conn, err := socket.SyscallConn()
			if err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(t.TempDir(), "notes.txt")
			if err := conn.Control(func(fd uintptr) { err = os.Symlink(fmt.Sprintf("/dev/fd/%d", fd), link) }); err != nil {
				t.Fatal(err)
			}
			if err != nil {
				t.Fatal(err)
			}
			read := make(chan error, 1)
			go func() {
				_, err := ReadFile(t.Context(), link)
				read <- err
			}()
			select {
			case err := <-read:
				if err == nil {
					t.Error("the socket was read as a file")
				}
			case <-time.After(5 * time.Second):
				t.Error("the read waits for the socket")
			}
			if err := conn.Control(func(fd uintptr) {
				if flags, err := unix.FcntlInt(fd, unix.F_GETFL, 0); err != nil || flags&unix.O_NONBLOCK == 0 {
					t.Errorf("flags = %#x, %v, want O_NONBLOCK left set, or closing the socket can wait", flags, err)
				}
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// With O_NONBLOCK left on it, a network filesystem can fail a read that would wait for another client.
func TestOpenedFileReadsAsOneOpenedPlainly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Open(t.Context(), path)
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
		if _, err := Open(t.Context(), name); !errors.Is(err, ErrNotRegular) {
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
