package code

import (
	"fmt"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

// outsideWriteAuth authorizes writes that resolve outside the workspace,
// mirroring ReadFile's outside-read flow: approved directories and bypass mode
// allow, a path-scoped allowlist entry (e.g. WriteFile(/tmp/**)) allows,
// otherwise the user confirms; nil confirm fails closed. WriteFile and
// EditFile share one approvedDirs map, so approving a directory once covers
// both.
type outsideWriteAuth struct {
	engine       *permissions.Engine
	confirm      func(command, reason string) (allowed bool, feedback string)
	approvedDirs map[string]bool
}

func (o *outsideWriteAuth) authorizeOutsideWrite(tool, path string) (string, bool) {
	if dirSetContains(o.approvedDirs, path) {
		return "", true
	}
	if o.engine != nil {
		switch o.engine.Mode() {
		case permissions.ModeBypass:
			return "", true
		case permissions.ModePlan:
			// Plan mode's hard constraints take precedence over the allowlist.
		default:
			if o.engine.Allowlist().MatchesResolvedPath(tool, path) {
				return "", true
			}
		}
	}
	if o.confirm == nil {
		return fmt.Sprintf("Error: %s is outside the workspace and requires confirmation but cannot prompt in this mode. Write within the workspace or re-run with --permission-mode bypass-permissions.", path), false
	}
	allowed, feedback := o.confirm(tool+" "+path, outsideFileConfirmReason)
	if !allowed {
		return denyMessage("Error: user denied writing outside the workspace", feedback), false
	}
	return "", true
}

func (o *outsideWriteAuth) approveDir(dir string) {
	o.approvedDirs[canonicalizePath(dir)] = true
}
