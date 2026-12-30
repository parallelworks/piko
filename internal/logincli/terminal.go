// Package logincli runs another program's own sign-in command in a terminal a remote client can show and type in.
package logincli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const outputLimit = 64 << 10

// startTries is how often Start tries to start a command that is refused its terminal. On Linux and macOS, a
// process that leads a session without a terminal takes a new one as its own when it opens it before the command does.
const startTries = 3

// process is a sign-in command attached to a terminal.
type process interface {
	Read([]byte) (int, error)
	Write([]byte) (int, error)
	Resize(columns, rows uint16) error
	Close() error
	Wait() (exitCode int, err error)
}

type State struct {
	Data     []byte
	Offset   int64
	Next     int64
	Finished bool
	ExitCode int
	Err      error
}

type Terminal struct {
	mu         sync.Mutex
	output     []byte
	offset     int64
	finished   bool
	exitCode   int
	err        error
	changed    chan struct{}
	done       chan struct{}
	terminal   process
	terminalMu sync.Mutex
	writeMu    sync.Mutex
	closed     bool
	cancel     context.CancelFunc
}

// Start opens a terminal and runs the command build returns in it, from the user's home directory, until ctx ends. build makes the command with the context it is given, which Close ends; it is called again for each try, as a command can't be started twice.
func Start(ctx context.Context, columns, rows uint16, build func(context.Context) (*exec.Cmd, error)) (*Terminal, error) {
	if err := checkSize(columns, rows); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	terminal, err := startCommand(ctx, build, func(cmd *exec.Cmd) (process, error) {
		return startProcess(ctx, cmd, columns, rows)
	})
	if err != nil {
		cancel()
		return nil, err
	}
	login := &Terminal{
		output: make([]byte, 0, outputLimit), changed: make(chan struct{}), done: make(chan struct{}),
		terminal: terminal, cancel: cancel,
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		buffer := make([]byte, 4096)
		for {
			n, err := terminal.Read(buffer)
			if n > 0 {
				login.appendOutput(buffer[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		exitCode, err := terminal.Wait()
		cause := ctx.Err()
		// Browser helpers can inherit the slave descriptor after the login command exits.
		select {
		case <-drained:
		case <-time.After(time.Second):
			login.closeTerminal()
			<-drained
		}
		login.closeTerminal()
		login.mu.Lock()
		login.finished, login.exitCode, login.err = true, exitCode, err
		if cause != nil {
			login.err = cause
		}
		login.signalLocked()
		login.mu.Unlock()
		cancel()
		close(login.done)
	}()
	return login, nil
}

// startCommand gives a command of build's to start, which opens a terminal for it, and another one while that is refused its terminal.
func startCommand(ctx context.Context, build func(context.Context) (*exec.Cmd, error), start func(*exec.Cmd) (process, error)) (process, error) {
	for try := 1; ; try++ {
		cmd, err := build(ctx)
		if err != nil {
			return nil, err
		}
		cmd.Dir, err = os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		cmd.Env = append(cmd.Env, "PWD="+cmd.Dir, "TERM=xterm-256color")
		// conpty quotes the whole entry it can't pass on in its error, and that can hold a credential.
		if slices.ContainsFunc(cmd.Env, func(entry string) bool { return strings.Contains(entry, "\x00") }) {
			return nil, errors.New("an environment variable of the sign-in contains NUL")
		}
		terminal, err := start(cmd)
		if err == nil || try == startTries || !errors.Is(err, syscall.EPERM) || ctx.Err() != nil {
			return terminal, err
		}
	}
}

func checkSize(columns, rows uint16) error {
	if columns == 0 || columns > 500 || rows == 0 || rows > 200 {
		return errors.New("login terminal size must be 1–500 columns and 1–200 rows")
	}
	return nil
}

func (l *Terminal) appendOutput(data []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if drop := len(l.output) + len(data) - outputLimit; drop > 0 {
		copy(l.output, l.output[drop:])
		l.output = l.output[:len(l.output)-drop]
		l.offset += int64(drop)
	}
	l.output = append(l.output, data...)
	l.signalLocked()
}

func (l *Terminal) signalLocked() {
	close(l.changed)
	l.changed = make(chan struct{})
}

func (l *Terminal) Snapshot(after int64) (State, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	next := l.offset + int64(len(l.output))
	start := min(max(after, l.offset), next)
	return State{
		Data: bytes.Clone(l.output[start-l.offset:]), Offset: start, Next: next,
		Finished: l.finished, ExitCode: l.exitCode, Err: l.err,
	}, l.changed
}

func (l *Terminal) Write(data []byte) (int, error) {
	if len(data) > 4096 {
		return 0, fmt.Errorf("login terminal input exceeds %d bytes", 4096)
	}
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	return l.terminal.Write(data)
}

func (l *Terminal) Resize(columns, rows uint16) error {
	if err := checkSize(columns, rows); err != nil {
		return err
	}
	l.terminalMu.Lock()
	defer l.terminalMu.Unlock()
	if l.closed {
		return os.ErrClosed
	}
	return l.terminal.Resize(columns, rows)
}

func (l *Terminal) closeTerminal() {
	l.terminalMu.Lock()
	defer l.terminalMu.Unlock()
	l.closed = true
	_ = l.terminal.Close()
}

func (l *Terminal) Done() <-chan struct{} { return l.done }

func (l *Terminal) Close() error {
	l.cancel()
	<-l.done
	return nil
}
