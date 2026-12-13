package code

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	"github.com/parallelworks/core/cmd/cli/cmd/code/host/hosttest"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// fakePwUpdates is the daemon's hourly check, finding and installing pw through updates.
type fakePwUpdates struct {
	updates *hosttest.Updater
	enabled bool
	paused  bool
}

func (f *fakePwUpdates) updater() *pwUpdater {
	return &pwUpdater{
		path:    "/opt/pw/bin/pw",
		updater: f.updates,
		client:  func() *parallelworks.Client { return nil },
		enabled: func(context.Context) bool { return f.enabled },
		paused:  func() bool { return f.paused },
	}
}

var (
	errDeploying  = errors.New("the platform is partway through a deploy")
	errMismatched = errors.New("the pw downloaded is another build's")
)

// retryAfter is unlike any wait piko has of its own, so a tick that waits it took it from the Updater.
const retryAfter = 90 * time.Second

// retrying fails its installs with installErr and retries them after retryAfter: errDeploying and ErrNotNewer ten times, errMismatched twice.
func retrying(installErr error) *hosttest.Updater {
	return &hosttest.Updater{
		Found:      &host.Update{Version: "v8.3.0"},
		Auto:       true,
		InstallErr: installErr,
		RetryAfter: retryAfter,
		RetryTimes: map[error]int{errDeploying: 10, host.ErrNotNewer: 10, errMismatched: 2},
	}
}

func TestPwUpdaterStates(t *testing.T) {
	newer := &host.Update{Version: "v7.64.0", Host: "platform.example.com"}
	installing := func(err error) *hosttest.Updater {
		return &hosttest.Updater{Found: newer, Auto: true, InstallErr: err}
	}
	tests := []struct {
		name        string
		fake        fakePwUpdates
		wantState   string
		wantInstall bool
	}{
		{"up to date", fakePwUpdates{updates: &hosttest.Updater{Auto: true}, enabled: true}, "", false},
		{"automatic updates off", fakePwUpdates{updates: installing(nil)}, serverapi.PwUpdateAvailable, false},
		{"something else updates pw", fakePwUpdates{updates: &hosttest.Updater{Found: newer}, enabled: true}, serverapi.PwUpdateAvailable, false},
		{"installed", fakePwUpdates{updates: installing(nil), enabled: true}, serverapi.PwUpdateInstalled, true},
		{"binary not writable", fakePwUpdates{updates: installing(fmt.Errorf("create tmp in /opt/pw/bin: %w", fs.ErrPermission)), enabled: true}, serverapi.PwUpdateNeedsAdmin, true},
		{"download failed", fakePwUpdates{updates: installing(errors.New("download: status 502")), enabled: true}, serverapi.PwUpdateAvailable, true},
		{"the platform serves no newer pw", fakePwUpdates{updates: installing(fmt.Errorf("%w: the platform serves v7.62.0", host.ErrNotNewer)), enabled: true}, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := tt.fake
			u := fake.updater()
			u.tick(t.Context())
			got := u.current()
			if tt.wantState == "" {
				if got != nil {
					t.Fatalf("current() = %+v, want nil", got)
				}
			} else if got == nil || got.State != tt.wantState || got.Version != "v7.64.0" || got.Path != "/opt/pw/bin/pw" || got.Host != "platform.example.com" {
				t.Fatalf("current() = %+v, want state %q for v7.64.0 from platform.example.com at /opt/pw/bin/pw", got, tt.wantState)
			}
			if installs := fake.updates.Installs.Load(); (installs > 0) != tt.wantInstall {
				t.Fatalf("installs = %d, want install %v", installs, tt.wantInstall)
			}
		})
	}
}

// Canary builds share a release, so the update a window is told about names the build, as the Updater found it.
func TestPwUpdaterNamesACanaryUpdateByBuild(t *testing.T) {
	fake := fakePwUpdates{updates: &hosttest.Updater{Found: &host.Update{Version: "v7.142.0-build.4", Canary: true}}}
	u := fake.updater()
	u.tick(t.Context())
	if got := u.current(); got == nil || got.Version != "v7.142.0-build.4" || !got.Canary {
		t.Fatalf("current() = %+v, want the canary build v7.142.0-build.4", got)
	}
}

func TestPwUpdaterNeedsNoAdministratorWhereItCanWrite(t *testing.T) {
	// As Windows refuses the swap while an older pw still runs from the file moved aside.
	fake := fakePwUpdates{updates: &hosttest.Updater{Found: &host.Update{Version: "v7.64.0"}, Auto: true, InstallErr: fmt.Errorf("rename: %w", fs.ErrPermission)}, enabled: true}
	u := fake.updater()
	u.path = filepath.Join(t.TempDir(), "pw")
	u.tick(t.Context())
	if got := u.current(); got == nil || got.State != serverapi.PwUpdateAvailable {
		t.Fatalf("current() = %+v, want the update still available", got)
	}
}

func TestPwUpdaterStopsOnceInstalled(t *testing.T) {
	fake := fakePwUpdates{updates: &hosttest.Updater{Found: &host.Update{Version: "v7.64.0"}, Auto: true}, enabled: true}
	u := fake.updater()
	u.tick(t.Context())
	// The new binary now sits at the daemon's path, which reads as replaced.
	fake.paused = true
	u.tick(t.Context())
	if checks, installs := fake.updates.Checks.Load(), fake.updates.Installs.Load(); checks != 1 || installs != 1 {
		t.Fatalf("checks = %d, installs = %d after installing; want 1 each", checks, installs)
	}
	if got := u.current(); got == nil || got.State != serverapi.PwUpdateInstalled {
		t.Fatalf("current() = %+v, want the installed update", got)
	}
}

// An install the Updater says to try again soon, as one that found the platform partway through a deploy, does,
// and one it doesn't waits for the next hourly check.
func TestPwUpdaterTriesAgainSoonWhereTheUpdaterSays(t *testing.T) {
	fake := fakePwUpdates{updates: retrying(fmt.Errorf("%w: platform runs build v8.3.0-build.22 but its signed CLI manifest is for v8.3.0-build.21", errDeploying)), enabled: true}
	u := fake.updater()
	if wait := u.tick(t.Context()); wait != retryAfter {
		t.Fatalf("tick() = %v after the platform's builds disagreed, want %v", wait, retryAfter)
	}
	if got := u.current(); got == nil || got.State != serverapi.PwUpdateAvailable || got.Error == "" {
		t.Fatalf("current() = %+v, want the update still available, saying why it failed", got)
	}

	fake.updates.InstallErr = errors.New("download: status 502")
	if wait := u.tick(t.Context()); wait != pwUpdateInterval {
		t.Fatalf("tick() = %v after another failure, want %v", wait, pwUpdateInterval)
	}
}

// The check can reach a pod on the new build and the install one still on the build pw already runs.
func TestPwUpdaterTriesAgainSoonWhenTheInstallFindsNoNewerPw(t *testing.T) {
	fake := fakePwUpdates{updates: retrying(fmt.Errorf("%w: the platform serves v8.2.0", host.ErrNotNewer)), enabled: true}
	u := fake.updater()
	if wait := u.tick(t.Context()); wait != retryAfter {
		t.Fatalf("tick() = %v after the install found no newer pw, want %v", wait, retryAfter)
	}
	if got := u.current(); got != nil {
		t.Fatalf("current() = %+v, want nil", got)
	}
}

// A platform whose builds never agree is asked hourly again once the retries run out, and the next deploy gets its own.
func TestPwUpdaterStopsTryingSoonOnceRetriesRunOut(t *testing.T) {
	fake := fakePwUpdates{updates: retrying(errDeploying), enabled: true}
	u := fake.updater()
	for i := range 10 {
		if wait := u.tick(t.Context()); wait != retryAfter {
			t.Fatalf("tick() #%d = %v, want %v", i+1, wait, retryAfter)
		}
	}
	if wait := u.tick(t.Context()); wait != pwUpdateInterval {
		t.Fatalf("tick() = %v once the retries ran out, want %v", wait, pwUpdateInterval)
	}
	if wait := u.tick(t.Context()); wait != retryAfter {
		t.Fatalf("tick() = %v an hour later, want %v", wait, retryAfter)
	}
}

// Each failure gets as many tries in a row as the Updater gives it, as a pw whose bytes didn't match gets only a few.
func TestPwUpdaterTriesEachFailureAsOftenAsTheUpdaterSays(t *testing.T) {
	fake := fakePwUpdates{updates: retrying(errMismatched), enabled: true}
	u := fake.updater()
	for i := range 2 {
		if wait := u.tick(t.Context()); wait != retryAfter {
			t.Fatalf("tick() #%d = %v, want %v", i+1, wait, retryAfter)
		}
	}
	if wait := u.tick(t.Context()); wait != pwUpdateInterval {
		t.Fatalf("tick() = %v after 3 downloads that didn't match, want %v", wait, pwUpdateInterval)
	}
}

func TestPwUpdaterDropsAnOfferAnotherUpgradeAnswered(t *testing.T) {
	fake := fakePwUpdates{updates: &hosttest.Updater{Found: &host.Update{Version: "v7.64.0"}}}
	u := fake.updater()
	u.tick(t.Context())
	fake.paused = true
	if got := u.current(); got != nil {
		t.Fatalf("current() = %+v after pw was replaced by something else, want nil", got)
	}
}

// Each organization setting replaces the member's, autoUpdate on every operating system included.
func TestAutoUpdateWantedFollowsTheOrganization(t *testing.T) {
	on, off := true, false
	platformDefault := settings.CodeSettings{}.AutoUpdateEnabled()
	unreadable := errors.New("code.json does not hold valid piko settings")
	tests := []struct {
		name   string
		own    *bool
		ownErr error
		org    string
		want   bool
	}{
		{"neither sets it", nil, nil, `{}`, platformDefault},
		{"the member turned it on", &on, nil, `{}`, true},
		{"the member turned it off", &off, nil, `{}`, false},
		{"the organization turned it off over the member's on", &on, nil, `{"autoUpdate":false}`, false},
		{"the organization turned it on over the member's off", &off, nil, `{"autoUpdate":true}`, true},
		{"the organization turned it on where the platform leaves it off", nil, nil, `{"autoUpdate":true}`, true},
		{"a member's file pw can't read, with nothing from the organization", nil, unreadable, `{}`, false},
		{"a member's file pw can't read, under the organization's on", nil, unreadable, `{"autoUpdate":true}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetOrgSettings(t)
			setOrgSettings(t, tt.org)
			if got := autoUpdateWanted(settings.CodeSettings{AutoUpdate: tt.own}, tt.ownErr); got != tt.want {
				t.Fatalf("autoUpdateWanted() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPwUpdaterOnAServerWithoutOne(t *testing.T) {
	var u *pwUpdater
	if got := u.current(); got != nil {
		t.Fatalf("current() = %+v, want nil", got)
	}
}

// The web hears each change of state, and a download's progress once per 5% step.
func TestPwUpdaterTellsThePlatformWhatTheWebShows(t *testing.T) {
	told := 0
	u := &pwUpdater{changed: func() { told++ }}
	update := serverapi.PwUpdate{Version: "v7.64.0", State: serverapi.PwUpdateAvailable}
	u.set(&update)
	require.Equal(t, 1, told, "a new update")

	update.State = serverapi.PwUpdateInstalling
	u.set(&update)
	require.Equal(t, 2, told, "installing")

	for percent := 1; percent <= 100; percent++ {
		update.Progress = percent
		u.set(&update)
	}
	require.Equal(t, 2+20, told, "each 5%% step of the download")

	update.State, update.Progress = serverapi.PwUpdateInstalled, 0
	u.set(&update)
	u.set(&update)
	require.Equal(t, 23, told, "installed, once")

	u.set(nil)
	require.Equal(t, 24, told, "the update gone")
}
