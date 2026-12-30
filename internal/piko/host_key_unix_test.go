//go:build !windows

package piko

import (
	"context"
	"encoding/json"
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

// daemonReporting answers a daemon's status as pid on host.
func daemonReporting(pid int, host string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(serverapi.Status{ProtocolVersion: serverapi.ProtocolVersion, Pid: pid, Hostname: host})
	})
}

// socketNamed is the daemon socket a machine named key serves.
func socketNamed(t *testing.T, key string) string {
	t.Helper()
	path, err := daemonSocketPathFor(key)
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	return path
}

// A daemon an older build started serves the socket named after the hostname
// until it stops, so clients still reach it rather than starting a second
// daemon beside it, and `daemon stop` waits for it.
func TestClientsReachTheDaemonAnOlderBuildStarted(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "mac-0123456789ab", "MacBook-Pro-2.local")
	serveUnix(t, socketNamed(t, "MacBook-Pro-2.local"), daemonReporting(4242, "MacBook-Pro-2.local"))

	status, err := DaemonStatus(t.Context())
	if err != nil || status.Pid != 4242 {
		t.Fatalf("DaemonStatus() = %+v, %v; want the older build's daemon", status, err)
	}
	if daemonFullyStopped(t.Context()) {
		t.Fatal("the older build's daemon read as stopped while it answers")
	}
}

// Linux names the daemon socket after the hostname, so a machine renamed
// under its daemon looks for it under the new name. Clients find it by asking
// the sockets in the state dir who answers, rather than starting a second
// daemon on the same store. A socket another login node sharing the home
// bound refuses the connection, and a daemon in a container sharing the state
// dir reports its own hostname, so neither is taken for this machine's.
func TestClientsFindTheDaemonOfARenamedMachine(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "node-new", "node-new")

	otherNode := socketNamed(t, "login2")
	if err := os.MkdirAll(filepath.Dir(otherNode), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", otherNode)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()
	serveUnix(t, socketNamed(t, "container"), daemonReporting(1111, "container"))
	if status, err := DaemonStatus(t.Context()); status != nil || !daemonUnreachable(err) {
		t.Fatalf("DaemonStatus() = %+v, %v; want no daemon found here, so that one is started", status, err)
	}

	serveUnix(t, socketNamed(t, "node-old"), daemonReporting(4242, "node-new"))
	status, err := DaemonStatus(t.Context())
	if err != nil || status.Pid != 4242 {
		t.Fatalf("DaemonStatus() = %+v, %v; want the daemon started under the machine's old name", status, err)
	}
	if daemonFullyStopped(t.Context()) {
		t.Fatal("the renamed machine's daemon read as stopped while it answers")
	}
}

// A daemon found under another name that then cannot be connected to is still
// this machine's, so the dial fails as it would on a socket the client names
// rather than as no daemon, which would have a second one started.
func TestDialKeepsTheErrorOfADaemonFoundUnderAnotherName(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root connects to a socket whatever its mode")
	}
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "node-new", "node-new")
	stray := socketNamed(t, "node-old")
	serveUnix(t, stray, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = os.Chmod(stray, 0)
		daemonReporting(4242, "node-new").ServeHTTP(w, r)
	}))

	conn, err := dialDaemon(t.Context())
	if err == nil {
		_ = conn.Close()
	}
	if err == nil || daemonUnreachable(err) {
		t.Fatalf("dialDaemon() = %v; want the error of the daemon found, not no daemon", err)
	}
}

// End to end with a daemon: it reports the hostname the machine has now, which
// is how a client on a renamed machine knows the daemon it finds is its own,
// and `daemon stop` there stops it and returns once its lock is free.
func TestARenamedMachineKeepsAndStopsItsDaemon(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "node-old", "node-old")
	old := socketNamed(t, "node-old")
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	served := make(chan error, 1)
	go func() { served <- s.serve(t.Context()) }()
	testwait.Within(t, 5*time.Second, "the daemon serves", func() bool { return socketAccepting(t.Context(), old) })
	// An answer puts the daemon's reads of the machine's name before the change below, which a connection alone
	// doesn't. It is asked once: a request that gives up stays queued on the socket, and the daemon would read the
	// name for it later.
	if _, ok := askDaemon[serverapi.Status](t.Context(), old, "/v1/status"); !ok {
		t.Fatal("the daemon did not answer")
	}

	setMachine(t, "node-new", "node-new")
	status, err := DaemonStatus(t.Context())
	if err != nil || status.Pid != os.Getpid() {
		t.Fatalf("DaemonStatus() = %+v, %v; want the daemon started before the rename", status, err)
	}

	stopped, err := shutdownDaemon(t.Context())
	if !stopped || err != nil {
		t.Fatalf("shutdownDaemon() = %v, %v; want the daemon stopped", stopped, err)
	}
	if held, err := appdirs.ProbeFileLock(old); err != nil || held {
		t.Fatalf("stop returned with the daemon's lock held=%v (%v)", held, err)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the daemon did not exit")
	}
}

// A daemon unlinks its socket as it starts to stop and holds its lock until
// its sessions are torn down. `daemon stop` waits on that lock for a daemon it
// found under another name too, where it would no longer find the socket.
func TestStopWaitsOutADaemonFoundUnderAnotherName(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "node-new", "node-new")
	wait := daemonExitWait
	daemonExitWait = 500 * time.Millisecond
	t.Cleanup(func() { daemonExitWait = wait })

	stray := socketNamed(t, "node-old")
	stopping := make(chan struct{})
	mux := http.NewServeMux()
	mux.Handle("GET /v1/status", daemonReporting(4242, "node-new"))
	mux.HandleFunc("POST /v1/shutdown", func(http.ResponseWriter, *http.Request) { close(stopping) })
	server := serveUnix(t, stray, mux)
	go func() {
		select {
		case <-stopping:
			_ = server.Shutdown(context.WithoutCancel(t.Context()))
		case <-t.Context().Done():
		}
	}()
	unlock, err := appdirs.AcquireFileLock(stray)
	if err != nil {
		t.Fatal(err)
	}

	stopped, err := shutdownDaemon(t.Context())
	if stopped || err == nil || socketAccepting(t.Context(), stray) {
		t.Fatalf("shutdownDaemon() = %v, %v with its socket accepting %v; want it still waiting on the lock of a daemon whose socket is gone",
			stopped, err, socketAccepting(t.Context(), stray))
	}
	unlock()
	if err := awaitDaemonExit(t.Context()); err != nil {
		t.Fatalf("stop should be done once the daemon releases its lock: %v", err)
	}
}
