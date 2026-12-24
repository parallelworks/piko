package logincli

import (
	"context"
	"os/exec"

	"github.com/parallelworks/piko/conpty"
	"golang.org/x/sys/windows"
)

// Supported reports whether this computer can open a sign-in terminal.
func Supported() bool { return conpty.Supported() }

type conptyLogin struct {
	pty  *conpty.Pty
	stop func() bool
}

func startProcess(ctx context.Context, cmd *exec.Cmd, columns, rows uint16) (process, error) {
	// cmd never starts, so its lookup error would otherwise leave CreateProcess to search the working directory.
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	argv := append([]string{cmd.Path}, cmd.Args[1:]...)
	pty, err := conpty.Start(ctx, windows.ComposeCommandLine(argv), cmd.Env, cmd.Dir, uint32(columns), uint32(rows))
	if err != nil {
		return nil, err
	}
	return &conptyLogin{pty: pty, stop: context.AfterFunc(ctx, func() { _ = pty.Kill() })}, nil
}

func (c *conptyLogin) Read(data []byte) (int, error)  { return c.pty.Read(data) }
func (c *conptyLogin) Write(data []byte) (int, error) { return c.pty.Write(data) }

func (c *conptyLogin) Resize(columns, rows uint16) error {
	return c.pty.Resize(uint32(columns), uint32(rows))
}

func (c *conptyLogin) Close() error {
	c.pty.Close()
	return nil
}

func (c *conptyLogin) Wait() (int, error) {
	defer c.stop()
	code, err := c.pty.Wait()
	if err != nil {
		return int(code), err
	}
	if code != 0 {
		return int(code), conpty.ExitError(code)
	}
	return 0, nil
}
