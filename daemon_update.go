package code

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/build"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/internal/agentsocket"
	"github.com/parallelworks/core/cmd/cli/internal/updatecheck"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/parallelworks/core/internal/cliupgrade"
	"github.com/parallelworks/core/internal/paths"
	"github.com/parallelworks/core/internal/pwagentservice"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

var pwUpdateInterval = updatecheck.Interval

// pwUpdater checks the platform for a newer pw and, where automatic updates
// apply, installs it over the daemon's binary, which the handoff then moves
// the daemon onto.
type pwUpdater struct {
	mu     sync.Mutex
	update *serverapi.PwUpdate

	path    string
	check   func(ctx context.Context) updatecheck.Result
	install func(ctx context.Context, path string) error
	enabled func(ctx context.Context) bool
	// paused is true while the binary at path is already being replaced.
	paused func() bool
}

func newPwUpdater(s *appServer) *pwUpdater {
	return &pwUpdater{
		path: s.execPath,
		check: func(ctx context.Context) updatecheck.Result {
			return updatecheck.Check(ctx, s.sdkClient(), build.ReleaseVersion, build.BuildVersion)
		},
		install: func(ctx context.Context, path string) error {
			return installPw(ctx, s.sdkClient(), path)
		},
		enabled: func(ctx context.Context) bool {
			if cliupgrade.AgentUpgradesDisabled() || pwAgentHere(ctx) {
				return false
			}
			// Read now: a failed read must not leave the organization's choice out.
			if !orgLayer.fetch(ctx, s.sdkClient()) {
				return false
			}
			own, err := settings.LoadCodeStrict()
			return autoUpdateWanted(own, err)
		},
		paused: func() bool { return s.handoff.Load() != nil || s.executableReplaced() },
	}
}

// systemAgentDir exists on a node whose own pw agent runs as root, as a cluster's does.
var systemAgentDir = filepath.Dir(agentsocket.Path)

// agentInstalled is pwagentservice.Installed, which tests replace.
var agentInstalled = pwagentservice.Installed

const agentDialTimeout = 500 * time.Millisecond

// pwAgentHere reports a pw agent on this computer, running or only installed.
// The platform updates an agent's pw, which may be the file this daemon runs
// from, so the daemon leaves it alone.
func pwAgentHere(ctx context.Context) bool {
	if agentInstalled() {
		return true
	}
	if _, err := os.Stat(systemAgentDir); err == nil {
		return true
	}
	dir, err := paths.AgentStateDir()
	if err != nil {
		return false
	}
	// Listed rather than globbed, as peerSockets does, and dialed: a crashed agent leaves its socket behind.
	entries, _ := os.ReadDir(dir)
	dialer := net.Dialer{Timeout: agentDialTimeout}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".sock") {
			continue
		}
		if conn, err := dialer.DialContext(ctx, "unix", filepath.Join(dir, entry.Name())); err == nil {
			conn.Close()
			return true
		}
	}
	return false
}

// autoUpdateWanted is the member's autoUpdate, or the organization's wherever it
// sets one, as each organization setting replaces the member's. A settings file
// pw can't read leaves no choice of the member's to go by, so then only the
// organization's can turn updates on.
func autoUpdateWanted(own settings.CodeSettings, ownErr error) bool {
	if ownErr != nil && !orgLayer.sets("autoUpdate") {
		return false
	}
	orgLayer.apply(&own)
	return own.AutoUpdateEnabled()
}

// pwInstallTimeout bounds the download, which has no timeout of its own: a stalled one would hold the update at installing for good.
var pwInstallTimeout = 30 * time.Minute

// installPw installs the platform's pw as pw upgrade does, checked against the signed manifest of the build it runs.
func installPw(ctx context.Context, client *parallelworks.Client, path string) error {
	ctx, cancel := context.WithTimeout(ctx, pwInstallTimeout)
	defer cancel()
	host := client.PlatformHost()
	buildVersion, err := updatecheck.PlatformBuild(ctx, client, host)
	if err != nil {
		return err
	}
	return updatecheck.InstallNewer(ctx, host, buildVersion, path, build.ReleaseVersion, build.BuildVersion)
}

// releaseBuild reports a pw built for release, the only kind the platform has a newer one of.
func releaseBuild() bool {
	return build.BuildVersion != "" && build.BuildVersion != "development"
}

// current is the update to report; one another pw upgrade got to first is no longer this daemon's to offer.
func (u *pwUpdater) current() *serverapi.PwUpdate {
	if u == nil {
		return nil
	}
	u.mu.Lock()
	update := u.update
	u.mu.Unlock()
	if update == nil || (update.State != serverapi.PwUpdateInstalled && u.paused()) {
		return nil
	}
	out := *update
	return &out
}

// set stores a copy: tick goes on changing its own, which current reads without the lock.
func (u *pwUpdater) set(update *serverapi.PwUpdate) {
	if update != nil {
		update = new(*update)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.update = update
}

func (u *pwUpdater) run(ctx context.Context) {
	defer recoverDaemonGoroutine("checking for a newer pw")
	for {
		u.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(pwUpdateInterval):
		}
	}
}

func (u *pwUpdater) tick(ctx context.Context) {
	if u.paused() {
		return
	}
	if current := u.current(); current != nil && current.State == serverapi.PwUpdateInstalled {
		return
	}
	result := u.check(ctx)
	if !result.Available {
		u.set(nil)
		return
	}
	version := result.Latest
	if result.Canary && result.Build != "" {
		version = result.Build
	}
	update := serverapi.PwUpdate{Version: version, Canary: result.Canary, Path: u.path, Host: result.Host, State: serverapi.PwUpdateAvailable}
	if u.path == "" || !u.enabled(ctx) {
		u.set(&update)
		return
	}
	update.State = serverapi.PwUpdateInstalling
	u.set(&update)
	err := u.install(ctx, u.path)
	switch {
	case err == nil:
		update.State = serverapi.PwUpdateInstalled
	case errors.Is(err, updatecheck.ErrNotNewer):
		u.set(nil)
		return
	case errors.Is(err, fs.ErrPermission) && !canWriteBeside(u.path):
		update.State = serverapi.PwUpdateNeedsAdmin
	default:
		fmt.Fprintf(os.Stderr, "pw code daemon: could not update pw to %s: %v\n", result.Latest, err)
		update.State = serverapi.PwUpdateAvailable
	}
	u.set(&update)
}

// canWriteBeside reports whether this user can create a file beside path. Windows
// also refuses the swap with a permission error while an older pw still runs from
// the file moved aside last time, which no administrator is needed to fix.
func canWriteBeside(path string) bool {
	f, err := os.CreateTemp(filepath.Dir(path), ".pw-cli-update-*")
	if err != nil {
		return false
	}
	_ = f.Close()
	_ = os.Remove(f.Name())
	return true
}
