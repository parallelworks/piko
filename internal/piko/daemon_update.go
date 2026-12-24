package piko

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const pwUpdateInterval = time.Hour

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
	updater host.Updater
	client  func() *parallelworks.Client
	// onDisk reads the version of the pw at path.
	onDisk func(ctx context.Context) (pwVersion, error)
	// enabled reports the member's and organization's settings turning automatic updates on.
	enabled func(ctx context.Context) bool
	// paused is true while the binary at path is already being replaced.
	paused func() bool
}

func newPwUpdater(s *appServer) *pwUpdater {
	return &pwUpdater{
		life:    s.ctx,
		path:    s.execPath,
		changed: s.lists.notifyStatus,
		updater: host.Current(),
		client:  s.sdkClient,
		onDisk: func(ctx context.Context) (pwVersion, error) {
			return pwAt(ctx, s.execPath)
		},
		enabled: func(ctx context.Context) bool {
			// Read now: a failed read must not leave the organization's choice out.
			if !config.Organization.Fetch(ctx, s.sdkClient()) {
				return false
			}
			own, err := settings.LoadCodeStrict()
			return autoUpdateWanted(own, err)
		},
		paused: func() bool { return s.handoff.Load() != nil || s.executableReplaced() },
	}
}

// autoUpdateWanted is the member's autoUpdate, or the organization's wherever it
// sets one, as each organization setting replaces the member's. A settings file
// pw can't read leaves no choice of the member's to go by, so then only the
// organization's can turn updates on.
func autoUpdateWanted(own settings.CodeSettings, ownErr error) bool {
	if ownErr != nil && !config.Organization.Sets("autoUpdate") {
		return false
	}
	config.Organization.Apply(&own)
	return own.AutoUpdateEnabled()
}

// pwInstallTimeout bounds the download, which has no timeout of its own: a stalled one would hold the update at installing for good.
var pwInstallTimeout = 30 * time.Minute

// install puts the platform's newer pw over the daemon's binary.
func (u *pwUpdater) install(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, pwInstallTimeout)
	defer cancel()
	return u.updater.InstallNewer(ctx, u.client(), u.path)
}

// prepare reads the pw at path and finds the platform's, nil when that is no newer.
func (u *pwUpdater) prepare(ctx context.Context) (pwVersion, host.Pending, error) {
	onDisk, err := u.onDisk(ctx)
	if err != nil {
		onDisk = runningPw()
	}
	newer, err := u.updater.Prepare(ctx, u.client(), host.Version{Release: onDisk.release, Build: onDisk.build})
	if errors.Is(err, host.ErrNotNewer) {
		return onDisk, nil, nil
	}
	return onDisk, newer, err
}

// releaseBuild reports a pw built for release, the only kind the platform has a newer one of.
func releaseBuild() bool {
	return !host.Current().Development()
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
	found := u.updater.Check(ctx, u.client())
	install := found != nil && u.path != "" && u.updater.MayAutoUpdate(ctx) && u.enabled(ctx)
	// An /upgrade that started while this checked owns the update; one that has since installed paused the check.
	if !u.busy.CompareAndSwap(false, true) {
		return pwUpdateInterval
	}
	defer u.busy.Store(false)
	if u.paused() {
		return pwUpdateInterval
	}
	if found == nil {
		u.set(nil)
		return pwUpdateInterval
	}
	update := serverapi.PwUpdate{Version: found.Version, Canary: found.Canary, Path: u.path, Host: found.Host, State: serverapi.PwUpdateAvailable}
	if !install {
		u.set(&update)
		return pwUpdateInterval
	}
	update.State = serverapi.PwUpdateInstalling
	u.set(&update)
	err := u.install(ctx)
	after, times := u.updater.Retry(err)
	retry := u.retries < times
	wait := pwUpdateInterval
	if retry {
		u.retries++
		wait = after
	} else {
		u.retries = 0
	}
	switch {
	case err == nil:
		update.State = serverapi.PwUpdateInstalled
	case errors.Is(err, host.ErrNotNewer):
		u.set(nil)
		return wait
	case needsAdmin(err, u.path):
		update.State = serverapi.PwUpdateNeedsAdmin
	case retry:
		update.State, update.Error = serverapi.PwUpdateAvailable, err.Error()
	default:
		fmt.Fprintf(os.Stderr, "piko daemon: could not update pw to %s: %v\n", found.Version, err)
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
		return answer(fmt.Sprintf("This pw is a development build, so /upgrade leaves it as it is. Run `%s upgrade` to replace it with the platform's.", host.Current().ProgramName()))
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
	found := newer.Update()
	update := serverapi.PwUpdate{Version: found.Version, Canary: found.Canary, Host: found.Host, Path: u.path, State: serverapi.PwUpdateInstalling}
	u.set(&update)
	go func() {
		defer u.busy.Store(false)
		defer recoverDaemonGoroutine("installing pw")
		ctx, cancel := context.WithTimeout(u.life, pwInstallTimeout)
		defer cancel()
		err := newer.Install(ctx, u.path, func(percent int) {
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
	return serverapi.UpgradeResponse{Output: fmt.Sprintf("Installing pw %s.", found.Version), Installing: found.Version}, nil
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
		return fmt.Sprintf("Could not install pw %s: only an administrator can replace %s. %s", update.Version, update.Path, adminHint(update))
	}
	return fmt.Sprintf("Could not install pw %s: %s", update.Version, update.Error)
}

func adminHint(update serverapi.PwUpdate) string {
	return host.Current().AdminHint(host.Update{Version: update.Version, Canary: update.Canary, Host: update.Host})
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
