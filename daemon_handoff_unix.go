//go:build !windows

package code

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/internal/env"
	"golang.org/x/sys/unix"
)

const handoffSupported = true

// takeover is what a successor inherits from the daemon handing over to it.
type takeover struct {
	listener net.Listener
	// socket is the path the listener is bound to, which this daemon serves
	// whatever its own machine key would name it.
	socket string
	ready  *os.File
}

// inheritTakeover returns the socket a daemon handing over passed this one,
// or nil for a daemon started fresh. The socket is fd 3, and the pipe the
// successor reports ready on fd 4.
func inheritTakeover() (*takeover, error) {
	want, ok := env.TakeDaemonTakeover()
	if !ok {
		return nil, nil
	}
	file := os.NewFile(3, "daemon socket")
	ready := os.NewFile(4, "takeover ready")
	defer file.Close()
	if want != strconv.Itoa(serverapi.ProtocolVersion) {
		_ = ready.Close()
		return nil, fmt.Errorf("the daemon handing over speaks protocol v%s, this build v%d", want, serverapi.ProtocolVersion)
	}
	ln, err := net.FileListener(file)
	if err != nil {
		_ = ready.Close()
		return nil, err
	}
	if listener, ok := ln.(*net.UnixListener); ok {
		listener.SetUnlinkOnClose(true)
	}
	return &takeover{listener: ln, socket: ln.Addr().String(), ready: ready}, nil
}

func (t *takeover) signalReady() {
	_, _ = t.ready.Write([]byte{'\n'})
	_ = t.ready.Close()
}

// inheritableSocket dups ln for a child to inherit. ln.File would clear
// O_NONBLOCK once the child starts, on the listener too, since a dup shares it,
// and Accept would then wait in the kernel where Close cannot interrupt it.
func inheritableSocket(ln *net.UnixListener) (*os.File, error) {
	raw, err := ln.SyscallConn()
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

// startSuccessor starts a daemon from exe on ln and waits until it serves;
// exited reports when it ends.
func startSuccessor(ctx context.Context, exe string, ln net.Listener) (exited <-chan error, err error) {
	listener, ok := ln.(*net.UnixListener)
	if !ok {
		return nil, errors.New("the daemon socket is not a unix socket")
	}
	socket, err := inheritableSocket(listener)
	if err != nil {
		return nil, err
	}
	defer socket.Close()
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
	cmd.Env = append(os.Environ(), env.DaemonTakeover+"="+strconv.Itoa(serverapi.ProtocolVersion), env.DaemonHostKey+"="+hostKey())
	cmd.ExtraFiles = []*os.File{socket, readyW}
	cmd.SysProcAttr = daemonSysProcAttr()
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
