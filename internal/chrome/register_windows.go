//go:build windows

package chrome

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const launcherName = "chrome-host.bat"

// launcherScript passes on the browser's arguments, the extension's origin and --parent-window. Echo is off, as
// anything else on stdout breaks the messages. cmd reads each line of a batch file in the console's code page, so
// chcp switches to UTF-8 before the line with the paths, which can hold any character.
func launcherScript(command []string) []byte {
	var b strings.Builder
	b.WriteString("@echo off\r\nchcp 65001 >nul\r\n")
	for _, arg := range command {
		// Quotes keep cmd's special characters literal, except %, which only doubling does.
		b.WriteString(`"` + strings.ReplaceAll(arg, "%", "%%") + `" `)
	}
	b.WriteString("%*\r\n")
	return []byte(b.String())
}

// softwareKey is the key under HKEY_CURRENT_USER that the browsers read; tests move it.
var softwareKey = `Software`

// browsers are the user data folders, under %LocalAppData%, and the registry keys of Chrome, Chrome Beta and Canary,
// which share Chrome's key, Chromium, Brave and Edge.
var browsers = []struct{ data, key string }{
	{`Google\Chrome\User Data`, `Google\Chrome`},
	{`Google\Chrome Beta\User Data`, `Google\Chrome`},
	{`Google\Chrome SxS\User Data`, `Google\Chrome`},
	{`Chromium\User Data`, `Chromium`},
	{`BraveSoftware\Brave-Browser\User Data`, `BraveSoftware\Brave-Browser`},
	{`Microsoft\Edge\User Data`, `Microsoft\Edge`},
}

// registerManifest puts the manifest in dir and names it in each browser's NativeMessagingHosts registry key.
func registerManifest(dir string, manifest []byte) error {
	path := filepath.Join(dir, hostName+".json")
	if err := writeIfChanged(path, manifest, 0o600); err != nil {
		return err
	}
	local, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	var errs []error
	registered := map[string]bool{}
	for _, browser := range browsers {
		if registered[browser.key] || !isDir(filepath.Join(local, browser.data)) {
			continue
		}
		registered[browser.key] = true
		errs = append(errs, setDefaultValue(softwareKey+`\`+browser.key+`\NativeMessagingHosts\`+hostName, path))
	}
	return errors.Join(errs...)
}

func setDefaultValue(path, value string) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, path, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer func() { _ = key.Close() }()
	if old, _, err := key.GetStringValue(""); err == nil && old == value {
		return nil
	}
	return key.SetStringValue("", value)
}
