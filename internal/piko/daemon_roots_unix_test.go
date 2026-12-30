//go:build !windows

package piko

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

func TestDaemonProductRoots(t *testing.T) {
	const child = "PIKO_TEST_PRODUCT_ROOTS"
	app := os.Getenv(child)
	if app == "" {
		// Use the same XDG bases in two fresh processes: product selection is permanent.
		home := setTestHome(t)
		setShortStateDir(t)
		for _, product := range []string{"pw", "piko"} {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDaemonProductRoots$")
			cmd.Env = append(os.Environ(), child+"="+product, child+"_STATE="+os.Getenv("XDG_STATE_HOME"))
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s: %s", product, out)
		}
		for _, product := range []string{"pw", "piko"} {
			data, err := os.ReadFile(filepath.Join(home, "config", product, "code.json"))
			require.NoError(t, err)
			require.Equal(t, product, string(data))
		}
		return
	}

	other := "piko"
	protocol := strconv.Itoa(serverapi.ProtocolVersion)
	want, foreign := protocol, "piko:"+protocol
	if app == "piko" {
		appdirs.UseStandalone()
		other = "pw"
		want, foreign = foreign, want
	}
	home := os.Getenv("HOME")
	config, cache := filepath.Join(home, "config"), filepath.Join(home, "cache")
	state := os.Getenv(child + "_STATE")
	require.True(t, filepath.IsAbs(home) && filepath.IsAbs(state))
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("PW_CREDENTIALS_DIR", "")
	for _, suffix := range []string{"", "+2"} {
		aliases := 0
		if suffix != "" {
			aliases = 2
		}
		require.Equal(t, want+suffix, takeoverValue(aliases))
		got, err := parseTakeover(want + suffix)
		require.NoError(t, err)
		require.Equal(t, aliases, got)
		_, err = parseTakeover(foreign + suffix)
		require.Error(t, err)
	}
	cred, err := host.Current().CredentialsFile()
	require.NoError(t, err)
	require.Equal(t, filepath.Join(config, "pw", "credentials"), cred)
	path, err := settings.FilePath()
	require.NoError(t, err)
	require.Equal(t, filepath.Join(config, app, "code.json"), path)
	require.NoError(t, os.WriteFile(path, []byte(app), 0o600))
	image, err := appdirs.CacheFile("code-images", "image.png")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(cache, app, "code-images", "image.png"), image)
	id, err := machineIdPathFor("test")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(state, app, "code-test.machine-id"), id)
	socket, err := daemonSocketPathFor("test")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(state, app, "code-test.sock"), socket)
	require.NoError(t, appdirs.EnsureParent(socket))
	require.NoError(t, os.WriteFile(socket, nil, 0o600))
	require.Equal(t, []string{socket}, statedirs.Sockets())

	ws := t.TempDir()
	policy, err := shellSandboxPolicy(t.Context(), ws, nil, false)
	require.NoError(t, err)
	require.Equal(t, fspath.CanonicalizeAncestor(filepath.Join(state, app)), policy.StateDir)
	require.Equal(t, fspath.CanonicalizeAncestor(filepath.Join(state, other)), policy.OtherStateDir)
	require.Contains(t, pathguard.UserSettingsRoots(ws), policy.OtherStateDir)
	for _, product := range []string{app, other} {
		root := fspath.CanonicalizeAncestor(filepath.Join(config, product))
		require.Contains(t, policy.Locked, root)
		require.Contains(t, policy.Dirs, root)
		require.Contains(t, pathguard.UserSettingsRoots(ws), root)
	}
	if app == "pw" {
		require.NoDirExists(t, policy.OtherStateDir)
		require.Panics(t, appdirs.UseStandalone)
	}
}
