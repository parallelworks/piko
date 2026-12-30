package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/serverapi"
)

const outsideFileConfirmReason = serverapi.OutsideFileConfirmReason

type workspaceAccess struct {
	engine  *permissions.Engine
	confirm approval.ConfirmFunc // nil fails closed
	review  *approval.Reviewer
	hooks   *hooks.Engine
	notify  func(notices ...string)
	// Children share the root's read set but own their write set, so none inherits the plan-directory write grant.
	read         *approvedDirectories
	write        *approvedDirectories
	sessionFiles func(path string) bool
	isolation    *worktreeIsolation
}

func (w *workspaceAccess) set(kind pathguard.Access) *approvedDirectories {
	if kind == pathguard.Write {
		return w.write
	}
	return w.read
}

func (w *workspaceAccess) allows(kind pathguard.Access, path string) bool {
	return w.set(kind).contains(path) || (kind == pathguard.Read && w.write.contains(path))
}

func (w *workspaceAccess) grant(kind pathguard.Access, target string) {
	w.set(kind).add(grantRoot(target))
}

// target is canonical (fspath.ResolveSandboxed's result); a trailing separator marks a directory, as in Bash approvals.
func (w *workspaceAccess) authorize(ctx context.Context, tool string, rawArgs json.RawMessage, target string, kind pathguard.Access) (deny string, err error) {
	path := filepath.Clean(target)
	if w == nil {
		return failClosed(target), nil
	}
	if kind == pathguard.Read && w.sessionFiles != nil && w.sessionFiles(path) {
		return "", nil
	}
	// Directories added to the session open to every turn; the saved allowlist is the local owner's authority and never pre-approves a remote origin, and bypass does only up to the remote ceiling, as in Engine.Decide.
	remote := w.engine != nil && w.engine.RemoteTurn()
	if w.allows(kind, path) {
		return "", nil
	}
	if w.engine != nil && !w.engine.PlanGated() {
		mode, session := w.engine.Mode(), w.engine.SessionMode()
		if remote {
			ceiling := w.engine.RemoteCeiling()
			mode, session = permissions.Clamp(mode, ceiling), permissions.Clamp(session, ceiling)
		}
		// A child of a bypass session asks no one, but a read-only child still never writes.
		if mode == permissions.ModeBypass || (session == permissions.ModeBypass && (kind == pathguard.Read || mode != permissions.ModeReadOnly)) {
			return "", nil
		}
		// Auto mode reads anywhere unreviewed, its narrowed children too; where the data goes next is what the reviewer judges.
		if kind == pathguard.Read && session == permissions.ModeAuto {
			return "", nil
		}
		// Only a path-scoped entry such as ReadFile(/data/**) widens the scope; a bare tool entry must not.
		if !remote && mode != permissions.ModePlan && w.engine.Allowlist().MatchesResolvedPath(tool, path) {
			return "", nil
		}
	}
	outside := kind.Verb() + " outside the workspace"
	if w.review.Applies() {
		return "", w.review.Settle(ctx, tool, rawArgs, outsideFileConfirmReason)
	}
	if deny, settled := w.hookDecision(ctx, tool, rawArgs, outsideFileConfirmReason, outside); settled {
		return deny, nil
	}
	if w.confirm == nil {
		return failClosed(target), nil
	}
	set := w.set(kind)
	root, _ := grantRoot(target)
	// The prompt may be another agent's, whose answer this call waits for too.
	defer turnstop.HoldStall(ctx)()
	for {
		pending, owner := set.begin(root)
		if pending == nil {
			return "", nil
		}
		if !owner {
			select {
			case <-pending.done:
				if set.contains(path) {
					return "", nil
				}
				continue
			case <-ctx.Done():
				return "Error: " + outside + " was interrupted by user", nil
			}
		}
		err := w.prompt(ctx, tool, target, outsideFileConfirmReason)
		// An AllowDir answer already reached the set through ApprovePathsFromCommand during the confirm.
		set.finish(root, pending)
		return "", err
	}
}

// hookDecision reports whether a PermissionRequest hook settled the call, with the denial text when it refused.
func (w *workspaceAccess) hookDecision(ctx context.Context, tool string, rawArgs json.RawMessage, reason, denied string) (deny string, settled bool) {
	allowed, feedback, resolved, notices := hooks.ResolvePermissionRequest(ctx, w.hooks, tool, rawArgs, reason)
	if w.notify != nil {
		w.notify(notices...)
	}
	if !resolved {
		return "", false
	}
	if !allowed {
		return "Error: PermissionRequest hook denied " + denied + ": " + feedback, true
	}
	return "", true
}

func (w *workspaceAccess) prompt(ctx context.Context, tool, target, reason string) error {
	if ctx.Err() != nil {
		return errTurnEnded
	}
	hooks.NotifyPermissionPrompt(w.hooks, tool, reason)
	command := tool + " " + target
	if rej := approval.Refusal(w.confirm(ctx, tool, command, reason), command, reason); rej != nil {
		return rej
	}
	// A yes can come with the turn's end, and the tool behind it doesn't look again.
	if ctx.Err() != nil {
		return errTurnEnded
	}
	return nil
}

// The config check runs ahead of the outside-workspace ladder so a standing grant never reaches a settings file.
func (w *workspaceAccess) authorizeFileWrite(ctx context.Context, tool string, rawArgs json.RawMessage, workspace, resolved string, escaped error) (string, error) {
	if reason, denied := pathguard.ProtectedPathReason(workspace, resolved); reason != "" {
		return w.authorizeProtected(ctx, tool, rawArgs, workspace, resolved, reason, denied)
	}
	if escaped != nil {
		return w.authorize(ctx, tool, rawArgs, resolved, pathguard.Write)
	}
	return "", nil
}

// Grants and allow rules are what the workspace settings files decide, so nothing standing lifts a write into them.
func (w *workspaceAccess) authorizeProtected(ctx context.Context, tool string, rawArgs json.RawMessage, workspace, target, reason, denied string) (string, error) {
	if w == nil {
		return failClosedProtected(target, denied), nil
	}
	if reason == pathguard.UserSettingsReason && w.engine != nil && w.engine.RemoteTurn() {
		return remoteSettingsRefused(w.hooks, tool, rawArgs), nil
	}
	if w.engine != nil && w.engine.TurnMode() == permissions.ModeBypass {
		// Except in a file ask and deny rules load from while one is set, since the write could drop it.
		if !pathguard.HasAskOrDenyRules(w.engine) || !fspath.UnderAnyRoot(target, pathguard.RuleFiles(workspace)) {
			return "", nil
		}
		reason, denied = pathguard.RuleFileReason, pathguard.RuleFileDenied
	}
	if w.review.Applies() {
		return "", w.review.Settle(ctx, tool, rawArgs, reason)
	}
	if deny, settled := w.hookDecision(ctx, tool, rawArgs, reason, denied); settled {
		return deny, nil
	}
	if w.confirm == nil {
		return failClosedProtected(target, denied), nil
	}
	return "", w.prompt(ctx, tool, target, reason)
}

func (w *workspaceAccess) pathDenials(workspace string) pathguard.Rules {
	if w == nil {
		return nil
	}
	return pathguard.Denials(w.engine, workspace)
}

// denyPath is a file tool's error for a path a deny rule covers, as requested (made absolute, .. folded) or as resolved; "" when none does.
func (w *workspaceAccess) denyPath(workspace string, kind pathguard.Access, requested, resolved string) string {
	if w != nil && kind == pathguard.Write {
		if refused := w.isolation.refuseWrite(resolved); refused != "" {
			return refused
		}
	}
	return w.pathDenials(workspace).Refuse(workspace, kind, requested, resolved)
}

// askPath asks before a file tool touches a path an ask rule covers, as requested or as resolved; neither bypass, a hook's allow nor the reviewer answers it. It returns escaped still to settle, or nil after a person's yes: that prompt names the resolved path, so a link can't hide where it leads, while a hook is never shown it.
func (w *workspaceAccess) askPath(ctx context.Context, tool string, rawArgs json.RawMessage, workspace string, kind pathguard.Access, requested, resolved string, escaped error) (deny string, outside, err error) {
	if w == nil || hooks.AskAnswered(ctx) {
		return "", escaped, nil
	}
	requested = fspath.Abs(workspace, requested)
	d, _, ok := pathguard.Asks(w.engine, workspace).Match(kind, requested, resolved)
	if !ok {
		return "", escaped, nil
	}
	reason := permissions.AskReason(d.Raw)
	if deny, settled := w.hookDecision(ctx, tool, rawArgs, reason, tool+" "+requested); settled {
		return deny, escaped, nil
	}
	if w.confirm == nil {
		return "Error: " + tool + " requires confirmation but cannot prompt in this mode — " + reason + ".", escaped, nil
	}
	if err := w.prompt(ctx, tool, resolved, reason); err != nil {
		return "", escaped, err
	}
	return "", nil, nil
}

// remoteSettingsRefused answers a remote turn changing the user's settings, as PATCH /v1/remote-policy and a remote ! command are; no person, reviewer, hook or mode lifts it.
func remoteSettingsRefused(engine *hooks.Engine, tool string, args json.RawMessage) string {
	return remoteRefused(engine, tool, args, pathguard.RemoteSettingsRefusal)
}

func remoteRefused(engine *hooks.Engine, tool string, args json.RawMessage, refusal string) string {
	engine.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(tool, "", args, refusal, "mode"))
	return "Error: " + refusal + "."
}

func failClosedProtected(target, denied string) string {
	hint := " Re-run with --permission-mode bypass-permissions to allow."
	if denied == pathguard.RuleFileDenied {
		hint = ""
	}
	return "Error: " + denied + " (" + target + ") requires confirmation but cannot prompt in this mode." + hint
}

func failClosed(target string) string {
	path := filepath.Clean(target)
	root := path
	if !strings.HasSuffix(target, string(filepath.Separator)) {
		root = filepath.Dir(path)
	}
	return fmt.Sprintf("Error: %s is outside the workspace and requires confirmation but cannot prompt in this mode. Pass --add-dir %s or re-run with --permission-mode bypass-permissions to allow.", path, root)
}

// A missing path keeps the file shape: its parent is a directory that can exist, and whether the path exists must not leak before authorization.
func searchTarget(path string) string {
	if info, err := os.Stat(path); err == nil && info.IsDir() && !strings.HasSuffix(path, string(filepath.Separator)) {
		return path + string(filepath.Separator)
	}
	return path
}

func parseFileConfirm(command, reason string) (target string, kind pathguard.Access, ok bool) {
	tool, target, ok := serverapi.SplitFileConfirm(command, reason)
	if !ok {
		return "", 0, false
	}
	if permissions.CapabilityFor(tool) == permissions.CapEdit {
		kind = pathguard.Write
	}
	return target, kind, true
}
