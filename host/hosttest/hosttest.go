// Package hosttest is the host piko's tests run under: one shaped like pw's, with the test binary as its executable.
package hosttest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
)

// Host is a pw built as Release and Build, never run through the piko link.
type Host struct{ Release, Build string }

// DevelopmentBuild is a pw built without release flags, as a test binary is.
var DevelopmentBuild = Host{Release: "development", Build: "development"}

// Set makes h the host for the rest of t. Tests that call it can't run in parallel.
func Set(t testing.TB, h Host) {
	t.Helper()
	before := host.Current()
	host.Set(h)
	t.Cleanup(func() { host.Set(before) })
}

func (h Host) Version() host.Version { return host.Version{Release: h.Release, Build: h.Build} }

func (h Host) Development() bool { return h.Build == "" || h.Build == "development" }

func (h Host) UserAgent() string { return "pw-code/" + h.Build }

func (Host) Executable() (string, error) { return os.Executable() }

func (Host) Args(sub ...string) []string { return append([]string{"code"}, sub...) }

func (h Host) ReopenArgs(sub ...string) []string { return h.Args(sub...) }

func (Host) Environ() []string { return os.Environ() }

func (Host) Link(string) (string, error) { return "", nil }

func (Host) ProgramName() string { return "pw" }

func (Host) PikoCommand() string { return "pw piko" }

func (Host) NamesPiko(word string) bool {
	return slices.Contains([]string{"piko", "piko.exe", "piko.cmd"}, strings.ToLower(filepath.Base(word)))
}
