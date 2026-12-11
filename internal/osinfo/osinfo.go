// Package osinfo detects information about the host operating system.
package osinfo

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// OSRelease returns a human-friendly operating system name with version when it can be determined
// (e.g. "macOS 26.6", "Ubuntu 22.04"), or "" when it can't. The agent reports this for existing
// clusters so the dashboard and web show a real OS name instead of the raw GOOS code ("darwin").
func OSRelease(ctx context.Context) string {
	switch runtime.GOOS {
	case "darwin":
		if out, err := exec.CommandContext(ctx, "sw_vers", "-productVersion").Output(); err == nil {
			if v := strings.TrimSpace(string(out)); v != "" {
				return "macOS " + v
			}
		}
		return "macOS"
	case "linux":
		if data, err := os.ReadFile("/etc/os-release"); err == nil {
			return parseLinuxOSRelease(string(data))
		}
	case "windows":
		return windowsRelease()
	}
	return ""
}

// formatWindowsRelease builds a friendly name from the CurrentVersion registry values. ProductName
// still reads "Windows 10 ..." on Windows 11, so build 22000 and up is relabelled.
func formatWindowsRelease(productName, displayVersion string, currentBuild int) string {
	name := strings.TrimSpace(productName)
	if name == "" {
		return ""
	}
	if currentBuild >= 22000 {
		name = strings.Replace(name, "Windows 10", "Windows 11", 1)
	}
	if v := strings.TrimSpace(displayVersion); v != "" {
		return name + " " + v
	}
	return name
}

// parseLinuxOSRelease extracts a friendly name from /etc/os-release contents, preferring PRETTY_NAME
// and falling back to NAME plus VERSION_ID.
func parseLinuxOSRelease(data string) string {
	var name, version string
	for line := range strings.SplitSeq(data, "\n") {
		if after, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			return strings.Trim(after, "\"")
		} else if after, ok := strings.CutPrefix(line, "NAME="); ok {
			name = strings.Trim(after, "\"")
		} else if after, ok := strings.CutPrefix(line, "VERSION_ID="); ok {
			version = strings.Trim(after, "\"")
		}
	}
	if name != "" {
		if version != "" {
			return name + " " + version
		}
		return name
	}
	return ""
}
