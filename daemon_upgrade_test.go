package code

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	"github.com/parallelworks/core/cmd/cli/cmd/code/host/hosttest"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// asRunningPw runs the test as the given pw build, which /upgrade compares against.
func asRunningPw(t *testing.T, release, buildVersion string) {
	t.Helper()
	hosttest.Set(t, hosttest.Host{Release: release, Build: buildVersion})
}

// upgradeFake is a daemon whose /upgrade downloads only when the test releases it.
type upgradeFake struct {
	onDisk      pwVersion
	updates     hosttest.Updater
	downloadErr error
	release     chan struct{}
	told        chan string
}

func newUpgradeFake(t *testing.T) *upgradeFake {
	f := &upgradeFake{release: make(chan struct{}), told: make(chan string, 1)}
	f.updates.Pending = heldDownload{f}
	return f
}

// heldDownload is the platform's v7.64.0, whose download reaches 40% and waits there for the test.
type heldDownload struct{ f *upgradeFake }

func (heldDownload) Update() host.Update {
	return host.Update{Version: "v7.64.0", Host: "platform.example.com"}
}

func (d heldDownload) Install(ctx context.Context, _ string, progress func(int)) error {
	progress(40)
	select {
	case <-d.f.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return d.f.downloadErr
}

func (f *upgradeFake) updater(t *testing.T) *pwUpdater {
	return &pwUpdater{
		life:    t.Context(),
		path:    "/opt/pw/bin/pw",
		updater: &f.updates,
		client:  func() *parallelworks.Client { return nil },
		onDisk: func(context.Context) (pwVersion, error) {
			if f.onDisk == (pwVersion{}) {
				return pwVersion{}, os.ErrNotExist
			}
			return f.onDisk, nil
		},
		paused: func() bool { return false },
	}
}

func (f *upgradeFake) outcome(t *testing.T) string {
	t.Helper()
	select {
	case text := <-f.told:
		return text
	case <-time.After(5 * time.Second):
		t.Fatal("the session was never told how the install went")
		return ""
	}
}

func waitForProgress(t *testing.T, u *pwUpdater, percent int) {
	t.Helper()
	require.Eventually(t, func() bool {
		current := u.current()
		return current != nil && current.State == serverapi.PwUpdateInstalling && current.Progress == percent
	}, 5*time.Second, 5*time.Millisecond)
}

func TestUpgradeNowInstallsInTheBackgroundAndTellsTheSession(t *testing.T) {
	asRunningPw(t, "v7.62.0", "v7.62.0")
	f := newUpgradeFake(t)
	u := f.updater(t)

	out, err := u.upgradeNow(t.Context(), func(text string) { f.told <- text })
	require.NoError(t, err)
	require.Equal(t, serverapi.UpgradeResponse{Output: "Installing pw v7.64.0.", Installing: "v7.64.0"}, out)
	waitForProgress(t, u, 40)

	close(f.release)
	require.Contains(t, f.outcome(t), "Installed pw v7.64.0. ")
	current := u.current()
	require.NotNil(t, current)
	require.Equal(t, serverapi.PwUpdateInstalled, current.State)
	require.Zero(t, current.Progress)
	require.Eventually(t, func() bool { return !u.busy.Load() }, 5*time.Second, 5*time.Millisecond, "the install never let go")
}

func TestUpgradeNowSaysWhenAnInstallIsAlreadyRunning(t *testing.T) {
	asRunningPw(t, "v7.62.0", "v7.62.0")
	f := newUpgradeFake(t)
	u := f.updater(t)
	_, err := u.upgradeNow(t.Context(), func(text string) { f.told <- text })
	require.NoError(t, err)
	waitForProgress(t, u, 40)

	again, err := u.upgradeNow(t.Context(), func(string) { t.Error("a second /upgrade started another install") })
	require.NoError(t, err)
	require.Equal(t, serverapi.UpgradeResponse{Output: "pw v7.64.0 is already being installed (40%).", Installing: "v7.64.0"}, again)

	// The hourly check leaves the running install alone too.
	f.updates.Found, f.updates.Auto = &host.Update{Version: "v7.64.0"}, true
	u.enabled = func(context.Context) bool { return true }
	u.tick(t.Context())
	require.Zero(t, f.updates.Installs.Load(), "the hourly check installed over a running /upgrade")
	waitForProgress(t, u, 40)

	// Nor does it say an update is only available, or that there is none, where it doesn't install.
	u.enabled = func(context.Context) bool { return false }
	u.tick(t.Context())
	require.Equal(t, serverapi.PwUpdateInstalling, u.current().State)
	f.updates.Found = nil
	u.tick(t.Context())
	require.NotNil(t, u.current())
	require.Equal(t, serverapi.PwUpdateInstalling, u.current().State)

	close(f.release)
	f.outcome(t)
}

func TestUpgradeNowTellsTheSessionWhyItFailed(t *testing.T) {
	asRunningPw(t, "v7.62.0", "v7.62.0")
	tests := []struct {
		name      string
		err       error
		wantState string
		wantTold  string
	}{
		{"only an administrator can replace pw", fmt.Errorf("create tmp in /opt/pw/bin: %w", fs.ErrPermission), serverapi.PwUpdateNeedsAdmin,
			"Could not install pw v7.64.0: only an administrator can replace /opt/pw/bin/pw. Ask an administrator to install v7.64.0 from platform.example.com."},
		{"the download failed", errors.New("download: status 502"), serverapi.PwUpdateAvailable,
			"Could not install pw v7.64.0: download: status 502"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newUpgradeFake(t)
			f.downloadErr = tt.err
			u := f.updater(t)
			_, err := u.upgradeNow(t.Context(), func(text string) { f.told <- text })
			require.NoError(t, err)
			close(f.release)
			require.Equal(t, tt.wantTold, f.outcome(t))
			current := u.current()
			require.Equal(t, tt.wantState, current.State)
			if tt.wantState == serverapi.PwUpdateAvailable {
				require.Equal(t, tt.err.Error(), current.Error, "a window following the install reads why it failed here")
			}
		})
	}
}

func TestUpgradeNowWhenNothingIsNewer(t *testing.T) {
	tests := []struct {
		name   string
		onDisk pwVersion
		want   string
	}{
		{"the running pw is the newest", pwVersion{"v7.62.0", "v7.62.0"}, "pw v7.62.0 is the newest; there's nothing to install."},
		{"a newer pw is already on disk", pwVersion{"v7.64.0", "v7.64.0"}, "pw v7.64.0 is already installed. "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			asRunningPw(t, "v7.62.0", "v7.62.0")
			f := newUpgradeFake(t)
			f.onDisk, f.updates.Pending = tt.onDisk, nil
			u := f.updater(t)
			out, err := u.upgradeNow(t.Context(), func(string) { t.Error("told an outcome with nothing installed") })
			require.NoError(t, err)
			require.Empty(t, out.Installing)
			require.True(t, strings.HasPrefix(out.Output, tt.want), "answer = %q, want it to start %q", out.Output, tt.want)
			require.False(t, u.busy.Load(), "nothing to install still held the install")
		})
	}
}

func TestUpgradeNowLetsGoWhenThePlatformCantBeRead(t *testing.T) {
	asRunningPw(t, "v7.62.0", "v7.62.0")
	f := newUpgradeFake(t)
	f.updates.PrepareErr = errors.New("platform serves no CLI manifest")
	u := f.updater(t)
	_, err := u.upgradeNow(t.Context(), nil)
	require.ErrorContains(t, err, "no CLI manifest")
	require.False(t, u.busy.Load())
}

func TestUpgradeNowLeavesADevelopmentBuildAlone(t *testing.T) {
	asRunningPw(t, "development", "development")
	f := newUpgradeFake(t)
	out, err := f.updater(t).upgradeNow(t.Context(), nil)
	require.NoError(t, err)
	require.Contains(t, out.Output, "development build")
	require.Zero(t, f.updates.Asked, "a development build looked for a newer pw")
}

// /upgrade asks for a pw newer than the one on disk, which may be newer than the one running, or else the running one.
func TestUpgradeNowAsksForAPwNewerThanTheOneOnDisk(t *testing.T) {
	asRunningPw(t, "v7.62.0", "v7.62.0")
	f := newUpgradeFake(t)
	f.updates.Pending = nil
	f.onDisk = pwVersion{"v7.63.0", "v7.63.0-build.2"}
	_, err := f.updater(t).upgradeNow(t.Context(), nil)
	require.NoError(t, err)
	require.Equal(t, host.Version{Release: "v7.63.0", Build: "v7.63.0-build.2"}, f.updates.Asked)

	f.onDisk = pwVersion{}
	_, err = f.updater(t).upgradeNow(t.Context(), nil)
	require.NoError(t, err)
	require.Equal(t, host.Version{Release: "v7.62.0", Build: "v7.62.0"}, f.updates.Asked, "a pw on disk that can't say its version")
}

func TestPwAtReadsTheVersionOfThePwOnDisk(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in pw is a shell script")
	}
	path := filepath.Join(t.TempDir(), "pw")
	require.NoError(t, os.WriteFile(path, []byte(`#!/bin/sh
echo '{"releaseVersion":"v7.142.0","buildVersion":"v7.142.0-build.5","sourceCommit":"abc"}'
`), 0o755))
	got, err := pwAt(t.Context(), path)
	require.NoError(t, err)
	require.Equal(t, pwVersion{"v7.142.0", "v7.142.0-build.5"}, got)

	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\necho 'pw version v7.1.0'\n"), 0o755))
	_, err = pwAt(t.Context(), path)
	require.ErrorContains(t, err, "could not read the version")
}

func TestIsOlder(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want bool
	}{
		{"v7.62.0", "v7.63.0", true},
		{"v7.62.0", "v7.62.0", false},
		{"v7.63.0", "v7.62.0", false},
		{"v7.142.0-build.3", "v7.142.0-build.4", true},
		{"v7.142.0-build.4", "v7.142.0", true},
		{"development", "v7.63.0", false},
		{"v7.62.0", "development", false},
		{"", "v7.63.0", false},
	} {
		require.Equal(t, tt.want, isOlder(tt.a, tt.b), "isOlder(%q, %q)", tt.a, tt.b)
	}
}
