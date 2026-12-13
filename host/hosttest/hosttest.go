// Package hosttest is the host piko's tests run under: one shaped like pw's, with the test binary as its executable.
package hosttest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// Host is a pw built as Release and Build, never run through the piko link, whose updates are its Updater's, whose
// sign-in is its Platform's and whose resources are its Resources'.
type Host struct {
	Release, Build string
	*Updater
	*Platform
	*Resources
}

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

// CredentialsFile is where the SDK reads pw's sign-in, which is where pw writes it.
func (Host) CredentialsFile() (string, error) { return parallelworks.DefaultCredentialConfigPath() }

func (Host) ProgramName() string { return "pw" }

func (Host) PikoCommand() string { return "pw piko" }

func (Host) NamesPiko(word string) bool {
	return slices.Contains([]string{"piko", "piko.exe", "piko.cmd"}, strings.ToLower(filepath.Base(word)))
}

// Updater answers as a test sets it, counting checks and installs; a nil one finds no update.
type Updater struct {
	// Found is the update Check finds.
	Found *host.Update
	// Pending is what Prepare finds, unless PrepareErr is set; nil finds none.
	Pending    host.Pending
	PrepareErr error
	InstallErr error
	// Auto is MayAutoUpdate's answer.
	Auto bool
	// RetryTimes gives Retry's answer, with RetryAfter, for an error that is one of its keys.
	RetryTimes map[error]int
	RetryAfter time.Duration

	Checks, Installs atomic.Int32
	// Asked is the onDisk Prepare was last asked about.
	Asked host.Version
}

func (u *Updater) Check(context.Context, *parallelworks.Client) *host.Update {
	if u == nil {
		return nil
	}
	u.Checks.Add(1)
	return u.Found
}

func (u *Updater) InstallNewer(context.Context, *parallelworks.Client, string) error {
	if u == nil {
		return host.ErrNotNewer
	}
	u.Installs.Add(1)
	return u.InstallErr
}

func (u *Updater) Prepare(_ context.Context, _ *parallelworks.Client, onDisk host.Version) (host.Pending, error) {
	if u == nil {
		return nil, host.ErrNotNewer
	}
	u.Asked = onDisk
	switch {
	case u.PrepareErr != nil:
		return nil, u.PrepareErr
	case u.Pending == nil:
		return nil, host.ErrNotNewer
	}
	return u.Pending, nil
}

func (u *Updater) MayAutoUpdate(context.Context) bool { return u != nil && u.Auto }

func (u *Updater) Retry(err error) (time.Duration, int) {
	if u == nil {
		return 0, 0
	}
	for target, times := range u.RetryTimes {
		if errors.Is(err, target) {
			return u.RetryAfter, times
		}
	}
	return 0, 0
}

func (*Updater) AdminHint(update host.Update) string {
	build := update.Version
	if update.Canary {
		build = "the canary build " + build
	}
	return fmt.Sprintf("Ask an administrator to install %s from %s.", build, update.Host)
}
