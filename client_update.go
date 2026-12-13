package code

import (
	"cmp"
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
)

var (
	// pwUpdateFirstWatch lets a daemon that just started finish its first check.
	pwUpdateFirstWatch    = 10 * time.Second
	pwUpdateWatchInterval = 5 * time.Minute
)

// watchPwUpdates tells this window, once each, about a newer pw its daemon
// installed or found. A window attached to another machine's daemon is told
// nothing: that pw is not the one this terminal runs.
func (r *ClientRunner) watchPwUpdates(ctx context.Context) {
	if r.remote || !releaseBuild() {
		return
	}
	shown := ""
	wait := pwUpdateFirstWatch
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = pwUpdateWatchInterval
		status, err := r.conn.status(ctx)
		if err != nil {
			continue
		}
		if key, text := pwUpdateNotice(runningPw(), status); key != "" && key != shown {
			shown = key
			r.sendUI(tui.AmbientNoticeMsg{Text: text})
		}
	}
}

// pwUpdateNotice is what a window running pw window says about its daemon's
// status, and a key that stays the same for as long as the news does.
func pwUpdateNotice(window pwVersion, status *serverapi.Status) (key, text string) {
	pw := host.Current().ProgramName()
	// Keyed by build, which is the release outside canary, as the daemon names the update it installs.
	installed := func(id, version string) (string, string) {
		return "installed:" + id, fmt.Sprintf("pw %s is installed. Type /upgrade to reopen this window on it; your session keeps running.", version)
	}
	if daemon := daemonPw(status); window.olderThan(daemon) {
		return installed(cmp.Or(daemon.build, daemon.release), daemon.beside(window))
	}
	update := status.Update
	if update == nil || !window.behind(update) {
		if status.Health == serverapi.HealthExecutableReplaced {
			return "replaced", "pw was updated after its background daemon started. The daemon moves to the new version once no session is open."
		}
		return "", ""
	}
	switch update.State {
	case serverapi.PwUpdateInstalled:
		return installed(update.Version, update.Version)
	case serverapi.PwUpdateNeedsAdmin:
		return "admin:" + update.Version, fmt.Sprintf("pw %s is available, but only an administrator can replace %s. %s", update.Version, update.Path, adminUpgradeHint(pw, update.Canary, update.Host))
	case serverapi.PwUpdateAvailable:
		if update.Canary {
			return "available:" + update.Version, "A newer canary build of pw is available. Type /upgrade to install it."
		}
		return "available:" + update.Version, fmt.Sprintf("pw %s is available. Type /upgrade to install it.", update.Version)
	}
	return "", ""
}

// adminUpgradeHint names the platform outright: sudo on Linux resets HOME, so
// pw would find no credentials to learn it from.
func adminUpgradeHint(pw string, canary bool, host string) string {
	command := pw + " upgrade"
	switch {
	case canary:
		command += " --canary"
	case host != "":
		command += " --platform-host " + host
	}
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("Run `%s` in a terminal opened as administrator.", command)
	}
	return fmt.Sprintf("Run `sudo %s`.", command)
}

// statusUpdateLines are the lines /status adds under the daemon's version for this window.
func statusUpdateLines(window pwVersion, status *serverapi.Status) []string {
	var lines []string
	switch daemon := daemonPw(status); {
	case window.olderThan(daemon):
		lines = append(lines, fmt.Sprintf("Window:      %s (type /upgrade to use %s)", window.beside(daemon), daemon.beside(window)))
	case daemon.olderThan(window):
		lines = append(lines, fmt.Sprintf("Window:      %s (the daemon moves to it once no session is open)", window.beside(daemon)))
	}
	if update := status.Update; update != nil && window.behind(update) {
		switch update.State {
		case serverapi.PwUpdateInstalling:
			lines = append(lines, fmt.Sprintf("Update:      installing %s", update.Version))
		case serverapi.PwUpdateInstalled:
			lines = append(lines, fmt.Sprintf("Update:      %s installed; type /upgrade to use it", update.Version))
		case serverapi.PwUpdateNeedsAdmin:
			lines = append(lines, fmt.Sprintf("Update:      %s available; needs administrator rights", update.Version))
		case serverapi.PwUpdateAvailable:
			lines = append(lines, fmt.Sprintf("Update:      %s available; type /upgrade", update.Version))
		}
	}
	return lines
}

// withStatusUpdate puts statusUpdateLines under the Version line of the daemon's /status answer.
func withStatusUpdate(output string, window pwVersion, status *serverapi.Status) string {
	extra := statusUpdateLines(window, status)
	if len(extra) == 0 {
		return output
	}
	lines := strings.Split(output, "\n")
	at := len(lines)
	if i := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, "Version:") }); i >= 0 {
		at = i + 1
	}
	return strings.Join(slices.Insert(lines, at, extra...), "\n")
}
