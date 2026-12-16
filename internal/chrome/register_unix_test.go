//go:build !windows

package chrome

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// userConfig points the user's config folder, where the browsers keep their data, at a new folder. A browser's child
// processes can still write there after it exits, so the folder's removal ignores errors.
func userConfig(t *testing.T) string {
	t.Helper()
	home := shortDir(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	config, err := os.UserConfigDir()
	require.NoError(t, err)
	return config
}

func TestRegisterNamesTheLauncherInInstalledBrowsersOnly(t *testing.T) {
	config := userConfig(t)
	chrome, brave := filepath.Join(config, browserDirs()[0]), filepath.Join(config, browserDirs()[4])
	require.NoError(t, os.MkdirAll(chrome, 0o700))
	dir := t.TempDir()

	require.NoError(t, Register(dir, []string{"/usr/local/bin/piko", "chrome-host"}))

	data, err := os.ReadFile(filepath.Join(chrome, "NativeMessagingHosts", "com.parallelworks.piko.json"))
	require.NoError(t, err)
	var manifest map[string]any
	require.NoError(t, json.Unmarshal(data, &manifest))
	assert.Equal(t, map[string]any{
		"name":            "com.parallelworks.piko",
		"description":     "Lets piko use this browser through the Parallel Works extension",
		"path":            filepath.Join(dir, "chrome-host"),
		"type":            "stdio",
		"allowed_origins": []any{"chrome-extension://" + extensionID + "/"},
	}, manifest)
	assert.NoDirExists(t, brave, "registering made a folder for a browser that isn't installed")
}

func TestLauncherPassesTheBrowsersArgumentsToTheCommand(t *testing.T) {
	userConfig(t)
	dir := t.TempDir()
	require.NoError(t, Register(dir, []string{"/usr/bin/printf", "[%s]", "it's", "a b"}))

	out, err := exec.CommandContext(t.Context(), filepath.Join(dir, "chrome-host"), "chrome-extension://"+extensionID+"/").Output()
	require.NoError(t, err)
	assert.Equal(t, "[it's][a b][chrome-extension://"+extensionID+"/]", string(out))
}

func TestRegisterRewritesTheLauncherOnlyWhenTheCommandChanges(t *testing.T) {
	userConfig(t)
	dir := t.TempDir()
	launcher := filepath.Join(dir, "chrome-host")
	require.NoError(t, Register(dir, []string{"/old/piko", "chrome-host"}))
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(launcher, past, past))

	require.NoError(t, Register(dir, []string{"/old/piko", "chrome-host"}))
	info, err := os.Stat(launcher)
	require.NoError(t, err)
	assert.True(t, info.ModTime().Equal(past), "an unchanged launcher was rewritten")

	require.NoError(t, Register(dir, []string{"/new/piko", "chrome-host"}))
	data, err := os.ReadFile(launcher)
	require.NoError(t, err)
	assert.Equal(t, "#!/bin/sh\nexec '/new/piko' 'chrome-host' \"$@\"\n", string(data))
}

// browserProfile is Chrome's user data folder, where Register puts the manifest for the browser to find.
func browserProfile(t *testing.T) string {
	t.Helper()
	profile := filepath.Join(userConfig(t), browserDirs()[0])
	require.NoError(t, os.MkdirAll(profile, 0o700))
	return profile
}
