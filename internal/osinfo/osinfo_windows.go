//go:build windows

package osinfo

import (
	"strconv"
	"strings"

	"golang.org/x/sys/windows/registry"
)

func windowsRelease() string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer key.Close()

	productName, _, err := key.GetStringValue("ProductName")
	if err != nil {
		return ""
	}
	displayVersion, _, _ := key.GetStringValue("DisplayVersion")
	currentBuild := 0
	if build, _, err := key.GetStringValue("CurrentBuild"); err == nil {
		currentBuild, _ = strconv.Atoi(strings.TrimSpace(build))
	}
	return formatWindowsRelease(productName, displayVersion, currentBuild)
}
