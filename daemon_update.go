package code

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/parallelworks/core/cmd/cli/build"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	"github.com/parallelworks/core/cmd/cli/internal/agentsocket"
	"github.com/parallelworks/core/cmd/cli/internal/updatecheck"
	"github.com/parallelworks/core/internal/auth"
	"github.com/parallelworks/core/internal/cliupgrade"
	"github.com/parallelworks/core/internal/paths"
	"github.com/parallelworks/core/internal/pikolink"
	"github.com/parallelworks/core/internal/pwagentservice"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

var (
	pwUpdateInterval = updatecheck.Interval
	// pwUpdateRetry is how soon an install that found the platform partway through a deploy tries again.
	pwUpdateRetry = time.Minute
	// pwUpdateRetries bounds those in a row, so a platform whose builds never agree is asked hourly, not every minute.
	pwUpdateRetries = 10
	// pwDownloadRetries bounds them after a pw whose bytes didn't match, as each of those downloaded all of it.
	pwDownloadRetries = 2
)

// pwUpdater checks the platform for a newer pw and, where automatic updates
// apply, installs it over the daemon's binary, which the handoff then moves
// the daemon onto.
type pwUpdater struct {
	mu     sync.Mutex
	update *serverapi.PwUpdate
	// told is the update changed last heard of, and changed tells the platform, which shows it on the web.
	told    *serverapi.PwUpdate
	changed func()
	// busy is held by the one install running, the hourly check's or /upgrade's.
	busy atomic.Bool
	// life bounds an install /upgrade starts, which outlives the request that asked.
	life context.Context
	// retries counts the checks in a row that tried again soon, which only tick touches.
	retries int

	path    string
	check   func(ctx context.Context) updatecheck.Result
	install func(ctx context.Context, path string) error
	// prepare reads the pw at path and resolves the platform's, nil when that is no newer.
	prepare func(ctx context.Context) (onDisk pwVersion, newer *pwInstall, err error)
	enabled func(ctx context.Context) bool
	// paused is true while the binary at path is already being replaced.
	paused func() bool
}

// pwInstall is the platform's pw, resolved and ready to download over the daemon's binary.
type pwInstall struct {
	version, host string
	canary        bool
	download      func(ctx context.Context, progress func(percent int)) error
}

func newPwUpdater(s *appServer) *pwUpdater {
	return &pwUpdater{
		life:    s.ctx,
		path:    s.execPath,
		changed: s.lists.notifyStatus,
		check: func(ctx context.Context) updatecheck.Result {
			return updatecheck.Check(ctx, s.sdkClient(), build.ReleaseVersion, build.BuildVersion)
		},
		install: func(ctx context.Context, path string) error {
			return installPw(ctx, s.sdkClient(), path)
		},
		prepare: func(ctx context.Context) (pwVersion, *pwInstall, error) {
			return preparePw(ctx, s.sdkClient(), s.execPath)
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
	if err := updatecheck.InstallNewer(ctx, host, buildVersion, path, build.ReleaseVersion, build.BuildVersion); err != nil {
		return err
	}
	linkPiko(path)
	return nil
}

// platformCheckTimeout bounds /upgrade's version lookup, which the SDK's retries stretch to about two minutes on a platform it can't reach, as pw upgrade does.
const platformCheckTimeout = 15 * time.Second

// preparePw resolves the platform's pw for this machine if it is newer than the pw at path.
func preparePw(ctx context.Context, client *parallelworks.Client, path string) (pwVersion, *pwInstall, error) {
	onDisk, err := pwAt(ctx, path)
	if err != nil {
		onDisk = runningPw()
	}
	host := client.PlatformHost()
	checkCtx, cancel := context.WithTimeout(ctx, platformCheckTimeout)
	defer cancel()
	buildVersion, err := updatecheck.PlatformBuild(checkCtx, client, host)
	if err != nil {
		return onDisk, nil, err
	}
	resolved, err := updatecheck.ResolveNewer(ctx, host, buildVersion, onDisk.release, onDisk.build)
	if errors.Is(err, updatecheck.ErrNotNewer) {
		return onDisk, nil, nil
	}
	if err != nil {
		return onDisk, nil, err
	}
	return onDisk, &pwInstall{
		version: updatecheck.Shown(resolved, host),
		host:    host,
		canary:  auth.IsCanaryPlatformHost(host),
		download: func(ctx context.Context, progress func(int)) error {
			if err := updatecheck.Replace(ctx, resolved, path, cliupgrade.WithProgress(func(total int64) io.Writer {
				return &percentWriter{total: total, report: progress}
			})); err != nil {
				return updatecheck.ExplainDeploying(host, err)
			}
			linkPiko(path)
			return nil
		},
	}, nil
}

// percentWriter counts the bytes of a download of total and reports each new whole percent.
type percentWriter struct {
	total, done int64
	last        int
	report      func(int)
}

func (w *percentWriter) Write(p []byte) (int, error) {
	w.done += int64(len(p))
	if w.total > 0 {
		if percent := int(min(w.done*100/w.total, 100)); percent != w.last {
			w.last = percent
			w.report(percent)
		}
	}
	return len(p), nil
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
	u.update = update
	tell := u.changed != nil && worthTelling(u.told, update)
	if tell {
		u.told = update
	}
	u.mu.Unlock()
	if tell {
		u.changed()
	}
}

// worthTelling reports a change the web shows: anything but a download moving within one 5% step.
func worthTelling(was, now *serverapi.PwUpdate) bool {
	if was == nil || now == nil {
		return was != now
	}
	if was.State != now.State || was.Version != now.Version || was.Error != now.Error || was.Path != now.Path {
		return true
	}
	return was.Progress/5 != now.Progress/5
}

func (u *pwUpdater) run(ctx context.Context) {
	defer recoverDaemonGoroutine("checking for a newer pw")
	for {
		wait := u.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// tick checks once, and says when to check next.
func (u *pwUpdater) tick(ctx context.Context) time.Duration {
	if u.paused() {
		return pwUpdateInterval
	}
	if current := u.current(); current != nil && current.State == serverapi.PwUpdateInstalled {
		return pwUpdateInterval
	}
	result := u.check(ctx)
	install := result.Available && u.path != "" && u.enabled(ctx)
	// An /upgrade that started while this checked owns the update; one that has since installed paused the check.
	if !u.busy.CompareAndSwap(false, true) {
		return pwUpdateInterval
	}
	defer u.busy.Store(false)
	if u.paused() {
		return pwUpdateInterval
	}
	if !result.Available {
		u.set(nil)
		return pwUpdateInterval
	}
	version := result.Latest
	if result.Canary && result.Build != "" {
		version = result.Build
	}
	update := serverapi.PwUpdate{Version: version, Canary: result.Canary, Path: u.path, Host: result.Host, State: serverapi.PwUpdateAvailable}
	if !install {
		u.set(&update)
		return pwUpdateInterval
	}
	update.State = serverapi.PwUpdateInstalling
	u.set(&update)
	err := u.install(ctx, u.path)
	// The version check, manifest and binary can briefly disagree.
	// Retry soon, but bound the retries if the mismatch persists.
	limit := pwUpdateRetries
	if errors.Is(err, cliupgrade.ErrDigestMismatch) {
		limit = pwDownloadRetries
	}
	retry := (updatecheck.Deploying(err) || errors.Is(err, updatecheck.ErrNotNewer)) && u.retries < limit
	wait := pwUpdateInterval
	if retry {
		u.retries++
		wait = pwUpdateRetry
	} else {
		u.retries = 0
	}
	switch {
	case err == nil:
		update.State = serverapi.PwUpdateInstalled
	case errors.Is(err, updatecheck.ErrNotNewer):
		u.set(nil)
		return wait
	case needsAdmin(err, u.path):
		update.State = serverapi.PwUpdateNeedsAdmin
	case retry:
		update.State, update.Error = serverapi.PwUpdateAvailable, err.Error()
	default:
		fmt.Fprintf(os.Stderr, "piko daemon: could not update pw to %s: %v\n", result.Latest, err)
		update.State, update.Error = serverapi.PwUpdateAvailable, err.Error()
	}
	u.set(&update)
	return wait
}

// upgradeNow is /upgrade: it installs the platform's newer pw whatever the
// automatic update settings say, as pw upgrade does. It answers once it knows
// which pw that is, and tell, when there is one, gets the outcome once the
// download ends.
func (u *pwUpdater) upgradeNow(ctx context.Context, tell func(string)) (serverapi.UpgradeResponse, error) {
	answer := func(text string) (serverapi.UpgradeResponse, error) {
		return serverapi.UpgradeResponse{Output: text}, nil
	}
	if !releaseBuild() {
		return answer(fmt.Sprintf("This pw is a development build, so /upgrade leaves it as it is. Run `%s upgrade` to replace it with the platform's.", auth.ProgramName()))
	}
	if u.path == "" {
		return serverapi.UpgradeResponse{}, errors.New("piko could not find the pw it runs from")
	}
	if !u.busy.CompareAndSwap(false, true) {
		if current := u.current(); current != nil && current.State == serverapi.PwUpdateInstalling {
			return serverapi.UpgradeResponse{Output: fmt.Sprintf("pw %s is already being installed (%d%%).", current.Version, current.Progress), Installing: current.Version}, nil
		}
		return answer("pw is already being installed.")
	}
	// A window that stops following before the install starts has been told it goes on.
	onDisk, newer, err := u.prepare(context.WithoutCancel(ctx))
	if err != nil || newer == nil {
		u.busy.Store(false)
		if err != nil {
			return serverapi.UpgradeResponse{}, err
		}
		return answer(upToDate(runningPw(), onDisk))
	}
	update := serverapi.PwUpdate{Version: newer.version, Canary: newer.canary, Host: newer.host, Path: u.path, State: serverapi.PwUpdateInstalling}
	u.set(&update)
	go func() {
		defer u.busy.Store(false)
		defer recoverDaemonGoroutine("installing pw")
		ctx, cancel := context.WithTimeout(u.life, pwInstallTimeout)
		defer cancel()
		err := newer.download(ctx, func(percent int) {
			update.Progress = percent
			u.set(&update)
		})
		update.Progress = 0
		switch {
		case err == nil:
			update.State = serverapi.PwUpdateInstalled
		case needsAdmin(err, u.path):
			update.State = serverapi.PwUpdateNeedsAdmin
		default:
			update.State, update.Error = serverapi.PwUpdateAvailable, err.Error()
		}
		u.set(&update)
		if tell != nil {
			tell(installOutcome(update, runtime.GOOS))
		}
	}()
	return serverapi.UpgradeResponse{Output: fmt.Sprintf("Installing pw %s.", newer.version), Installing: newer.version}, nil
}

// upToDate answers /upgrade when the platform has no pw newer than the one on disk.
func upToDate(running, onDisk pwVersion) string {
	if running.olderThan(onDisk) {
		return fmt.Sprintf("pw %s is already installed. %s", onDisk.beside(running), movesOnto(runtime.GOOS))
	}
	return fmt.Sprintf("pw %s is the newest; there's nothing to install.", running.beside(running))
}

// movesOnto says when a daemon on daemonOS starts running a pw installed over it.
func movesOnto(daemonOS string) string {
	if daemonOS != "windows" {
		return "piko moves this computer's sessions onto it as each finishes what it's doing."
	}
	return "piko switches to it once no session on this computer is open."
}

// installOutcome says how an install the update records ended, on a daemon running on daemonOS.
func installOutcome(update serverapi.PwUpdate, daemonOS string) string {
	switch update.State {
	case serverapi.PwUpdateInstalled:
		return fmt.Sprintf("Installed pw %s. %s", update.Version, movesOnto(daemonOS))
	case serverapi.PwUpdateNeedsAdmin:
		return fmt.Sprintf("Could not install pw %s: only an administrator can replace %s. %s", update.Version, update.Path, adminUpgradeHint(auth.ProgramName(), update.Canary, update.Host))
	}
	return fmt.Sprintf("Could not install pw %s: %s", update.Version, update.Error)
}

// linkPiko adds piko beside the pw the daemon installed, as pw upgrade does.
func linkPiko(pw string) {
	if path, err := pikolink.Link(pw); err != nil {
		fmt.Fprintf(os.Stderr, "piko daemon: did not add piko beside %s: %v\n", pw, err)
	} else if path != "" {
		fmt.Fprintf(os.Stderr, "piko daemon: added %s, so piko runs pw piko\n", path)
	}
}

func needsAdmin(err error, path string) bool {
	return errors.Is(err, fs.ErrPermission) && !canWriteBeside(path)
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
