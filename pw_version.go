package code

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// pwVersion is one pw's release and build. Canary builds share a release, so
// only their builds tell two of them apart.
type pwVersion struct{ release, build string }

// runningPw is the pw this process started as, which may since have been replaced on disk.
func runningPw() pwVersion {
	v := host.Current().Version()
	return pwVersion{v.Release, v.Build}
}

func daemonPw(status *serverapi.Status) pwVersion {
	return pwVersion{status.Version, status.BuildVersion}
}

func (v pwVersion) sameRelease(o pwVersion) bool {
	return v.release == o.release && v.build != "" && o.build != ""
}

func (v pwVersion) olderThan(o pwVersion) bool {
	if v.sameRelease(o) {
		return isOlder(v.build, o.build)
	}
	return isOlder(v.release, o.release)
}

// behind reports v older than the pw update names: by build on canary, whose builds share a release.
func (v pwVersion) behind(update *serverapi.PwUpdate) bool {
	if update.Canary {
		return isOlder(v.build, update.Version)
	}
	return isOlder(v.release, update.Version)
}

// isOlder reports a older than b; a version that fails to parse is never older.
func isOlder(a, b string) bool {
	av, err := semver.NewVersion(a)
	if err != nil {
		return false
	}
	bv, err := semver.NewVersion(b)
	if err != nil {
		return false
	}
	return av.LessThan(bv)
}

// beside is how a line names v next to o: by its build where its release alone wouldn't tell them apart.
func (v pwVersion) beside(o pwVersion) string {
	if v.sameRelease(o) {
		return v.build
	}
	return v.release
}

// pwAtTimeout covers a first run that antivirus software or Gatekeeper holds up to scan.
const pwAtTimeout = 60 * time.Second

// pwAt asks the pw binary at path which version it is, so a pw replaced on disk
// can be told apart from the one this process started as.
func pwAt(ctx context.Context, path string) (pwVersion, error) {
	ctx, cancel := context.WithTimeout(ctx, pwAtTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version=json").Output()
	if err != nil {
		return pwVersion{}, fmt.Errorf("could not read the version of %s: %w", path, err)
	}
	var v struct {
		Release string `json:"releaseVersion"`
		Build   string `json:"buildVersion"`
	}
	if err := json.Unmarshal(out, &v); err != nil || v.Release == "" {
		return pwVersion{}, fmt.Errorf("could not read the version of %s: it printed %q", path, out)
	}
	return pwVersion{v.Release, v.Build}, nil
}
