package piko

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// setShortStateDir points XDG_STATE_HOME at the shortest temp dir available:
// the socket path must fit sun_path, and the TMPDIR that t.TempDir builds on
// is long enough on macOS to push it over.
func setShortStateDir(t *testing.T) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "pw")
	if err != nil {
		if dir, err = os.MkdirTemp("", "pw"); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("XDG_STATE_HOME", dir)
}

// serveOnDaemonSocket answers on this machine's daemon socket with handler, in a state directory of its own.
func serveOnDaemonSocket(t *testing.T, handler http.Handler) {
	t.Helper()
	setShortStateDir(t)
	socketPath, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	if err := appdirs.EnsureParent(socketPath); err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socketPath)
	if err != nil {
		t.Skipf("cannot bind test socket: %v", err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(ln) }()
	// Close leaves a listener open that Serve hasn't registered yet.
	t.Cleanup(func() { _, _ = server.Close(), ln.Close() })
}

// The socket lock is the daemon's liveness signal: held from before the bind
// until after every session is torn down, so `daemon stop` and a successor's
// stale-socket pass wait out SessionEnd hooks and lease releases rather than
// racing them. Waiting on the socket alone reports success the moment the
// listener closes, which is before teardown even starts.
func TestServeHoldsSocketLockUntilShutdownComplete(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	socketPath, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}

	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- s.serve(ctx) }()

	// The socket accepts before Serve registers it, and until then a shutdown
	// leaves it open. An answer shows that Serve has it.
	testwait.Within(t, 5*time.Second, "the daemon answers", func() bool {
		_, err := DaemonStatus(t.Context())
		return err == nil
	})
	if held, err := appdirs.ProbeFileLock(socketPath); err != nil || !held {
		t.Fatalf("a serving daemon must hold its socket lock (held=%v err=%v)", held, err)
	}
	if daemonFullyStopped(t.Context()) {
		t.Fatal("a serving daemon must not read as stopped")
	}

	// A hosted session gives the shutdown real teardown work — a lease that
	// must be released before the lock frees.
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{
		Workspace: t.TempDir(), Model: "o:p/m",
	}, false, false)
	if err != nil {
		t.Fatal(err)
	}

	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve never returned after shutdown")
	}
	// The lock frees only after shutdownAll, so at this point the session's
	// lease must already be gone: a `stop` unblocked by the lock can never see
	// a leftover live lease.
	if _, ok := ReadSessionLease(ls.id); ok {
		t.Error("the session's lease must be released before the lock frees")
	}
	if held, err := appdirs.ProbeFileLock(socketPath); err != nil || held {
		t.Fatalf("the lock must be free once teardown completes (held=%v err=%v)", held, err)
	}
	if !daemonFullyStopped(t.Context()) {
		held, err := appdirs.ProbeFileLock(socketPath)
		t.Fatalf("a fully stopped daemon must read as stopped (accepting=%v held=%v err=%v)", socketAccepting(t.Context(), socketPath), held, err)
	}
}

// stop's wait must key on the daemon's socket lock, not just the socket: the
// listener unlinks at the start of shutdown while sessions are still tearing
// down, and returning then lets `stop && start` overlap the two daemons.
func TestAwaitDaemonExitWaitsForTeardown(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	socketPath, err := DaemonSocketPath()
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}

	old := daemonExitWait
	daemonExitWait = 500 * time.Millisecond
	t.Cleanup(func() { daemonExitWait = old })

	// Socket gone, lock held: a daemon mid-teardown.
	if err := appdirs.EnsureParent(socketPath); err != nil {
		t.Fatal(err)
	}
	unlock, err := appdirs.AcquireFileLock(socketPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := awaitDaemonExit(t.Context()); err == nil {
		t.Fatal("stop must not report success while the daemon still holds its lock")
	}

	unlock()
	if err := awaitDaemonExit(t.Context()); err != nil {
		t.Fatalf("stop should succeed once the lock is released: %v", err)
	}
}

// A state dir removed under a running daemon leaves no lock a successor could contend for, so stop is done.
func TestAwaitDaemonExitWithTheStateDirGone(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	t.Setenv("XDG_STATE_HOME", filepath.Join(os.Getenv("XDG_STATE_HOME"), "gone"))
	old := daemonExitWait
	daemonExitWait = 500 * time.Millisecond
	t.Cleanup(func() { daemonExitWait = old })
	if err := awaitDaemonExit(t.Context()); err != nil {
		t.Fatalf("stop with the state dir gone = %v, want done", err)
	}
}
