package code

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

const outsideFileConfirmReason = serverapi.OutsideFileConfirmReason

type accessKind uint8

const (
	accessRead accessKind = iota
	accessWrite
)

func (k accessKind) verb() string {
	if k == accessWrite {
		return "writing"
	}
	return "read"
}

type workspaceAccess struct {
	engine  *permissions.Engine
	confirm func(command, reason string) (allowed bool, feedback string) // nil fails closed
	hooks   *hooks.Engine
	notify  func(notices ...string)
	// Children share the root's read set but own their write set, so none inherits the plan-directory write grant.
	read  *approvedDirectories
	write *approvedDirectories
}

func (w *workspaceAccess) set(kind accessKind) *approvedDirectories {
	if kind == accessWrite {
		return w.write
	}
	return w.read
}

func (w *workspaceAccess) allows(kind accessKind, path string) bool {
	return w.set(kind).contains(path) || (kind == accessRead && w.write.contains(path))
}

func (w *workspaceAccess) grant(kind accessKind, target string) {
	w.set(kind).add(grantRoot(target))
}

// target is canonical (ResolveSandboxedPath's result); a trailing separator marks a directory, as in Bash approvals.
func (w *workspaceAccess) authorize(ctx context.Context, tool string, rawArgs json.RawMessage, target string, kind accessKind) (string, bool) {
	path := filepath.Clean(target)
	if w == nil {
		return failClosed(target), false
	}
	// Standing grants and the allowlist are the local owner's authority and never pre-approve a remote origin; bypass does only up to the remote ceiling, as in Engine.Decide.
	remote := w.engine != nil && w.engine.RemoteTurn()
	if !remote && w.allows(kind, path) {
		return "", true
	}
	if w.engine != nil && !w.engine.PlanGated() {
		mode, session := w.engine.Mode(), w.engine.SessionMode()
		if remote {
			ceiling := w.engine.RemoteCeiling()
			mode, session = permissions.Clamp(mode, ceiling), permissions.Clamp(session, ceiling)
		}
		// A read-only child of a bypass session reads anywhere its root can, but a write would widen a deliberately narrowed child.
		if mode == permissions.ModeBypass || (kind == accessRead && session == permissions.ModeBypass) {
			return "", true
		}
		// Only a path-scoped entry such as ReadFile(/data/**) widens the scope; a bare tool entry must not.
		if !remote && mode != permissions.ModePlan && w.engine.Allowlist().MatchesResolvedPath(tool, path) {
			return "", true
		}
	}
	allowed, feedback, resolved, notices := resolvePermissionRequest(ctx, w.hooks, tool, rawArgs, outsideFileConfirmReason)
	if w.notify != nil {
		w.notify(notices...)
	}
	if resolved {
		if !allowed {
			return denyMessage("Error: PermissionRequest hook denied "+kind.verb()+" outside the workspace", feedback), false
		}
		return "", true
	}
	if w.confirm == nil {
		return failClosed(target), false
	}
	// A remote turn never touches the grant set: coalescing on it would re-admit the local grants withheld above.
	if remote {
		return w.prompt(tool, rawArgs, target, kind)
	}
	set := w.set(kind)
	root, _ := grantRoot(target)
	for {
		pending, owner := set.begin(root)
		if pending == nil {
			return "", true
		}
		if !owner {
			select {
			case <-pending.done:
				if set.contains(path) {
					return "", true
				}
				continue
			case <-ctx.Done():
				return "Error: " + kind.verb() + " outside the workspace was interrupted by user", false
			}
		}
		deny, ok := w.prompt(tool, rawArgs, target, kind)
		// An AllowDir answer already reached the set through ApprovePathsFromCommand during the confirm.
		set.finish(root, pending)
		return deny, ok
	}
}

func (w *workspaceAccess) prompt(tool string, rawArgs json.RawMessage, target string, kind accessKind) (string, bool) {
	notifyPermissionPrompt(w.hooks, tool, outsideFileConfirmReason)
	allowed, feedback := w.confirm(tool+" "+target, outsideFileConfirmReason)
	if !allowed {
		w.hooks.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(tool, "", rawArgs, feedback, "user"))
		return denyMessage("Error: user denied "+kind.verb()+" outside the workspace", feedback), false
	}
	return "", true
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

func parseFileConfirm(command, reason string) (target string, kind accessKind, ok bool) {
	tool, target, ok := serverapi.SplitFileConfirm(command, reason)
	if !ok {
		return "", 0, false
	}
	if permissions.CapabilityFor(tool) == permissions.CapEdit {
		kind = accessWrite
	}
	return target, kind, true
}
