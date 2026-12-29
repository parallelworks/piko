//go:build !windows

package piko

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/hostkey"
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
	sockets, err := inheritableSockets(append([]net.Listener{ln}, aliases...))
	if err != nil {
		return nil, err
	}
	defer closeFiles(sockets)
	return spawnSuccessor(ctx, exe, os.Environ(), hostkey.Current(), sockets, nil)
}

func inheritableSockets(listeners []net.Listener) ([]*os.File, error) {
	var sockets []*os.File
	for _, listener := range listeners {
		socket, err := inheritableSocket(listener)
		if err != nil {
			closeFiles(sockets)
			return nil, err
		}
		sockets = append(sockets, socket)
	}
	return sockets, nil
}

func closeFiles(files []*os.File) {
	for _, file := range files {
		_ = file.Close()
	}
}

func spawnSuccessor(ctx context.Context, exe string, environ []string, key string, sockets []*os.File, started func(pid int) error) (<-chan error, error) {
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
	cmd.Env = append(slices.Clip(environ), env.DaemonTakeover+"="+takeoverValue(len(sockets)-1), env.DaemonHostKey+"="+key)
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
	if started != nil {
		err = started(cmd.Process.Pid)
	}
	if err == nil {
		select {
		case err = <-ready:
			if err == nil {
				return done, nil
			}
		case <-time.After(handoffReadyTimeout):
			err = errors.New("timed out")
		}
	}
	_ = cmd.Process.Kill()
	if waitErr := <-done; waitErr != nil {
		err = waitErr
	}
	return nil, fmt.Errorf("the daemon from %s did not start (%w); check %s", exe, err, logPath)
}

func (req *successorRequest) start(ctx context.Context, ln net.Listener, aliases []net.Listener) (<-chan error, error) {
	if err := req.hijack(); err != nil {
		return nil, err
	}
	conn, ok := req.conn.(*net.UnixConn)
	if !ok {
		return nil, errors.New("the connection can't carry sockets")
	}
	_ = conn.SetDeadline(time.Now().Add(2 * handoffReadyTimeout))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()
	fmt.Fprintf(req.rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: %s\r\n%s: %s\r\n%s: %s\r\n\r\n",
		successorUpgrade, takeoverHeader, takeoverValue(len(aliases)), hostKeyHeader, hostkey.Current())
	if err := req.rw.Flush(); err != nil {
		return nil, err
	}
	if _, err := req.readLine(successorSend); err != nil {
		return nil, err
	}
	if err := sendSockets(conn, append([]net.Listener{ln}, aliases...)); err != nil {
		return nil, err
	}
	started, err := req.readLine(successorStarted)
	if err != nil {
		return nil, err
	}
	pid, err := strconv.Atoi(started)
	if err != nil || pid <= 0 {
		return nil, fmt.Errorf("the client started pid %q", started)
	}
	if _, err := req.readLine(successorReady); err != nil {
		if !errors.Is(err, errClientDaemonFailed) {
			_ = unix.Kill(pid, unix.SIGKILL)
		}
		return nil, err
	}
	return watchSuccessor(ctx, pid), nil
}

func sendSockets(conn *net.UnixConn, listeners []net.Listener) error {
	sockets, err := inheritableSockets(listeners)
	if err != nil {
		return err
	}
	defer closeFiles(sockets)
	fds := make([]int, len(sockets))
	for i, socket := range sockets {
		fds[i] = int(socket.Fd())
	}
	_, _, err = conn.WriteMsgUnix([]byte{0}, unix.UnixRights(fds...), nil)
	return err
}

func receiveSockets(conn *net.UnixConn, n int) ([]*os.File, error) {
	oob := make([]byte, unix.CmsgSpace(4*n))
	_, oobn, _, _, err := conn.ReadMsgUnix(make([]byte, 1), oob)
	if err != nil {
		return nil, err
	}
	messages, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return nil, err
	}
	var sockets []*os.File
	for _, message := range messages {
		fds, err := unix.ParseUnixRights(&message)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			unix.CloseOnExec(fd)
			sockets = append(sockets, os.NewFile(uintptr(fd), "daemon socket"))
		}
	}
	if len(sockets) != n {
		closeFiles(sockets)
		return nil, fmt.Errorf("the daemon passed %d sockets, not %d", len(sockets), n)
	}
	return sockets, nil
}

type successorSpawner func(ctx context.Context, exe string, environ []string, key string, sockets []*os.File, started func(pid int) error) (<-chan error, error)

func takeOverDaemon(ctx context.Context) error {
	return takeOverDaemonWith(ctx, spawnSuccessor)
}

func takeOverDaemonWith(ctx context.Context, spawn successorSpawner) error {
	exe, err := host.Current().Executable()
	if err != nil {
		return err
	}
	dialed, err := dialDaemon(ctx)
	if err != nil {
		return err
	}
	defer dialed.Close()
	conn, ok := dialed.(*net.UnixConn)
	if !ok {
		return errors.New("the daemon's socket can't carry sockets")
	}
	_ = conn.SetDeadline(time.Now().Add(4 * handoffReadyTimeout))
	body, err := json.Marshal(successorBody{Executable: exe, Backends: backends.Names()})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://daemon/v1/daemon/successor", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", successorUpgrade)
	if err := req.Write(conn); err != nil {
		return err
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer resp.Body.Close()
		return errors.New(decodeDaemonError(resp))
	}
	aliases, err := parseTakeover(resp.Header.Get(takeoverHeader))
	if err != nil {
		return err
	}
	if reader.Buffered() > 0 {
		return errors.New("the daemon sent more than it was asked for")
	}
	if _, err := io.WriteString(conn, successorSend+"\n"); err != nil {
		return err
	}
	sockets, err := receiveSockets(conn, 1+aliases)
	if err != nil {
		return err
	}
	defer closeFiles(sockets)
	announce := func(pid int) error {
		_, err := fmt.Fprintf(conn, "%s %d\n", successorStarted, pid)
		return err
	}
	if _, err := spawn(ctx, exe, process.DaemonEnv(ctx), resp.Header.Get(hostKeyHeader), sockets, announce); err != nil {
		_, _ = io.WriteString(conn, successorFailed+"\n")
		return err
	}
	if _, err := io.WriteString(conn, successorReady+"\n"); err != nil {
		return err
	}
	answer, err := reader.ReadString('\n')
	if err != nil {
		return fmt.Errorf("the daemon did not say it handed over: %w", err)
	}
	if answer = strings.TrimSuffix(answer, "\n"); answer != successorTookOver {
		return fmt.Errorf("the daemon did not hand over: it said %q", answer)
	}
	return nil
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

func (req *successorRequest) hijack() error {
	hijacker, ok := req.w.(http.Hijacker)
	if !ok {
		return errors.New("the connection can't carry sockets")
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return err
	}
	req.conn, req.rw = conn, rw
	return nil
}

var errClientDaemonFailed = errors.New("the daemon the client started did not start, and the client stopped it")

func (req *successorRequest) readLine(want string) (string, error) {
	line, err := req.rw.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("the client went away before it said %q: %w", want, err)
	}
	word, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
	if word == successorFailed {
		return "", errClientDaemonFailed
	}
	if word != want {
		return "", fmt.Errorf("the client said %q, not %q", word, want)
	}
	return rest, nil
}

func watchSuccessor(ctx context.Context, pid int) <-chan error {
	exited := make(chan error, 1)
	ticker := time.NewTicker(handoffCheckInterval)
	go func() {
		defer close(exited)
		defer ticker.Stop()
		for process.Alive(pid) {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
		exited <- fmt.Errorf("pid %d is gone", pid)
	}()
	return exited
}
