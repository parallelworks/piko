package code

import (
	"context"
	"fmt"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/internal/auth"
	"github.com/parallelworks/core/internal/pikolink"
)

var pwFollowInterval = 500 * time.Millisecond

// UpgradePw runs /upgrade on the daemon, which needs no session, follows the
// install it starts, and reopens this window once the pw it runs from on disk
// is newer than it.
func (r *ClientRunner) UpgradePw(ctx context.Context) (tui.PwUpgradeResult, error) {
	out, err := r.conn.upgrade(ctx)
	if daemonRouteMissing(err) {
		return tui.PwUpgradeResult{Answer: fmt.Sprintf("piko's background service on this computer predates /upgrade. Run `%s upgrade` instead.", auth.ProgramName())}, nil
	}
	if err != nil {
		// A pw already installed needs no platform to reopen on.
		if version, ok := r.reopenVersion(ctx); ok {
			return tui.PwUpgradeResult{Reopen: version}, nil
		}
		return tui.PwUpgradeResult{}, err
	}
	var last *serverapi.Status
	if out.Installing != "" {
		last = r.followPwInstall(ctx)
		if ctx.Err() != nil {
			return tui.PwUpgradeResult{}, ctx.Err()
		}
	}
	if version, ok := r.reopenVersion(ctx); ok {
		return tui.PwUpgradeResult{Reopen: version}, nil
	}
	if out.Installing == "" {
		return tui.PwUpgradeResult{Answer: out.Output}, nil
	}
	return tui.PwUpgradeResult{Answer: followedOutcome(out.Installing, last)}, nil
}

// reopenVersion names the pw on disk this window reopens on, when it is newer than the one it runs.
func (r *ClientRunner) reopenVersion(ctx context.Context) (string, bool) {
	// A window attached to another computer runs this computer's pw, which /upgrade didn't touch.
	if r.remote {
		return "", false
	}
	exe, err := pikolink.Executable()
	if err != nil {
		return "", false
	}
	return reopenOn(runningPw(), func() (pwVersion, error) { return pwAt(ctx, exe) })
}

// followPwInstall shows the window the daemon's install until it ends, and returns the last status the daemon gave.
func (r *ClientRunner) followPwInstall(ctx context.Context) *serverapi.Status {
	ctx, cancel := context.WithTimeout(ctx, pwInstallTimeout)
	defer cancel()
	var last *serverapi.Status
	for {
		// A status that fails is a daemon handing over, which answers again from the new pw.
		if status, err := r.conn.status(ctx); err == nil {
			last = status
			update := status.Update
			if update == nil || update.State != serverapi.PwUpdateInstalling {
				return last
			}
			r.sendUI(tui.PwUpgradeProgressMsg{Version: update.Version, Percent: update.Progress})
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(pwFollowInterval):
		}
	}
}

// followedOutcome says how the install of version ended, from the last status its daemon gave.
func followedOutcome(version string, last *serverapi.Status) string {
	if last == nil {
		return fmt.Sprintf("pw %s is still being installed.", version)
	}
	if update := last.Update; update != nil && update.Version == version {
		return installOutcome(*update, last.Os)
	}
	// A daemon with nothing to report has moved onto the pw it installed.
	return installOutcome(serverapi.PwUpdate{Version: version, State: serverapi.PwUpdateInstalled}, last.Os)
}

// reopenOn names the pw on disk a window running running reopens on, when it is newer.
func reopenOn(running pwVersion, onDisk func() (pwVersion, error)) (string, bool) {
	disk, err := onDisk()
	if err != nil || !running.olderThan(disk) {
		return "", false
	}
	return disk.beside(running), true
}
