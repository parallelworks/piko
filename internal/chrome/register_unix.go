//go:build !windows

package chrome

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const launcherName = "chrome-host"

// launcherScript passes on the browser's argument, the extension's origin.
func launcherScript(command []string) []byte {
	var b strings.Builder
	b.WriteString("#!/bin/sh\nexec")
	for _, arg := range command {
		b.WriteString(" '" + strings.ReplaceAll(arg, "'", `'\''`) + "'")
	}
	b.WriteString(" \"$@\"\n")
	return []byte(b.String())
}

// registerManifest puts the manifest in the NativeMessagingHosts folder of each browser's user data folder.
func registerManifest(_ string, manifest []byte) error {
	config, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	var errs []error
	for _, browser := range browserDirs() {
		data := filepath.Join(config, browser)
		if !isDir(data) {
			continue
		}
		hosts := filepath.Join(data, "NativeMessagingHosts")
		if err := os.MkdirAll(hosts, 0o700); err != nil {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, writeIfChanged(filepath.Join(hosts, hostName+".json"), manifest, 0o644))
	}
	return errors.Join(errs...)
}

// browserDirs are the user data folders, under the user's config folder, of Chrome, Chrome Beta and Canary, Chromium,
// Brave and Edge.
func browserDirs() []string {
	if runtime.GOOS == "darwin" {
		return []string{"Google/Chrome", "Google/Chrome Beta", "Google/Chrome Canary", "Chromium", "BraveSoftware/Brave-Browser", "Microsoft Edge"}
	}
	return []string{"google-chrome", "google-chrome-beta", "google-chrome-canary", "chromium", "BraveSoftware/Brave-Browser", "microsoft-edge"}
}
