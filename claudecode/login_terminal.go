package claudecode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/creack/pty"
	"github.com/parallelworks/core/cmd/cli/cmd/code/procgroup"
)

const loginOutputLimit = 64 << 10

type LoginTerminalState struct {
	Data     []byte
	Offset   int64
	Next     int64
	Finished bool
	ExitCode int
	Err      error
}

type LoginTerminal struct {
	mu         sync.Mutex
	output     []byte
	offset     int64
	finished   bool
	exitCode   int
	err        error
	changed    chan struct{}
	done       chan struct{}
	terminal   *os.File
	terminalMu sync.Mutex
	writeMu    sync.Mutex
	closed     bool
	cancel     context.CancelFunc
	config     Config
}

func StartLoginTerminal(ctx context.Context, account string, columns, rows uint16) (*LoginTerminal, error) {
	if err := loginTerminalSize(columns, rows); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	cmd, err := LoginCommand(ctx, account)
	if err != nil {
		cancel()
		return nil, err
	}
	cmd.Dir, err = os.UserHomeDir()
	if err != nil {
		cancel()
		return nil, err
	}
	cmd.Env = append(cmd.Env, "PWD="+cmd.Dir, "TERM=xterm-256color")
	// The PTY creates the process group; another Setpgid request would conflict with Setsid.
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 2 * time.Second
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: columns, Rows: rows})
	if err != nil {
		cancel()
		return nil, err
	}
	pollable, err := prepareLoginTerminal(terminal)
	if err != nil {
		cancel()
		_ = terminal.Close()
		_ = cmd.Wait()
		return nil, err
	}
	terminal = pollable
	login := &LoginTerminal{
		output: make([]byte, 0, loginOutputLimit), changed: make(chan struct{}), done: make(chan struct{}),
		terminal: terminal, cancel: cancel,
		config: Config{Binary: cmd.Path, Workspace: cmd.Dir, Env: slices.Clone(cmd.Env)},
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
		err := cmd.Wait()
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
		login.finished, login.exitCode, login.err = true, cmd.ProcessState.ExitCode(), err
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

func loginTerminalSize(columns, rows uint16) error {
	if columns == 0 || columns > 500 || rows == 0 || rows > 200 {
		return errors.New("login terminal size must be 1–500 columns and 1–200 rows")
	}
	return nil
}

func (l *LoginTerminal) appendOutput(data []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if drop := len(l.output) + len(data) - loginOutputLimit; drop > 0 {
		copy(l.output, l.output[drop:])
		l.output = l.output[:len(l.output)-drop]
		l.offset += int64(drop)
	}
	l.output = append(l.output, data...)
	l.signalLocked()
}

func (l *LoginTerminal) signalLocked() {
	close(l.changed)
	l.changed = make(chan struct{})
}

func (l *LoginTerminal) Snapshot(after int64) (LoginTerminalState, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	next := l.offset + int64(len(l.output))
	start := min(max(after, l.offset), next)
	return LoginTerminalState{
		Data: bytes.Clone(l.output[start-l.offset:]), Offset: start, Next: next,
		Finished: l.finished, ExitCode: l.exitCode, Err: l.err,
	}, l.changed
}

func (l *LoginTerminal) Write(data []byte) (int, error) {
	if len(data) > 4096 {
		return 0, fmt.Errorf("login terminal input exceeds %d bytes", 4096)
	}
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	if err := l.terminal.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return 0, err
	}
	return l.terminal.Write(data)
}

func (l *LoginTerminal) Resize(columns, rows uint16) error {
	if err := loginTerminalSize(columns, rows); err != nil {
		return err
	}
	l.terminalMu.Lock()
	defer l.terminalMu.Unlock()
	if l.closed {
		return os.ErrClosed
	}
	return resizeLoginTerminal(l.terminal, columns, rows)
}

func (l *LoginTerminal) closeTerminal() {
	l.terminalMu.Lock()
	defer l.terminalMu.Unlock()
	l.closed = true
	_ = l.terminal.Close()
}

func (l *LoginTerminal) Done() <-chan struct{} { return l.done }

func (l *LoginTerminal) Config() Config {
	config := l.config
	config.Env = slices.Clone(config.Env)
	return config
}

func (l *LoginTerminal) Close() error {
	l.cancel()
	<-l.done
	return nil
}
