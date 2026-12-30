//go:build !windows

package piko

import (
	"context"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/hostkey"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// heldServe holds back Serve on this process's daemon sockets, as a slow computer can.
type heldServe struct {
	reached, returned chan struct{}
	release           func()
}

func holdServe(t *testing.T) *heldServe {
	t.Helper()
	start, serve := make(chan struct{}), serveListener
	h := &heldServe{reached: make(chan struct{}, 8), returned: make(chan struct{}, 8), release: sync.OnceFunc(func() { close(start) })}
	serveListener = func(server *http.Server, ln net.Listener) error {
		h.reached <- struct{}{}
		<-start
		defer func() { h.returned <- struct{}{} }()
		return serve(server, ln)
	}
	t.Cleanup(func() {
		h.release()
		serveListener = serve
	})
	return h
}

func awaitSignal(t *testing.T, signal <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// A daemon stopped before it serves removes its socket while it still holds
// the lock, and a Serve that starts after that leaves the next daemon's alone.
func TestDaemonStoppedBeforeItServesRemovesItsSocket(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	socket, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	held := holdServe(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- s.serve(ctx) }()
	awaitSignal(t, held.reached, "the daemon to start serving")
	require.FileExists(t, socket)

	begun, finish := holdTeardown(t, hostedSession(t, s))
	cancel()
	awaitSignal(t, begun, "the session's teardown")
	require.NoFileExists(t, socket)
	locked, err := appdirs.ProbeFileLock(socket)
	require.NoError(t, err)
	require.True(t, locked, "the lock is free before the session is torn down")
	finish()
	awaitServed(t, served, "the daemon did not exit")

	next, unlock, err := claimDaemonSocket(t.Context(), socket)
	require.NoError(t, err)
	t.Cleanup(unlock)
	t.Cleanup(func() { _ = next.Close() })
	held.release()
	awaitSignal(t, held.returned, "the late Serve to return")
	require.True(t, socketAccepting(t.Context(), socket), "the late Serve removed the next daemon's socket")
}

// A daemon can hand over and exit before it serves. Its peer socket goes, and
// the socket it handed over stays with the successor.
func TestHandoverBeforeTheOldDaemonServesRemovesOnlyItsPeerSocket(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	held := holdServe(t)
	s, socket, served := serveUpdatableDaemon(t, t.Context())
	// The socket accepts while the daemon still has a umask that would keep the copy made below from running.
	awaitSignal(t, held.reached, "the daemon to start serving")
	peer, err := peerSocketPath(os.Getpid())
	require.NoError(t, err)

	successor := updateDaemonBinary(t, s)
	awaitServed(t, served, "the old daemon did not exit with nothing to hand over")
	require.NoFileExists(t, peer)
	held.release()
	for _, which := range []string{"first", "second"} {
		awaitSignal(t, held.returned, "Serve to return on the "+which+" of the daemon's socket and its peer socket")
	}
	require.FileExists(t, socket)
	status, err := DaemonStatus(t.Context())
	require.NoError(t, err)
	require.Equal(t, successor, status.Pid)
}

// A daemon process that took over two sockets and is stopped before it serves
// either removes both.
func TestSuccessorStoppedBeforeItServesRemovesEverySocket(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	socket, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	require.NoError(t, appdirs.EnsureParent(socket))
	alias := filepath.Join(filepath.Dir(socket), "code-alias.sock")
	var listeners []net.Listener
	for _, path := range []string{socket, alias} {
		ln, err := listenOwnerOnly(t.Context(), path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = ln.Close() })
		listeners = append(listeners, ln)
	}
	unlinkOnClose(listeners, false)
	files, err := inheritableSockets(listeners)
	require.NoError(t, err)
	defer closeFiles(files)
	exe, err := os.Executable()
	require.NoError(t, err)
	t.Setenv(handoffTestDaemonEnv, "1")
	t.Setenv(handoffTestServeHeldEnv, "1")
	var daemon int
	exited, err := spawnSuccessor(t.Context(), exe, os.Environ(), hostkey.Current(), files, func(pid int) error {
		daemon = pid
		return nil
	})
	require.NoError(t, err)
	running := true
	t.Cleanup(func() {
		if running {
			_ = syscall.Kill(daemon, syscall.SIGKILL)
		}
	})

	require.NoError(t, syscall.Kill(daemon, syscall.SIGTERM))
	awaitServed(t, exited, "the daemon did not exit")
	running = false
	require.NoFileExists(t, socket)
	require.NoFileExists(t, alias)
}

// A daemon takes its socket back when its successor dies. One that is already
// past closing its sockets closes that one too.
func TestSocketTakenBackAfterShutdownIsClosed(t *testing.T) {
	setShortStateDir(t)
	socket, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	require.NoError(t, appdirs.EnsureParent(socket))
	holdServe(t)
	server := &socketServer{}
	main := &mainListener{socket: socket, serve: func(dl *daemonListener) { server.start(dl, nil) }}
	require.NoError(t, server.Shutdown(t.Context()))
	require.NoError(t, main.relisten(t.Context()))
	require.NoFileExists(t, socket)
}

// A dial fails once its context is done, whoever listens, so a daemon that is
// stopping must not take a socket for a dead daemon's over it.
func TestStoppingDaemonLeavesALiveDaemonsSocket(t *testing.T) {
	done, cancel := context.WithCancel(t.Context())
	cancel()
	for name, take := range map[string]func(socket string) error{
		"taking its socket back": func(socket string) error {
			main := &mainListener{socket: socket, serve: func(dl *daemonListener) { _ = dl.Close() }}
			return main.relisten(done)
		},
		"claiming another socket": func(socket string) error {
			ln, unlock, err := claimDaemonSocket(done, socket)
			if err == nil {
				_ = ln.Close()
				unlock()
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			setShortStateDir(t)
			socket, err := DaemonSocketPath()
			if err != nil {
				t.Skipf("socket path unusable in this environment: %v", err)
			}
			require.NoError(t, appdirs.EnsureParent(socket))
			live, err := listenOwnerOnly(t.Context(), socket)
			require.NoError(t, err)
			t.Cleanup(func() { _ = live.Close() })

			require.ErrorIs(t, take(socket), context.Canceled)
			require.True(t, socketAccepting(t.Context(), socket), "the live daemon's socket is gone")
			locked, err := appdirs.ProbeFileLock(socket)
			require.NoError(t, err)
			require.False(t, locked, "the lock is still held")
		})
	}
}

// leaveDeadSocket leaves the file of a daemon that was killed at socket.
func leaveDeadSocket(t *testing.T, socket string) {
	t.Helper()
	require.NoError(t, appdirs.EnsureParent(socket))
	dead, err := listenOwnerOnly(t.Context(), socket)
	require.NoError(t, err)
	unlinkOnClose([]net.Listener{dead}, false)
	require.NoError(t, dead.Close())
}

// A daemon that is stopping leaves the socket of a successor that died, and the
// next daemon removes it.
func TestDeadSuccessorsSocketIsLeftToTheNextDaemon(t *testing.T) {
	setShortStateDir(t)
	socket, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	leaveDeadSocket(t, socket)

	done, cancel := context.WithCancel(t.Context())
	cancel()
	main := &mainListener{socket: socket, serve: func(dl *daemonListener) { _ = dl.Close() }}
	require.ErrorIs(t, main.relisten(done), context.Canceled)
	require.FileExists(t, socket)

	next, unlock, err := claimDaemonSocket(t.Context(), socket)
	require.NoError(t, err)
	t.Cleanup(unlock)
	t.Cleanup(func() { _ = next.Close() })
	require.True(t, socketAccepting(t.Context(), socket))
}

// A daemon stopped before it has its socket ends without an error, also when a
// dead daemon's file is in the way or another daemon holds the lock.
func TestDaemonStoppedAsItStartsEndsWithoutAnError(t *testing.T) {
	for name, held := range map[string]bool{"a dead daemon's file": false, "the lock is held": true} {
		t.Run(name, func(t *testing.T) {
			setTestHome(t)
			setShortStateDir(t)
			socket, err := DaemonSocketPath()
			if err != nil {
				t.Skipf("socket path unusable in this environment: %v", err)
			}
			leaveDeadSocket(t, socket)
			if held {
				unlock, err := appdirs.AcquireFileLock(socket)
				require.NoError(t, err)
				t.Cleanup(unlock)
			}
			done, cancel := context.WithCancel(t.Context())
			cancel()

			require.NoError(t, newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test").serve(done))
			require.FileExists(t, socket)
			locked, err := appdirs.ProbeFileLock(socket)
			require.NoError(t, err)
			require.Equal(t, held, locked)
		})
	}
}

// Only a stop ends a daemon without an error: one that can't start says why.
func TestDaemonSaysThatAnotherServesItsSocket(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	socket, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	require.NoError(t, appdirs.EnsureParent(socket))
	live, err := listenOwnerOnly(t.Context(), socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = live.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	err = newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test").serve(ctx)

	require.EqualError(t, err, "another daemon is already serving "+socket)
	require.True(t, socketAccepting(t.Context(), socket))
}

// Deleting the file is advice for a socket whose permissions keep this user out,
// not for one a sandbox keeps every process in it from.
func TestOnlyASocketOfAnotherUserIsToBeDeleted(t *testing.T) {
	for errno, advised := range map[syscall.Errno]bool{syscall.EACCES: true, syscall.EPERM: false} {
		err := socketNotStale("/s.sock", &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", errno)})
		require.ErrorIs(t, err, errno)
		require.Equal(t, advised, strings.Contains(err.Error(), "delete the file"), "%v", err)
	}
}

// The socket of another user's daemon can't be dialed, and the lock doesn't show
// that it is alive: a daemon that was handed the socket serves it before it has the lock.
func TestSocketThisUserMayNotOpenStays(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may open every socket")
	}
	for name, take := range map[string]func(socket string) error{
		"starting": func(socket string) error {
			ln, unlock, err := claimDaemonSocket(t.Context(), socket)
			if err == nil {
				_ = ln.Close()
				unlock()
			}
			return err
		},
		"taking its socket back": func(socket string) error {
			main := &mainListener{socket: socket, serve: func(dl *daemonListener) { _ = dl.Close() }}
			return main.relisten(t.Context())
		},
	} {
		t.Run(name, func(t *testing.T) {
			setShortStateDir(t)
			socket, err := DaemonSocketPath()
			if err != nil {
				t.Skipf("socket path unusable in this environment: %v", err)
			}
			require.NoError(t, appdirs.EnsureParent(socket))
			live, err := listenOwnerOnly(t.Context(), socket)
			require.NoError(t, err)
			t.Cleanup(func() { _ = live.Close() })
			require.NoError(t, os.Chmod(socket, 0))

			err = take(socket)

			require.NoError(t, os.Chmod(socket, 0o600), "the live daemon's socket is gone")
			require.True(t, socketAccepting(t.Context(), socket))
			require.ErrorIs(t, err, fs.ErrPermission)
			require.ErrorContains(t, err, "check socket "+socket)
			require.ErrorContains(t, err, "stop the daemon that made it, such as one started with sudo, and if this error comes back, delete the file")
		})
	}
}
