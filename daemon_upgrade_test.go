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

	"github.com/parallelworks/core/cmd/cli/build"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/internal/updatecheck"
	"github.com/stretchr/testify/require"
)

// asRunningPw runs the test as the given pw build, which /upgrade compares against.
func asRunningPw(t *testing.T, release, buildVersion string) {
	t.Helper()
	oldRelease, oldBuild := build.ReleaseVersion, build.BuildVersion
	t.Cleanup(func() { build.ReleaseVersion, build.BuildVersion = oldRelease, oldBuild })
	build.ReleaseVersion, build.BuildVersion = release, buildVersion
}

// upgradeFake is a daemon whose /upgrade downloads only when the test releases it.
type upgradeFake struct {
	onDisk      pwVersion
	newer       *pwInstall
	prepareErr  error
	downloadErr error
	release     chan struct{}
	told        chan string
}

func newUpgradeFake(t *testing.T) *upgradeFake {
	f := &upgradeFake{release: make(chan struct{}), told: make(chan string, 1)}
	f.newer = &pwInstall{version: "v7.64.0", host: "platform.example.com", download: func(ctx context.Context, progress func(int)) error {
		progress(40)
		select {
		case <-f.release:
		case <-ctx.Done():
			return ctx.Err()
		}
		return f.downloadErr
	}}
	return f
}

func (f *upgradeFake) updater(t *testing.T) *pwUpdater {
	return &pwUpdater{
		life: t.Context(),
		path: "/opt/pw/bin/pw",
		prepare: func(context.Context) (pwVersion, *pwInstall, error) {
			return f.onDisk, f.newer, f.prepareErr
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
	u.check = func(context.Context) updatecheck.Result {
		return updatecheck.Result{Available: true, Latest: "v7.64.0"}
	}
	u.enabled = func(context.Context) bool { return true }
	u.install = func(context.Context, string) error {
		t.Error("the hourly check installed over a running /upgrade")
		return nil
	}
	u.tick(t.Context())
	waitForProgress(t, u, 40)

	// Nor does it say an update is only available, or that there is none, where it doesn't install.
	u.enabled = func(context.Context) bool { return false }
	u.tick(t.Context())
	require.Equal(t, serverapi.PwUpdateInstalling, u.current().State)
	u.check = func(context.Context) updatecheck.Result { return updatecheck.Result{} }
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
			"Could not install pw v7.64.0: only an administrator can replace /opt/pw/bin/pw. Run `sudo pw upgrade --platform-host platform.example.com`."},
		{"the download failed", errors.New("download: status 502"), serverapi.PwUpdateAvailable,
			"Could not install pw v7.64.0: download: status 502"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && tt.wantState == serverapi.PwUpdateNeedsAdmin {
				t.Skip("the administrator hint names an administrator's terminal there")
			}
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
			f.onDisk, f.newer = tt.onDisk, nil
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
	f.prepareErr = errors.New("platform serves no CLI manifest")
	u := f.updater(t)
	_, err := u.upgradeNow(t.Context(), nil)
	require.ErrorContains(t, err, "no CLI manifest")
	require.False(t, u.busy.Load())
}

func TestUpgradeNowLeavesADevelopmentBuildAlone(t *testing.T) {
	asRunningPw(t, "development", "development")
	u := newUpgradeFake(t).updater(t)
	u.prepare = func(context.Context) (pwVersion, *pwInstall, error) {
		t.Error("a development build looked for a newer pw")
		return pwVersion{}, nil, nil
	}
	out, err := u.upgradeNow(t.Context(), nil)
	require.NoError(t, err)
	require.Contains(t, out.Output, "development build")
}

func TestPercentWriterReportsEachWholePercentOnce(t *testing.T) {
	var got []int
	w := &percentWriter{total: 200, report: func(p int) { got = append(got, p) }}
	for range 4 {
		_, _ = w.Write(make([]byte, 50))
	}
	_, _ = w.Write(make([]byte, 10))
	require.Equal(t, []int{25, 50, 75, 100}, got)

	unknown := &percentWriter{report: func(int) { t.Error("reported a download of unknown size") }}
	_, _ = unknown.Write(make([]byte, 10))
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
