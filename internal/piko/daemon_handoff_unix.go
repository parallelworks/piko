//go:build !windows

package piko

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/process"
	"github.com/parallelworks/piko/serverapi"
	"golang.org/x/sys/unix"
)

const handoffSupported = true

// takeover is what a successor inherits from the daemon handing over to it.
type takeover struct {
	listener net.Listener
	// socket is the path the listener is bound to, which this daemon serves
	// whatever its own machine key would name it.
	socket string
	// aliases are the other sockets the daemon handing over answered on.
	aliases []net.Listener
	ready   *os.File
}

// inheritTakeover returns the sockets a daemon handing over passed this one,
// or nil for a daemon started fresh. The socket is fd 3, the pipe the
// successor reports ready on fd 4, and the aliases follow from fd 5.
func inheritTakeover() (*takeover, error) {
	want, ok := env.TakeDaemonTakeover()
	if !ok {
		return nil, nil
	}
	ready := os.NewFile(4, "takeover ready")
	aliases, err := parseTakeover(want)
	if err != nil {
		_ = ready.Close()
		return nil, err
	}
	ln, err := inheritedListener(3)
	if err != nil {
		_ = ready.Close()
		return nil, err
	}
	t := &takeover{listener: ln, socket: ln.Addr().String(), ready: ready}
	for i := range aliases {
		alias, err := inheritedListener(uintptr(5 + i))
		if err != nil {
			_ = ready.Close()
			return nil, err
		}
		t.aliases = append(t.aliases, alias)
	}
	return t, nil
}

// takeoverValue is what DaemonTakeover carries to a successor passed that many
// alias sockets: the protocol, then their number when there are any. A build
// that knows nothing of aliases reads that as another protocol and refuses
// the handoff, so it never holds a socket it would not answer on.
func takeoverValue(aliases int) string {
	value := strconv.Itoa(serverapi.ProtocolVersion)
	// Keep the same key so even an older pw rejects a standalone daemon's sockets.
	if appdirs.Standalone() {
		value = "piko:" + value
	}
	if aliases > 0 {
		value += "+" + strconv.Itoa(aliases)
	}
	return value
}

// parseTakeover reads takeoverValue: the number of aliases passed, or why
// this build cannot take over.
func parseTakeover(value string) (aliases int, err error) {
	protocol, passed, found := strings.Cut(value, "+")
	if want := takeoverValue(0); protocol != want {
		return 0, fmt.Errorf("the daemon handing over uses takeover protocol %q, this build %q", protocol, want)
	}
	if !found {
		return 0, nil
	}
	if aliases, err = strconv.Atoi(passed); err != nil || aliases < 1 {
		return 0, fmt.Errorf("the daemon handing over passed %q sockets", passed)
	}
	return aliases, nil
}

// inheritedListener is the listening socket passed as fd, which this daemon
// unlinks when it stops serving it.
func inheritedListener(fd uintptr) (net.Listener, error) {
	file := os.NewFile(fd, "daemon socket")
	defer file.Close()
	ln, err := net.FileListener(file)
	if err != nil {
		return nil, err
	}
	if listener, ok := ln.(*net.UnixListener); ok {
		listener.SetUnlinkOnClose(true)
	}
	return ln, nil
}

func (t *takeover) signalReady() {
	_, _ = t.ready.Write([]byte{'\n'})
	_ = t.ready.Close()
}

// inheritableSocket dups ln for a child to inherit. ln.File would clear
// O_NONBLOCK once the child starts, on the listener too, since a dup shares it,
// and Accept would then wait in the kernel where Close cannot interrupt it.
func inheritableSocket(ln net.Listener) (*os.File, error) {
	listener, ok := ln.(*net.UnixListener)
	if !ok {
		return nil, errors.New("the daemon socket is not a unix socket")
	}
	raw, err := listener.SyscallConn()
	if err != nil {
		return nil, err
	}
	var dup int
	var dupErr error
	if err := raw.Control(func(fd uintptr) {
		dup, dupErr = unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 0)
	}); err != nil {
		return nil, err
	}
	if dupErr != nil {
		return nil, dupErr
	}
	return os.NewFile(uintptr(dup), "daemon socket"), nil
}

// startSuccessor starts a daemon from exe on ln and aliases and waits until it
// serves; exited reports when it ends.
func startSuccessor(ctx context.Context, exe string, ln net.Listener, aliases []net.Listener) (exited <-chan error, err error) {
	var sockets []*os.File
	defer func() {
		for _, socket := range sockets {
			socket.Close()
		}
	}()
	for _, listener := range append([]net.Listener{ln}, aliases...) {
		socket, err := inheritableSocket(listener)
		if err != nil {
			return nil, err
		}
		sockets = append(sockets, socket)
	}
	readyR, readyW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer readyR.Close()
	logFile, logPath, err := openDaemonLog()
	if err != nil {
		readyW.Close()
		return nil, err
	}
	defer logFile.Close()

	// The successor outlives this daemon.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), exe, daemonRunArgs()...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = append(os.Environ(), env.DaemonTakeover+"="+takeoverValue(len(aliases)), env.DaemonHostKey+"="+hostKey())
	cmd.ExtraFiles = append([]*os.File{sockets[0], readyW}, sockets[1:]...)
	cmd.SysProcAttr = process.DaemonSysProcAttr()
	err = cmd.Start()
	readyW.Close()
	if err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ready := make(chan error, 1)
	go func() {
		var b [1]byte
		_, err := readyR.Read(b[:])
		ready <- err
	}()
	select {
	case err = <-ready:
		if err == nil {
			return done, nil
		}
	case <-time.After(handoffReadyTimeout):
		err = errors.New("timed out")
	}
	_ = cmd.Process.Kill()
	if waitErr := <-done; waitErr != nil {
		err = waitErr
	}
	return nil, fmt.Errorf("the updated daemon did not start (%w); check %s", err, logPath)
}

// refusedBuild is the pw the daemon won't hand over to, held open: freed, its
// inode number could go to a later update (ext4 reuses them), which would then
// read as refused and never be handed over to.
type refusedBuild struct {
	mu   sync.Mutex
	file *os.File
	info os.FileInfo
}

// refuse remembers the build now at path in place of the one before.
func (r *refusedBuild) refuse(path string) {
	var info os.FileInfo
	file, err := os.Open(path)
	if err == nil {
		info, err = file.Stat()
	} else {
		// A pw this user can run but not read can't be held, so it is known by its inode number alone.
		info, err = os.Stat(path)
	}
	if err != nil {
		if file != nil {
			_ = file.Close()
		}
		return
	}
	r.hold(file, info)
}

// at reports that the file at path is the refused build.
func (r *refusedBuild) at(path string) bool {
	// Stat under the lock, so the build compared with is still held.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.info == nil {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && os.SameFile(info, r.info)
}

// hold makes file, known by info, the refused build, letting go of the one before.
func (r *refusedBuild) hold(file *os.File, info os.FileInfo) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file != nil {
		_ = r.file.Close()
	}
	r.file, r.info = file, info
}

func (r *refusedBuild) release() { r.hold(nil, nil) }
