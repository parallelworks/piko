package code

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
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
	// notify surfaces hook notices from the confirm path (set by
	// attachRegistryHooks; nil in tests).
	notify func(notices ...string)
}

func (o *outsideWriteAuth) authorizeOutsideWrite(ctx context.Context, hookEngine *hooks.Engine, tool, path string, rawArgs json.RawMessage) (string, bool) {
	// A remote turn withholds the local user's standing authority (the saved
	// allowlist and any directory approved earlier this session), as Engine.Decide
	// does: the daemon strips AllowDir from remote approvals, so those grants are
	// provably the owner's and must not pre-approve a remote origin's write.
	remote := o.engine != nil && o.engine.RemoteTurn()
	if !remote && dirSetContains(o.approvedDirs, path) {
		return "", true
	}
	if o.engine != nil {
		switch o.engine.Mode() {
		case permissions.ModeBypass:
			if !remote {
				return "", true
			}
		case permissions.ModePlan:
			// Plan mode's hard constraints take precedence over the allowlist.
		default:
			if !remote && o.engine.Allowlist().MatchesResolvedPath(tool, path) {
				return "", true
			}
		}
	}
	// A PermissionRequest hook can settle the confirmation before the dialog
	// appears, mirroring the Bash and MCP confirm sites.
	allowed, feedback, resolved, notices := resolvePermissionRequest(ctx, hookEngine, tool, rawArgs, outsideFileConfirmReason)
	if o.notify != nil {
		o.notify(notices...)
	}
	if resolved {
		if !allowed {
			return denyMessage("Error: PermissionRequest hook denied writing outside the workspace", feedback), false
		}
		return "", true
	}
	if o.confirm == nil {
		return fmt.Sprintf("Error: %s is outside the workspace and requires confirmation but cannot prompt in this mode. Write within the workspace or re-run with --permission-mode bypass-permissions.", path), false
	}
	notifyPermissionPrompt(hookEngine, tool, outsideFileConfirmReason)
	allowed, feedback = o.confirm(tool+" "+path, outsideFileConfirmReason)
	if !allowed {
		hookEngine.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(tool, "", rawArgs, feedback, "user"))
		return denyMessage("Error: user denied writing outside the workspace", feedback), false
	}
	return "", true
}

func (o *outsideWriteAuth) approveDir(dir string) {
	o.approvedDirs[canonicalizePath(dir)] = true
}
