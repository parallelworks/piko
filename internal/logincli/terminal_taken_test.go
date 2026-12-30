//go:build linux || darwin

package logincli

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// takenTerminal has another process open the terminal of the command that is started with it. A command asks whether its context ended once its terminal is open and before it runs.
type takenTerminal struct {
	context.Context
	take func()
}

func (c *takenTerminal) Done() <-chan struct{} {
	if take := c.take; take != nil {
		c.take = nil
		take()
	}
	return c.Context.Done()
}

// takeTerminal has a process that leads a session without a terminal, as a system service does, open the one this process has open.
func takeTerminal(t *testing.T) {
	t.Helper()
	var name string
	open, err := os.ReadDir("/dev/fd")
	require.NoError(t, err)
	for _, entry := range open {
		fd, err := strconv.Atoi(entry.Name())
		require.NoError(t, err)
		// The first three can be a terminal the tests were started in, and in a container ptmx is this process's own end.
		if path := openPath(fd); fd > 2 && path != "/dev/pts/ptmx" && (strings.HasPrefix(path, "/dev/pts/") || strings.HasPrefix(path, "/dev/ttys")) {
			name = path
		}
	}
	require.NotEmpty(t, name, "the sign-in has no terminal yet")
	taker := exec.CommandContext(t.Context(), "/bin/sh", "-c", `exec 3<>"$1" && echo taken && read -r end`, "sh", name)
	taker.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	held, err := taker.StdinPipe()
	require.NoError(t, err)
	said, err := taker.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, taker.Start())
	t.Cleanup(func() {
		_ = held.Close()
		_ = taker.Wait()
	})
	line, err := bufio.NewReader(said).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "taken\n", line)
}

// Another process that opens a sign-in's new terminal first makes it its own, and the sign-in then can't have it.
func TestASignInWhoseTerminalAnotherProcessTookRunsInANewOne(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may take a terminal back")
	}
	t.Setenv("HOME", t.TempDir())
	builds := 0
	login, err := Start(t.Context(), 80, 24, func(ctx context.Context) (*exec.Cmd, error) {
		if builds++; builds == 1 {
			ctx = &takenTerminal{Context: ctx, take: func() { takeTerminal(t) }}
		}
		return signIn(ctx, false), nil
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = login.Close() })
	require.Equal(t, 2, builds)
	requireRuns(t, login)
}
