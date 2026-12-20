package claudecode

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/conpty"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
	"golang.org/x/term"
)

// A copy of this test binary named claude.exe acts as the official CLI when the helper variable is set.
func init() {
	if os.Getenv("PW_CLAUDE_WINDOWS_LOGIN_HELPER") == "1" {
		os.Exit(windowsLoginHelper())
	}
}

func windowsLoginHelper() int {
	if !slices.Equal(os.Args[1:], []string{"auth", "login"}) {
		return 14
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return 15
	}
	wd, _ := os.Getwd()
	fmt.Printf("arguments=auth|login\r\ncwd=%s\r\nprofile=%s\r\n", wd, os.Getenv("CLAUDE_CONFIG_DIR"))
	switch os.Getenv("PW_CLAUDE_LOGIN_SCENARIO") {
	case "input":
		startColumns, startRows, err := term.GetSize(int(os.Stdout.Fd()))
		if err != nil {
			return 17
		}
		fmt.Print("login-ready\r\n")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil {
			return 16
		}
		// ConPTY applies a resize on its own thread, so input written after one can arrive first.
		// Give up before the test's own wait does, reporting the size seen so its assertion names it.
		poll := time.NewTicker(5 * time.Millisecond)
		defer poll.Stop()
		giveUp := time.After(5 * time.Second)
		for {
			columns, rows, err := term.GetSize(int(os.Stdout.Fd()))
			if err != nil {
				return 17
			}
			if columns != startColumns || rows != startRows {
				fmt.Printf("accepted=%s\r\nsize=%dx%d\r\n", strings.TrimSpace(line), columns, rows)
				return 0
			}
			select {
			case <-poll.C:
			case <-giveUp:
				fmt.Printf("accepted=%s\r\nsize=%dx%d\r\n", strings.TrimSpace(line), columns, rows)
				return 0
			}
		}
	case "failure":
		fmt.Print("official-login-failed\r\n")
		return 7
	case "cancel":
		fmt.Print("login-waiting\r\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
	default:
		return 21
	}
	return 0
}

func windowsLoginFixture(t *testing.T, scenario string) string {
	t.Helper()
	if windows.NewLazySystemDLL("ntdll.dll").NewProc("wine_get_version").Find() == nil {
		t.Skip("requires native Windows console support")
	}
	if !conpty.Supported() {
		t.Skip("this Windows release has no pseudo consoles")
	}
	executable, err := os.Executable()
	require.NoError(t, err)
	data, err := os.ReadFile(executable)
	require.NoError(t, err)
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "claude.exe"), data, 0o700))
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "existing"))
	t.Setenv("PW_CLAUDE_WINDOWS_LOGIN_HELPER", "1")
	t.Setenv("PW_CLAUDE_LOGIN_SCENARIO", scenario)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return home
}

func windowsLoginOutput(t *testing.T, login *LoginTerminal, marker string) string {
	t.Helper()
	var output string
	testwait.For(t, "login terminal output: "+marker, func() bool {
		state, _ := login.Snapshot(0)
		output = string(state.Data)
		return strings.Contains(output, marker)
	})
	return output
}

func windowsLoginFinished(t *testing.T, login *LoginTerminal) LoginTerminalState {
	t.Helper()
	testwait.For(t, "the login terminal to finish", func() bool {
		select {
		case <-login.Done():
			return true
		default:
			return false
		}
	})
	state, _ := login.Snapshot(0)
	return state
}

func TestLoginTerminalWindowsInputResizeAndProfile(t *testing.T) {
	home := windowsLoginFixture(t, "input")
	// Wide enough that ConPTY never wraps the temporary paths it echoes.
	login, err := StartLoginTerminal(t.Context(), "work", allowClaude, 300, 24)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, login.Close()) })
	output := windowsLoginOutput(t, login, "login-ready")
	require.Contains(t, output, "arguments=auth|login")
	require.Contains(t, output, "cwd="+home)
	profile := filepath.Join(home, ".config", "pw", "claude-code", "accounts", "work")
	require.Contains(t, output, "profile="+profile)
	require.Contains(t, login.Config().Env, "CLAUDE_CONFIG_DIR="+profile)
	require.NoError(t, login.Resize(320, 30))
	_, err = login.Write([]byte("verification-code\r"))
	require.NoError(t, err)
	state := windowsLoginFinished(t, login)
	require.NoError(t, state.Err)
	require.Equal(t, 0, state.ExitCode)
	require.Contains(t, string(state.Data), "accepted=verification-code")
	require.Contains(t, string(state.Data), "size=320x30")
	require.Error(t, login.Resize(100, 30))
}

func TestLoginTerminalWindowsFailureKeepsOfficialOutput(t *testing.T) {
	windowsLoginFixture(t, "failure")
	login, err := StartLoginTerminal(t.Context(), "work", allowClaude, 300, 24)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, login.Close()) })
	state := windowsLoginFinished(t, login)
	require.Error(t, state.Err)
	require.Equal(t, 7, state.ExitCode)
	require.Contains(t, string(state.Data), "official-login-failed")
}

func TestLoginTerminalWindowsCancellationStopsTheLogin(t *testing.T) {
	windowsLoginFixture(t, "cancel")
	login, err := StartLoginTerminal(t.Context(), "work", allowClaude, 300, 24)
	require.NoError(t, err)
	windowsLoginOutput(t, login, "login-waiting")
	require.NoError(t, login.Close())
	state := windowsLoginFinished(t, login)
	require.ErrorIs(t, state.Err, context.Canceled)
	require.True(t, state.Finished)
	_, err = login.Write([]byte("late input\r"))
	require.Error(t, err)
}
