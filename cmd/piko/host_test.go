package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"testing"

	"github.com/parallelworks/piko/host"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestInstalledVersion(t *testing.T) {
	require.Equal(t, "development", installedVersion(nil, false))
	var info debug.BuildInfo
	for _, version := range []string{"", "(devel)"} {
		info.Main.Version = version
		require.Equal(t, "development", installedVersion(&info, true))
	}
	for _, version := range []string{"v0.9.0-rc.0", "v0.0.0-20261214000000-123456789abc"} {
		info.Main.Version = version
		require.Equal(t, version, installedVersion(&info, true))
	}
}

func TestStandaloneBuild(t *testing.T) {
	release, build, module := releaseVersion, buildVersion, moduleVersion
	t.Cleanup(func() { releaseVersion, buildVersion, moduleVersion = release, build, module })
	h := host.Current()
	releaseVersion, buildVersion, moduleVersion = "", "", "v1.2.2"
	require.Equal(t, host.Version{Release: moduleVersion, Build: moduleVersion}, h.Version())
	require.Equal(t, "piko/v1.2.2", h.UserAgent())
	require.False(t, h.Development())
	releaseVersion = "v1.2.3"
	require.Equal(t, host.Version{Release: releaseVersion, Build: moduleVersion}, h.Version())
	releaseVersion, buildVersion = "", "v1.2.2-canary.1"
	require.Equal(t, host.Version{Release: moduleVersion, Build: buildVersion}, h.Version())
	releaseVersion, buildVersion = "v1.2.3", "v1.2.3-canary.4"
	require.Equal(t, host.Version{Release: releaseVersion, Build: buildVersion}, h.Version())
	require.Equal(t, "piko/v1.2.3-canary.4", h.UserAgent())
	require.False(t, h.Development())
	moduleVersion = "development"
	for _, dev := range []string{"development", ""} {
		releaseVersion, buildVersion = dev, dev
		require.True(t, h.Development())
		require.NotEmpty(t, h.Version().Release)
		require.Equal(t, "piko/development", h.UserAgent())
	}
}

func TestStandaloneInstall(t *testing.T) {
	h := host.Current()
	self, err := os.Executable()
	require.NoError(t, err)
	path, err := h.Executable()
	require.NoError(t, err)
	require.Equal(t, self, path)
	require.Equal(t, "piko", h.ProgramName())
	require.Equal(t, "piko", h.PikoCommand())
	require.Equal(t, []string{"daemon", "run"}, h.Args("daemon", "run"))
	require.Equal(t, []string{"--resume=abc"}, h.ReopenArgs("--resume=abc"))
	require.True(t, slices.Equal(os.Environ(), h.Environ()))
	for _, name := range []string{"piko", "bin/piko", "Piko.EXE", "piko.cmd"} {
		require.True(t, h.NamesPiko(name), name)
	}
	for _, name := range []string{"pw", "pw.exe", "code", "not-piko"} {
		require.False(t, h.NamesPiko(name), name)
	}
}

func TestSandboxProtectsSDKCredentials(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PW_CREDENTIALS_DIR", dir)
	want, err := parallelworks.DefaultCredentialConfigPath()
	require.NoError(t, err)
	require.Equal(t, dir, filepath.Dir(want))
	got, err := host.Current().CredentialsFile()
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestStandaloneUpdatesDisabled(t *testing.T) {
	h := host.Current()
	require.False(t, h.MayAutoUpdate(t.Context()))
	require.Nil(t, h.Check(t.Context(), nil))
	require.ErrorIs(t, h.InstallNewer(t.Context(), nil, "unused"), host.ErrNotNewer)
	pending, err := h.Prepare(t.Context(), nil, h.Version())
	require.ErrorIs(t, err, host.ErrNotNewer)
	require.Nil(t, pending)
	after, times := h.Retry(errors.New("failure"))
	require.Zero(t, after)
	require.Zero(t, times)
}

func TestStandaloneResources(t *testing.T) {
	h := host.Current()
	client, closeSSH, err := h.ConnectSSH(t.Context(), nil, "cluster", 0)
	require.ErrorIs(t, err, errors.ErrUnsupported)
	require.Nil(t, client)
	require.Nil(t, closeSSH)
	require.ErrorIs(t, h.SetSandboxBuckets(t.Context(), "unused", nil), errors.ErrUnsupported)
}
