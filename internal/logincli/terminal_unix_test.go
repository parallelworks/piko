//go:build !windows

package logincli

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// signIn is a sign-in that waits for an answer. The system refuses to start it, as it does one that can't have its terminal, when it is to join a process group too.
func signIn(ctx context.Context, refused bool) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "echo login-ready; read -r answer")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: refused}
	return cmd
}

func requireRuns(t *testing.T, login *Terminal) {
	t.Helper()
	testwait.For(t, "the sign-in to ask", func() bool {
		state, _ := login.Snapshot(0)
		return strings.Contains(string(state.Data), "login-ready")
	})
	_, err := login.Write([]byte("yes\n"))
	require.NoError(t, err)
	<-login.Done()
	state, _ := login.Snapshot(0)
	require.NoError(t, state.Err)
	require.Zero(t, state.ExitCode)
}

// openTerminals counts this process's open ends of terminals.
func openTerminals(t *testing.T) (n int) {
	t.Helper()
	open, err := os.ReadDir("/dev/fd")
	require.NoError(t, err)
	for _, entry := range open {
		fd, err := strconv.Atoi(entry.Name())
		require.NoError(t, err)
		if _, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ); err == nil {
			n++
		}
	}
	return n
}

func TestARefusedSignInRunsInANewTerminal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	builds := 0
	login, err := Start(t.Context(), 80, 24, func(ctx context.Context) (*exec.Cmd, error) {
		builds++
		return signIn(ctx, builds < startTries), nil
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = login.Close() })
	require.Equal(t, startTries, builds)
	requireRuns(t, login)
}

func TestASignInRefusedEveryTimeSaysWhy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	builds, open := 0, openTerminals(t)
	login, err := Start(t.Context(), 80, 24, func(ctx context.Context) (*exec.Cmd, error) {
		builds++
		return signIn(ctx, true), nil
	})
	require.Nil(t, login)
	require.EqualError(t, err, "fork/exec /bin/sh: operation not permitted")
	require.Equal(t, startTries, builds)
	require.Equal(t, open, openTerminals(t), "a refused sign-in left its terminal open")
}

func TestASignInThatCannotRunIsStartedOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	builds := 0
	_, err := Start(t.Context(), 80, 24, func(ctx context.Context) (*exec.Cmd, error) {
		builds++
		return exec.CommandContext(ctx, t.TempDir()), nil
	})
	require.ErrorIs(t, err, syscall.EACCES)
	require.Equal(t, 1, builds)
}
