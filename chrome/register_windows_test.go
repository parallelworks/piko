//go:build windows

package chrome

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows/registry"
)

func TestLauncherQuotesTheCommandAndPassesTheBrowsersArguments(t *testing.T) {
	got := launcherScript([]string{`C:\Program Files\pw\pw.exe`, "piko", "chrome-host", "--dir", `C:\Users\a%b & c\chrome`})
	assert.Equal(t, "@echo off\r\n"+`"C:\Program Files\pw\pw.exe" "piko" "chrome-host" "--dir" "C:\Users\a%%b & c\chrome" %*`+"\r\n", string(got))
}

func TestRegisterNamesTheManifestInInstalledBrowsersKeysOnly(t *testing.T) {
	local := t.TempDir()
	t.Setenv("LocalAppData", local)
	require.NoError(t, os.MkdirAll(filepath.Join(local, `Google\Chrome Beta\User Data`), 0o700))
	softwareKey = fmt.Sprintf(`Software\piko-chrome-test-%d`, os.Getpid())
	t.Cleanup(func() {
		deleteKeyTree(t, softwareKey)
		softwareKey = `Software`
	})
	dir := t.TempDir()

	require.NoError(t, Register(dir, []string{`C:\piko.exe`, "chrome-host"}))

	key, err := registry.OpenKey(registry.CURRENT_USER, softwareKey+`\Google\Chrome\NativeMessagingHosts\com.parallelworks.piko`, registry.QUERY_VALUE)
	require.NoError(t, err)
	defer func() { _ = key.Close() }()
	manifest, _, err := key.GetStringValue("")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "com.parallelworks.piko.json"), manifest)
	assert.FileExists(t, manifest)

	_, err = registry.OpenKey(registry.CURRENT_USER, softwareKey+`\Chromium`, registry.QUERY_VALUE)
	assert.ErrorIs(t, err, registry.ErrNotExist, "registering made a key for a browser that isn't installed")
}

func deleteKeyTree(t *testing.T, path string) {
	t.Helper()
	key, err := registry.OpenKey(registry.CURRENT_USER, path, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return
	}
	subkeys, _ := key.ReadSubKeyNames(-1)
	_ = key.Close()
	for _, sub := range subkeys {
		deleteKeyTree(t, path+`\`+sub)
	}
	_ = registry.DeleteKey(registry.CURRENT_USER, path)
}
