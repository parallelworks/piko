//go:build !windows

package claudecode

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
	"github.com/parallelworks/core/cmd/cli/cmd/code/procgroup"
	"github.com/stretchr/testify/require"
	"golang.org/x/term"
)

func loginTerminalFixture(t *testing.T, scenario string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "existing"))
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "fixture-default-token")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("PW_CLAUDE_LOGIN_HELPER", "1")
	t.Setenv("PW_CLAUDE_LOGIN_SCENARIO", scenario)
	binary := fakeClaudeBinary(t, "^TestLoginTerminalSubprocess$")
	t.Setenv("PATH", filepath.Dir(binary)+string(os.PathListSeparator)+os.Getenv("PATH"))
	return home
}

func awaitLoginTerminal(t *testing.T, login *LoginTerminal, marker string) LoginTerminalState {
	t.Helper()
	var state LoginTerminalState
	testwait.For(t, "login terminal output: "+marker, func() bool {
		state, _ = login.Snapshot(0)
		return strings.Contains(string(state.Data), marker)
	})
	return state
}

func waitLoginTerminal(t *testing.T, login *LoginTerminal) LoginTerminalState {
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

func TestLoginTerminalInputResizeAndProfile(t *testing.T) {
	for _, account := range []string{"default", "giraffesyo@pw"} {
		t.Run(account, func(t *testing.T) {
			home := loginTerminalFixture(t, "input")
			login, err := StartLoginTerminal(t.Context(), account, allowClaude, 80, 24)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, login.Close()) })
			state := awaitLoginTerminal(t, login, "login-ready")
			require.Contains(t, string(state.Data), "arguments=auth|login")
			require.Contains(t, string(state.Data), "tty=true")
			require.Contains(t, string(state.Data), "cwd="+home)
			profile := filepath.Join(home, "existing")
			if account == "default" {
				require.Contains(t, string(state.Data), "oauth-present=true")
			} else {
				profile = filepath.Join(home, ".config", "pw", "claude-code", "accounts", account)
				require.Contains(t, string(state.Data), "oauth-present=false")
			}
			require.Contains(t, string(state.Data), "profile="+profile)
			config := login.Config()
			require.Equal(t, home, config.Workspace)
			require.Contains(t, config.Env, "CLAUDE_CONFIG_DIR="+profile)
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "changed-after-start"))
			require.Contains(t, login.Config().Env, "CLAUDE_CONFIG_DIR="+profile)
			config.Env[0] = "MUTATED=fixture"
			require.NotContains(t, login.Config().Env, "MUTATED=fixture")
			require.Equal(t, "fixture-default-token", os.Getenv("CLAUDE_CODE_OAUTH_TOKEN"))
			require.NoError(t, login.Resize(100, 30))
			_, err = login.Write([]byte(strings.Repeat("x", 4097)))
			require.Error(t, err)
			_, err = login.Write([]byte("verification-code\n"))
			require.NoError(t, err)
			state = waitLoginTerminal(t, login)
			require.NoError(t, state.Err)
			require.Equal(t, 0, state.ExitCode)
			require.Contains(t, string(state.Data), "accepted=verification-code")
			require.Contains(t, string(state.Data), "size=100x30")
			remaining, _ := login.Snapshot(state.Next)
			require.Empty(t, remaining.Data)
			require.Equal(t, state.Next, remaining.Next)
			require.Error(t, login.Resize(100, 30))
		})
	}
}

func TestLoginTerminalOutputIsBoundedAndReplayable(t *testing.T) {
	loginTerminalFixture(t, "output")
	login, err := StartLoginTerminal(t.Context(), "work", allowClaude, 80, 24)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, login.Close()) })
	state := waitLoginTerminal(t, login)
	require.NoError(t, state.Err)
	require.Positive(t, state.Offset)
	require.LessOrEqual(t, len(state.Data), 64<<10)
	require.Greater(t, state.Next, int64(64<<10))
	require.Contains(t, string(state.Data), "login-complete")
	replayed, _ := login.Snapshot(state.Offset + 17)
	require.Equal(t, state.Data[17:], replayed.Data)
	require.Equal(t, state.Next, replayed.Next)
	state.Data[0] = '?'
	original, _ := login.Snapshot(0)
	require.NotEqual(t, byte('?'), original.Data[0])
}

func TestLoginTerminalCancellationStopsItsProcessGroup(t *testing.T) {
	loginTerminalFixture(t, "cancel")
	login, err := StartLoginTerminal(t.Context(), "work", allowClaude, 80, 24)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, login.Close()) })
	state := awaitLoginTerminal(t, login, "child-address=")
	var address string
	addressPattern := regexp.MustCompile(`child-address=([0-9.]+:[0-9]+)\r?\n`)
	testwait.For(t, "the login child's address", func() bool {
		state, _ = login.Snapshot(0)
		parts := addressPattern.FindSubmatch(state.Data)
		if len(parts) != 2 {
			return false
		}
		address = string(parts[1])
		return true
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		connection, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
		if err == nil {
			_, _ = fmt.Fprintln(connection, "stop-login-terminal-test")
			_ = connection.Close()
		}
	})
	require.NoError(t, login.Close())
	state = waitLoginTerminal(t, login)
	require.ErrorIs(t, state.Err, context.Canceled)
	require.True(t, state.Finished)
	_, err = login.Write([]byte("late input\n"))
	require.Error(t, err)
	testwait.For(t, "the login child listener to close", func() bool {
		connection, err := (&net.Dialer{Timeout: 100 * time.Millisecond}).DialContext(t.Context(), "tcp", address)
		if err != nil {
			return true
		}
		_ = connection.Close()
		return false
	})
}

func TestLoginTerminalFailureKeepsOfficialOutput(t *testing.T) {
	loginTerminalFixture(t, "failure")
	login, err := StartLoginTerminal(t.Context(), "work", allowClaude, 80, 24)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, login.Close()) })
	state := waitLoginTerminal(t, login)
	var exit *exec.ExitError
	require.ErrorAs(t, state.Err, &exit)
	require.Equal(t, 7, state.ExitCode)
	require.Contains(t, string(state.Data), "official-login-failed")
}

func TestLoginTerminalBlockedInputHasDeadline(t *testing.T) {
	loginTerminalFixture(t, "blocked-input")
	login, err := StartLoginTerminal(t.Context(), "work", allowClaude, 80, 24)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, login.Close()) })
	awaitLoginTerminal(t, login, "input-blocked-ready")
	for range 64 {
		_, err = login.Write([]byte(strings.Repeat("x", 4096)))
		if err != nil {
			break
		}
	}
	require.ErrorIs(t, err, os.ErrDeadlineExceeded)
}

func TestLoginTerminalDrainsWhenHelperInheritsTerminal(t *testing.T) {
	loginTerminalFixture(t, "inherited-terminal")
	addressFile := filepath.Join(t.TempDir(), "address")
	t.Setenv("PW_CLAUDE_LOGIN_CHILD_ADDRESS", addressFile)
	login, err := StartLoginTerminal(t.Context(), "work", allowClaude, 80, 24)
	require.NoError(t, err)
	t.Cleanup(func() {
		data, _ := os.ReadFile(addressFile)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		connection, err := (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimSpace(string(data)))
		if err == nil {
			_, _ = fmt.Fprintln(connection, "stop-login-terminal-test")
			_ = connection.Close()
		}
		require.NoError(t, login.Close())
	})
	state := waitLoginTerminal(t, login)
	require.NoError(t, state.Err)
	require.True(t, state.Finished)
	require.FileExists(t, addressFile)
}

func TestLoginTerminalRejectsInvalidProfileAndSize(t *testing.T) {
	home := loginTerminalFixture(t, "input")
	_, err := StartLoginTerminal(t.Context(), "../escape", allowClaude, 80, 24)
	require.Error(t, err)
	_, err = StartLoginTerminal(t.Context(), "work", allowClaude, 0, 24)
	require.Error(t, err)
	require.NoDirExists(t, filepath.Join(home, ".config", "pw", "claude-code", "accounts", "work"))
}

func TestNativeClaudeLoginTerminal(t *testing.T) {
	if os.Getenv("PW_TEST_CLAUDE_METADATA") != "1" {
		t.Skip("set PW_TEST_CLAUDE_METADATA=1 to start and cancel the official sign-in in a temporary profile")
	}
	if !Installed() {
		t.Fatal("install the official Claude Code CLI first")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "default"))
	t.Setenv("BROWSER", "false")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("DISABLE_AUTOUPDATER", "1")
	t.Setenv("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	login, err := StartLoginTerminal(ctx, "sign-in-fixture", allowClaude, 80, 24)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, login.Close()) })
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		state, _ := login.Snapshot(0)
		output := string(state.Data)
		markers := []string{}
		for _, marker := range []string{"Opening", "browser", "authorization", "Paste", "Welcome", "theme", "trust", "Error", "error", "Enter", "\x1b[6n", "\x1b]11;?"} {
			if strings.Contains(output, marker) {
				markers = append(markers, marker)
			}
		}
		urls := regexp.MustCompile(`https?://[a-zA-Z0-9.-]+/[^?\s]*`).FindAllString(output, -1)
		t.Logf("official prompt: finished=%t exit=%d bytes=%d markers=%q URL paths=%q", state.Finished, state.ExitCode, len(state.Data), markers, urls)
	})
	signInURL := regexp.MustCompile(`https://(?:claude\.ai|claude\.com)/[^?\s]*oauth/authorize\?`)
	testwait.Within(t, 25*time.Second, "the official Claude sign-in prompt", func() bool {
		state, _ := login.Snapshot(0)
		output := string(state.Data)
		return signInURL.Match(state.Data) && strings.Contains(output, "Paste")
	})
	require.NoError(t, login.Close())
	state, _ := login.Snapshot(0)
	require.ErrorIs(t, state.Err, context.Canceled)
	require.True(t, state.Finished)
}

func TestSubscriptionStatusCancellationStopsItsChildren(t *testing.T) {
	loginTerminalFixture(t, "status-parent")
	addressFile := filepath.Join(t.TempDir(), "address")
	t.Setenv("PW_CLAUDE_LOGIN_CHILD_ADDRESS", addressFile)
	cfg, err := AccountConfig("work", true)
	require.NoError(t, err)
	cfg.Policy = allowClaude
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := SubscriptionStatus(ctx, cfg)
		result <- err
	}()
	var address string
	t.Cleanup(func() {
		cancel()
		cleanup, stop := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer stop()
		connection, err := (&net.Dialer{}).DialContext(cleanup, "tcp", address)
		if err == nil {
			_, _ = fmt.Fprintln(connection, "stop-login-terminal-test")
			_ = connection.Close()
		}
		testwait.Reached(t, "authentication status cleanup", func() bool {
			select {
			case <-done:
				return true
			default:
				return false
			}
		})
	})
	testwait.For(t, "the authentication status child to listen", func() bool {
		data, err := os.ReadFile(addressFile)
		address = strings.TrimSpace(string(data))
		return err == nil && address != ""
	})
	cancel()
	testwait.For(t, "authentication status cancellation to finish", func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	})
	require.ErrorIs(t, <-result, context.Canceled)
	testwait.For(t, "the authentication status child to stop", func() bool {
		connection, err := (&net.Dialer{Timeout: 100 * time.Millisecond}).DialContext(t.Context(), "tcp", address)
		if err != nil {
			return true
		}
		_ = connection.Close()
		return false
	})
}

func loginTerminalChildListener(t *testing.T, addressFile string) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(19)
	}
	if addressFile == "" {
		fmt.Println("child-address=" + listener.Addr().String())
	} else if os.WriteFile(addressFile, []byte(listener.Addr().String()), 0o600) != nil {
		os.Exit(22)
	}
	for {
		connection, err := listener.Accept()
		if err != nil {
			os.Exit(20)
		}
		line, _ := bufio.NewReader(connection).ReadString('\n')
		_ = connection.Close()
		if strings.TrimSpace(line) == "stop-login-terminal-test" {
			os.Exit(0)
		}
	}
}

func TestLoginTerminalSubprocess(t *testing.T) {
	if os.Getenv("PW_CLAUDE_LOGIN_HELPER") != "1" {
		return
	}
	index := slices.Index(os.Args, "--")
	if index < 0 {
		os.Exit(14)
	}
	scenario := os.Getenv("PW_CLAUDE_LOGIN_SCENARIO")
	if strings.HasPrefix(scenario, "status-") {
		if !slices.Equal(os.Args[index+1:], []string{"auth", "status"}) {
			os.Exit(14)
		}
		if scenario == "status-child" {
			signal.Ignore(os.Interrupt)
			loginTerminalChildListener(t, os.Getenv("PW_CLAUDE_LOGIN_CHILD_ADDRESS"))
		}
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLoginTerminalSubprocess$", "--", "auth", "status")
		child.Env = append(os.Environ(), "PW_CLAUDE_LOGIN_SCENARIO=status-child")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if child.Run() != nil {
			os.Exit(18)
		}
		os.Exit(0)
	}
	if !slices.Equal(os.Args[index+1:], []string{"auth", "login"}) {
		os.Exit(14)
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		os.Exit(15)
	}
	wd, _ := os.Getwd()
	fmt.Printf("arguments=auth|login\ntty=true\ncwd=%s\nprofile=%s\noauth-present=%t\n", wd, os.Getenv("CLAUDE_CONFIG_DIR"), os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") != "")
	switch scenario {
	case "blocked-input":
		_, err := term.MakeRaw(int(os.Stdin.Fd()))
		if err != nil {
			os.Exit(23)
		}
		fmt.Println("input-blocked-ready")
		loginTerminalChildListener(t, "")
	case "inherited-terminal":
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLoginTerminalSubprocess$", "--", "auth", "login")
		child.Env = append(os.Environ(), "PW_CLAUDE_LOGIN_SCENARIO=inherited-child")
		child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
		procgroup.Set(child)
		if child.Start() != nil {
			os.Exit(24)
		}
		testwait.For(t, "the inherited terminal listener", func() bool {
			_, err := os.Stat(os.Getenv("PW_CLAUDE_LOGIN_CHILD_ADDRESS"))
			return err == nil
		})
	case "inherited-child":
		loginTerminalChildListener(t, os.Getenv("PW_CLAUDE_LOGIN_CHILD_ADDRESS"))
	case "input":
		fmt.Println("login-ready")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil {
			os.Exit(16)
		}
		columns, rows, err := term.GetSize(int(os.Stdin.Fd()))
		if err != nil {
			os.Exit(17)
		}
		fmt.Printf("accepted=%s\nsize=%dx%d\n", strings.TrimSpace(line), columns, rows)
	case "output":
		fmt.Println(strings.Repeat("x", 96<<10))
		fmt.Println("login-complete")
	case "failure":
		fmt.Fprintln(os.Stderr, "official-login-failed")
		os.Exit(7)
	case "cancel":
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLoginTerminalSubprocess$", "--", "auth", "login")
		child.Env = append(os.Environ(), "PW_CLAUDE_LOGIN_SCENARIO=child")
		child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
		if child.Run() != nil {
			os.Exit(18)
		}
	case "child":
		loginTerminalChildListener(t, "")
	default:
		os.Exit(21)
	}
	os.Exit(0)
}
