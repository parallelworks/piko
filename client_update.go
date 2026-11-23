package code

import (
	"cmp"
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/core/cmd/cli/build"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/cmd/cli/internal/updatecheck"
	"github.com/parallelworks/core/internal/auth"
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
		if key, text := pwUpdateNotice(windowPw(), status); key != "" && key != shown {
			shown = key
			r.sendUI(tui.AmbientNoticeMsg{Text: text})
		}
	}
}

// pwVersion is one pw's release and build. Canary builds share a release, so
// only their builds tell two of them apart.
type pwVersion struct{ release, build string }

func windowPw() pwVersion { return pwVersion{build.ReleaseVersion, build.BuildVersion} }

func daemonPw(status *serverapi.Status) pwVersion {
	return pwVersion{status.Version, status.BuildVersion}
}

func (v pwVersion) sameRelease(o pwVersion) bool {
	return v.release == o.release && v.build != "" && o.build != ""
}

func (v pwVersion) olderThan(o pwVersion) bool {
	if v.sameRelease(o) {
		return updatecheck.IsOlder(v.build, o.build)
	}
	return updatecheck.IsOlder(v.release, o.release)
}

// behind reports v older than the pw update names: by build on canary, whose builds share a release.
func (v pwVersion) behind(update *serverapi.PwUpdate) bool {
	if update.Canary {
		return updatecheck.IsOlder(v.build, update.Version)
	}
	return updatecheck.IsOlder(v.release, update.Version)
}

// beside is how a line names v next to o: by its build where its release alone wouldn't tell them apart.
func (v pwVersion) beside(o pwVersion) string {
	if v.sameRelease(o) {
		return v.build
	}
	return v.release
}

// pwUpdateNotice is what a window running pw window says about its daemon's
// status, and a key that stays the same for as long as the news does.
func pwUpdateNotice(window pwVersion, status *serverapi.Status) (key, text string) {
	pw := auth.ProgramName()
	// Keyed by build, which is the release outside canary, as the daemon names the update it installs.
	installed := func(id, version string) (string, string) {
		return "installed:" + id, fmt.Sprintf("pw %s is installed. Reopen %s code to use it in this window; your session keeps running.", version, pw)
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
		return "admin:" + update.Version, fmt.Sprintf("pw %s is available, but only an administrator can replace %s. %s", update.Version, update.Path, adminUpgradeHint(pw, update))
	case serverapi.PwUpdateAvailable:
		if update.Canary {
			return "available:" + update.Version, fmt.Sprintf("A newer canary build of pw is available. Run `%s upgrade --canary` to install it.", pw)
		}
		return "available:" + update.Version, fmt.Sprintf("pw %s is available. Run `%s upgrade` to install it.", update.Version, pw)
	}
	return "", ""
}

// adminUpgradeHint names the platform outright: sudo on Linux resets HOME, so
// pw would find no credentials to learn it from.
func adminUpgradeHint(pw string, update *serverapi.PwUpdate) string {
	command := pw + " upgrade"
	switch {
	case update.Canary:
		command += " --canary"
	case update.Host != "":
		command += " --platform-host " + update.Host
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
		lines = append(lines, fmt.Sprintf("Window:      %s (reopen %s code to use %s)", window.beside(daemon), auth.ProgramName(), daemon.beside(window)))
	case daemon.olderThan(window):
		lines = append(lines, fmt.Sprintf("Window:      %s (the daemon moves to it once no session is open)", window.beside(daemon)))
	}
	if update := status.Update; update != nil && window.behind(update) {
		switch update.State {
		case serverapi.PwUpdateInstalling:
			lines = append(lines, fmt.Sprintf("Update:      installing %s", update.Version))
		case serverapi.PwUpdateInstalled:
			lines = append(lines, fmt.Sprintf("Update:      %s installed; reopen %s code to use it", update.Version, auth.ProgramName()))
		case serverapi.PwUpdateNeedsAdmin:
			lines = append(lines, fmt.Sprintf("Update:      %s available; needs administrator rights", update.Version))
		case serverapi.PwUpdateAvailable:
			lines = append(lines, fmt.Sprintf("Update:      %s available; run `%s upgrade`", update.Version, auth.ProgramName()))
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
