//go:build windows

package chrome

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows/registry"
)

// printArgs makes the test binary print its arguments and exit, so a test can use it as the launcher's command.
const printArgs = "PIKO_CHROME_TEST_PRINT_ARGS"

func TestMain(m *testing.M) {
	if os.Getenv(printArgs) != "" {
		fmt.Print(strings.Join(os.Args[1:], "\n"))
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestLauncherQuotesTheCommandAndPassesTheBrowsersArguments(t *testing.T) {
	got := launcherScript([]string{`C:\Program Files\pw\pw.exe`, "piko", "chrome-host", "--dir", `C:\Users\a%b & c\chrome`})
	assert.Equal(t, "@echo off\r\nchcp 65001 >nul\r\n"+`"C:\Program Files\pw\pw.exe" "piko" "chrome-host" "--dir" "C:\Users\a%%b & c\chrome" %*`+"\r\n", string(got))
}

func TestLauncherKeepsNonASCIIPathsAndPrintsNothingElse(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "田中 José")
	require.NoError(t, os.Mkdir(dir, 0o700))
	launcher := filepath.Join(dir, launcherName)
	require.NoError(t, os.WriteFile(launcher, launcherScript([]string{os.Args[0], "--dir", dir}), 0o700))
	t.Setenv(printArgs, "1")

	// The browser starts the launcher through cmd.
	out, err := exec.CommandContext(t.Context(), "cmd.exe", "/d", "/c", launcher, "chrome-extension://"+extensionID+"/", "--parent-window=0").Output()
	require.NoError(t, err)
	assert.Equal(t, "--dir\n"+dir+"\nchrome-extension://"+extensionID+"/\n--parent-window=0", string(out))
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

// browserProfile is Chrome's user data folder in a new %LocalAppData%, which makes Register name the manifest in
// Chrome's registry key. The browser reads only the real key, so the test puts back what it held. A browser's child
// processes can still write in the folder after it exits, so its removal ignores errors.
func browserProfile(t *testing.T) string {
	t.Helper()
	local := shortDir(t)
	t.Setenv("LocalAppData", local)
	profile := filepath.Join(local, `Google\Chrome\User Data`)
	require.NoError(t, os.MkdirAll(profile, 0o700))
	path := softwareKey + `\Google\Chrome\NativeMessagingHosts\` + hostName
	old, err := defaultValue(path)
	t.Cleanup(func() {
		if err == nil {
			require.NoError(t, setDefaultValue(path, old))
			return
		}
		deleteKeyTree(t, path)
	})
	return profile
}

func defaultValue(path string) (string, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer func() { _ = key.Close() }()
	value, _, err := key.GetStringValue("")
	return value, err
}
