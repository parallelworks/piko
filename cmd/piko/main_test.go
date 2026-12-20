package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/parallelworks/piko"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/exitstatus"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	appdirs.UseStandalone()
	configureRoot()
	os.Exit(m.Run())
}

func execute(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := piko.Cmd
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)
	t.Cleanup(func() {
		root.SetOut(nil)
		root.SetErr(nil)
		root.SetArgs(nil)
		for _, name := range []string{"version", "context", "platform-host"} {
			f := root.Flag(name)
			require.NoError(t, f.Value.Set(f.DefValue))
			f.Changed = false
		}
	})
	err := root.ExecuteContext(t.Context())
	require.Empty(t, stderr.String(), "Cobra must leave error reporting to the exit handler")
	return stdout.String(), err
}

func TestRootVersion(t *testing.T) {
	release, build := releaseVersion, buildVersion
	t.Cleanup(func() { releaseVersion, buildVersion = release, build })
	releaseVersion, buildVersion = "v1.2.3", "v1.2.3-canary.4"

	out, err := execute(t, "--version=json")
	require.NoError(t, err)
	require.JSONEq(t, `{"releaseVersion":"v1.2.3","buildVersion":"v1.2.3-canary.4"}`, out)
	out, err = execute(t, "--version")
	require.NoError(t, err)
	require.Equal(t, "piko version v1.2.3\n", out)
	for _, arg := range []string{"--version=unknown", "--version="} {
		out, err = execute(t, arg)
		require.ErrorContains(t, err, "unknown version format")
		require.Empty(t, out)
	}
}

func TestRootSelection(t *testing.T) {
	t.Setenv("PW_CONTEXT", "from-env")
	t.Setenv("PW_PLATFORM_HOST", "env.example.org")
	t.Setenv("PW_API_KEY", "")
	h := host.Current()
	require.Empty(t, h.SelectionArgs())
	_, err := execute(t, "--context", "prod", "daemon", "backends", "--platform-host=prod.example.org")
	require.NoError(t, err)
	name, server := h.Selected()
	require.Equal(t, "prod", name)
	require.Equal(t, "prod.example.org", server)
	require.Equal(t, []string{"--context", "prod", "--platform-host", "prod.example.org"}, h.SelectionArgs())
}

func TestRootCommands(t *testing.T) {
	for _, args := range [][]string{{"agents"}, {"daemon", "run"}, {"daemon", "backends"}, {"claude-hook"}, {"sandbox"}} {
		cmd, rest, err := piko.Cmd.Find(host.Current().Args(args...))
		require.NoError(t, err)
		require.Empty(t, rest)
		require.Equal(t, args[len(args)-1], cmd.Name())
	}
	require.Empty(t, piko.Cmd.Aliases)
	require.NotContains(t, piko.Cmd.Long, "pw")
	require.NotContains(t, piko.Cmd.Example, "pw piko")
}

type promptHost struct{ host.Host }

func (promptHost) PromptCredential() (string, error) { return "example", nil }

func TestRootSecretPrompt(t *testing.T) {
	previous := host.Current()
	host.Set(promptHost{previous})
	t.Cleanup(func() { host.Set(previous) })
	out, err := execute(t, tui.PromptSecretCommand)
	require.NoError(t, err)
	require.Equal(t, "example", out)
}

func TestUnsupportedResourcesFailBeforeSetup(t *testing.T) {
	for _, args := range [][]string{{"attach", "cluster"}, {"pod", "credentials"}} {
		out, err := execute(t, args...)
		require.ErrorIs(t, err, errors.ErrUnsupported)
		require.Empty(t, out)
	}
}

func TestCLIExit(t *testing.T) {
	failure := errors.New("failure")
	for _, tc := range []struct {
		err    error
		code   int
		stderr string
	}{
		{nil, 0, ""},
		{failure, 1, "failure\n"},
		{fmt.Errorf("pod: %w", &exitstatus.Error{Err: failure, Code: 17}), 17, "pod: failure\n"},
		{fmt.Errorf("sandbox: %w", &exitstatus.Error{Err: failure, Code: 42, Silent: true}), 42, ""},
	} {
		var stderr bytes.Buffer
		require.Equal(t, tc.code, exitCode(tc.err, &stderr))
		require.Equal(t, tc.stderr, stderr.String())
	}
}
