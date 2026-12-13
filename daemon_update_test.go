package code

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	"github.com/parallelworks/core/cmd/cli/internal/updatecheck"
	"github.com/parallelworks/core/internal/paths"
	"github.com/stretchr/testify/require"
)

type fakePwUpdates struct {
	result     updatecheck.Result
	installErr error
	enabled    bool
	paused     bool
	checks     int
	installs   int
}

func (f *fakePwUpdates) updater() *pwUpdater {
	return &pwUpdater{
		path: "/opt/pw/bin/pw",
		check: func(context.Context) updatecheck.Result {
			f.checks++
			return f.result
		},
		install: func(context.Context, string) error {
			f.installs++
			return f.installErr
		},
		enabled: func(context.Context) bool { return f.enabled },
		paused:  func() bool { return f.paused },
	}
}

func TestPwUpdaterStates(t *testing.T) {
	newer := updatecheck.Result{Available: true, Latest: "v7.64.0", Host: "platform.example.com"}
	tests := []struct {
		name        string
		fake        fakePwUpdates
		wantState   string
		wantInstall bool
	}{
		{"up to date", fakePwUpdates{enabled: true}, "", false},
		{"automatic updates off", fakePwUpdates{result: newer}, serverapi.PwUpdateAvailable, false},
		{"installed", fakePwUpdates{result: newer, enabled: true}, serverapi.PwUpdateInstalled, true},
		{"binary not writable", fakePwUpdates{result: newer, enabled: true, installErr: fmt.Errorf("create tmp in /opt/pw/bin: %w", fs.ErrPermission)}, serverapi.PwUpdateNeedsAdmin, true},
		{"download failed", fakePwUpdates{result: newer, enabled: true, installErr: errors.New("download: status 502")}, serverapi.PwUpdateAvailable, true},
		{"the platform serves no newer pw", fakePwUpdates{result: newer, enabled: true, installErr: fmt.Errorf("%w: the platform serves v7.62.0", updatecheck.ErrNotNewer)}, "", true},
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
			if (fake.installs > 0) != tt.wantInstall {
				t.Fatalf("installs = %d, want install %v", fake.installs, tt.wantInstall)
			}
		})
	}
}

// Canary builds share a release, so the update a window is told about names the build.
func TestPwUpdaterNamesACanaryUpdateByBuild(t *testing.T) {
	fake := fakePwUpdates{result: updatecheck.Result{Available: true, Canary: true, Latest: "v7.142.0", Build: "v7.142.0-build.4"}}
	u := fake.updater()
	u.tick(t.Context())
	if got := u.current(); got == nil || got.Version != "v7.142.0-build.4" || !got.Canary {
		t.Fatalf("current() = %+v, want the canary build v7.142.0-build.4", got)
	}
}

func TestPwUpdaterNeedsNoAdministratorWhereItCanWrite(t *testing.T) {
	// As Windows refuses the swap while an older pw still runs from the file moved aside.
	fake := fakePwUpdates{result: updatecheck.Result{Available: true, Latest: "v7.64.0"}, enabled: true, installErr: fmt.Errorf("rename: %w", fs.ErrPermission)}
	u := fake.updater()
	u.path = filepath.Join(t.TempDir(), "pw")
	u.tick(t.Context())
	if got := u.current(); got == nil || got.State != serverapi.PwUpdateAvailable {
		t.Fatalf("current() = %+v, want the update still available", got)
	}
}

func TestPwUpdaterStopsOnceInstalled(t *testing.T) {
	fake := fakePwUpdates{result: updatecheck.Result{Available: true, Latest: "v7.64.0"}, enabled: true}
	u := fake.updater()
	u.tick(t.Context())
	// The new binary now sits at the daemon's path, which reads as replaced.
	fake.paused = true
	u.tick(t.Context())
	if fake.checks != 1 || fake.installs != 1 {
		t.Fatalf("checks = %d, installs = %d after installing; want 1 each", fake.checks, fake.installs)
	}
	if got := u.current(); got == nil || got.State != serverapi.PwUpdateInstalled {
		t.Fatalf("current() = %+v, want the installed update", got)
	}
}

func TestPwUpdaterDropsAnOfferAnotherUpgradeAnswered(t *testing.T) {
	fake := fakePwUpdates{result: updatecheck.Result{Available: true, Latest: "v7.64.0"}}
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

// noAgentInstalled keeps this computer's own pw agent services, if any, out of a test.
func noAgentInstalled(t *testing.T) {
	t.Helper()
	installed := agentInstalled
	t.Cleanup(func() { agentInstalled = installed })
	agentInstalled = func() bool { return false }
}

func TestPwAgentHere(t *testing.T) {
	setShortStateDir(t)
	noAgentInstalled(t)
	system := systemAgentDir
	t.Cleanup(func() { systemAgentDir = system })
	systemAgentDir = filepath.Join(t.TempDir(), "pw-agent")
	dir, err := paths.AgentStateDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if pwAgentHere(t.Context()) {
		t.Fatal("pwAgentHere() with no agent = true")
	}

	// A crashed agent leaves its socket file behind with nothing listening.
	var listen net.ListenConfig
	stale, err := listen.Listen(t.Context(), "unix", filepath.Join(dir, "crashed.sock"))
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()
	if pwAgentHere(t.Context()) {
		t.Fatal("pwAgentHere() with only a crashed agent's socket = true")
	}

	live, err := listen.Listen(t.Context(), "unix", filepath.Join(dir, "mycluster.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { live.Close() })
	if !pwAgentHere(t.Context()) {
		t.Fatal("pwAgentHere() with an agent answering = false")
	}
}

func TestPwAgentHereSeesANodesOwnAgent(t *testing.T) {
	setShortStateDir(t)
	noAgentInstalled(t)
	system := systemAgentDir
	t.Cleanup(func() { systemAgentDir = system })
	systemAgentDir = t.TempDir()
	if !pwAgentHere(t.Context()) {
		t.Fatal("pwAgentHere() on a node whose own agent runs as root = false")
	}
}

// An agent that is installed but stopped still has its pw updated by the platform.
func TestPwAgentHereSeesAnAgentThatIsNotRunning(t *testing.T) {
	setShortStateDir(t)
	system := systemAgentDir
	t.Cleanup(func() { systemAgentDir = system })
	systemAgentDir = filepath.Join(t.TempDir(), "pw-agent")
	installed := agentInstalled
	t.Cleanup(func() { agentInstalled = installed })
	agentInstalled = func() bool { return true }
	if !pwAgentHere(t.Context()) {
		t.Fatal("pwAgentHere() with an agent installed but not running = false")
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
