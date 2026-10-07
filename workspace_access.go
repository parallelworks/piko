package code

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/parallelworks/core/internal/paths"
)

const outsideFileConfirmReason = serverapi.OutsideFileConfirmReason

const (
	protectedConfigReason = "edits a pw code configuration file"
	protectedConfigDenied = "editing a pw code configuration file"
)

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
func (w *workspaceAccess) authorize(ctx context.Context, tool string, rawArgs json.RawMessage, target string, kind accessKind) (deny string, err error) {
	path := filepath.Clean(target)
	if w == nil {
		return failClosed(target), nil
	}
	// Standing grants and the allowlist are the local owner's authority and never pre-approve a remote origin; bypass does only up to the remote ceiling, as in Engine.Decide.
	remote := w.engine != nil && w.engine.RemoteTurn()
	if !remote && w.allows(kind, path) {
		return "", nil
	}
	if w.engine != nil && !w.engine.PlanGated() {
		mode, session := w.engine.Mode(), w.engine.SessionMode()
		if remote {
			ceiling := w.engine.RemoteCeiling()
			mode, session = permissions.Clamp(mode, ceiling), permissions.Clamp(session, ceiling)
		}
		// A read-only child of a bypass session reads anywhere its root can, but a write would widen a deliberately narrowed child.
		if mode == permissions.ModeBypass || (kind == accessRead && session == permissions.ModeBypass) {
			return "", nil
		}
		// Only a path-scoped entry such as ReadFile(/data/**) widens the scope; a bare tool entry must not.
		if !remote && mode != permissions.ModePlan && w.engine.Allowlist().MatchesResolvedPath(tool, path) {
			return "", nil
		}
	}
	outside := kind.verb() + " outside the workspace"
	if deny, settled := w.hookDecision(ctx, tool, rawArgs, outsideFileConfirmReason, outside); settled {
		return deny, nil
	}
	if w.confirm == nil {
		return failClosed(target), nil
	}
	// A remote turn never touches the grant set: coalescing on it would re-admit the local grants withheld above.
	if remote {
		return "", w.prompt(tool, target, outsideFileConfirmReason)
	}
	set := w.set(kind)
	root, _ := grantRoot(target)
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
		err := w.prompt(tool, target, outsideFileConfirmReason)
		// An AllowDir answer already reached the set through ApprovePathsFromCommand during the confirm.
		set.finish(root, pending)
		return "", err
	}
}

// hookDecision reports whether a PermissionRequest hook settled the call, with the denial text when it refused.
func (w *workspaceAccess) hookDecision(ctx context.Context, tool string, rawArgs json.RawMessage, reason, denied string) (deny string, settled bool) {
	allowed, feedback, resolved, notices := resolvePermissionRequest(ctx, w.hooks, tool, rawArgs, reason)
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

func (w *workspaceAccess) prompt(tool, target, reason string) error {
	notifyPermissionPrompt(w.hooks, tool, reason)
	if allowed, feedback := w.confirm(tool+" "+target, reason); !allowed {
		return &rejection{feedback: feedback}
	}
	return nil
}

// The config check runs ahead of the outside-workspace ladder so a standing grant never reaches a settings file.
func (w *workspaceAccess) authorizeFileWrite(ctx context.Context, tool string, rawArgs json.RawMessage, workspace, resolved string, escaped error) (string, error) {
	if protectedConfigPath(workspace, resolved) {
		return w.authorizeProtected(ctx, tool, rawArgs, resolved)
	}
	if escaped != nil {
		return w.authorize(ctx, tool, rawArgs, resolved, accessWrite)
	}
	return "", nil
}

// Grants and allow rules are what the workspace settings files decide, so nothing standing lifts a write into them.
func (w *workspaceAccess) authorizeProtected(ctx context.Context, tool string, rawArgs json.RawMessage, target string) (string, error) {
	if w == nil {
		return failClosedProtected(target), nil
	}
	// Unlike authorize, no remote ceiling lifts this: a config write from a remote origin is approved in person.
	if w.engine != nil && !w.engine.RemoteTurn() && w.engine.Mode() == permissions.ModeBypass {
		return "", nil
	}
	if deny, settled := w.hookDecision(ctx, tool, rawArgs, protectedConfigReason, protectedConfigDenied); settled {
		return deny, nil
	}
	if w.confirm == nil {
		return failClosedProtected(target), nil
	}
	return "", w.prompt(tool, target, protectedConfigReason)
}

func failClosedProtected(target string) string {
	return "Error: " + target + " is a pw code configuration file and requires confirmation but cannot prompt in this mode. Re-run with --permission-mode bypass-permissions to allow."
}

func protectedConfigPath(workspace, resolved string) bool {
	return underAnyRoot(resolved, protectedConfigRoots(workspace))
}

// A workspace kept under a user root, such as ~/.agents/proj, keeps only its own roots; otherwise every file in it would confirm.
func protectedConfigRoots(workspace string) []string {
	workspace = canonicalizePath(workspace)
	roots := []string{canonicalizeAncestor(filepath.Join(workspace, ".mcp.json")), canonicalizeAncestor(filepath.Join(workspace, ".agents"))}
	// Loaded from outside a subdirectory or worktree workspace: the ancestors' skills and the repository-root local file.
	for _, loaded := range append(settings.WorkspaceSkillRoots(workspace), settings.ProjectSettingsPath(workspace, "settings.local.json")) {
		if resolved := canonicalizeAncestor(loaded); !underAnyRoot(resolved, roots) {
			roots = append(roots, resolved)
		}
	}
	var user []string
	if base, err := paths.ConfigBase(); err == nil {
		user = append(user, filepath.Join(base, "pw"), filepath.Join(base, "agents"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		user = append(user, filepath.Join(home, ".agents"))
	}
	for _, root := range user {
		if root = canonicalizeAncestor(root); filepath.IsAbs(root) && !underRoot(workspace, root) {
			roots = append(roots, root)
		}
	}
	return roots
}

func underAnyRoot(path string, roots []string) bool {
	return slices.ContainsFunc(roots, func(root string) bool { return underRoot(path, root) })
}

// Case is folded because a case-insensitive filesystem makes .Agents the same directory.
func underRoot(path, root string) bool {
	if len(path) < len(root) || !strings.EqualFold(path[:len(root)], root) {
		return false
	}
	return len(path) == len(root) || path[len(root)] == filepath.Separator
}

// Inspections keep the ordinary shell confirm; other commands naming pw code's config confirm ahead of any rule or local bypass.
func protectedConfigWrite(engine *permissions.Engine, v permissions.BashValidationResult, command, workspace, workdir string) bool {
	if engine.Mode() == permissions.ModeBypass && !engine.RemoteTurn() {
		return false
	}
	if _, inspects := permissions.InspectsOnly(command); inspects && v.Risk == permissions.BashRiskReadOnly {
		return false
	}
	return namesProtectedConfig(command, workspace, workdir)
}

// Operators split rather than trim, so `echo x>.mcp.json` and `--output=.mcp.json` expose the path.
func namesProtectedConfig(command, workspace, workdir string) bool {
	roots := protectedConfigRoots(workspace)
	home, _ := os.UserHomeDir()
	for _, tok := range strings.FieldsFunc(command, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(`;&|<>()"'=`, r) }) {
		if strings.HasPrefix(tok, "-") {
			continue
		}
		for _, prefix := range []string{"~/", "$HOME/", "${HOME}/"} {
			if rest, ok := strings.CutPrefix(tok, prefix); ok && home != "" {
				tok = filepath.Join(home, rest)
				break
			}
		}
		if resolved, _ := ResolveSandboxedPath(workdir, tok); underAnyRoot(resolved, roots) {
			return true
		}
	}
	return false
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
