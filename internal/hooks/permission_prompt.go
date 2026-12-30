package hooks

import (
	"context"
	"encoding/json"
)

// ResolvePermissionRequest lets a PermissionRequest hook settle a confirmation
// before the dialog appears. resolved=false means show the dialog as usual;
// feedback is the reason for a denial, which also fires the PermissionDenied
// hooks; notices carry the dispatch's user-facing hook errors and system messages.
func ResolvePermissionRequest(ctx context.Context, engine *Engine, tool string, args json.RawMessage, reason string) (allowed bool, feedback string, resolved bool, notices []string) {
	if !engine.HasHooks(PermissionRequest) {
		return false, "", false, nil
	}
	out, err := engine.Dispatch(ctx, PermissionRequest, PermissionRequestInput(tool, args, reason))
	notices = Notices(out)
	if err != nil {
		notices = append(notices, "hook error: PermissionRequest dispatch failed: "+err.Error())
	}
	switch {
	case out.Permission == PermissionDeny || out.Block || !out.Continue:
		denyReason := Reason(out, "denied by PermissionRequest hook")
		engine.DispatchAsync(PermissionDenied, PermissionDeniedInput(tool, "", args, denyReason, "hook"))
		return false, denyReason, true, notices
	// The turn ended with a hook still judging the call, so another one's allow doesn't settle it.
	case ctx.Err() != nil:
		return false, "", false, notices
	case out.Permission == PermissionAllow:
		return true, "", true, notices
	default:
		return false, "", false, notices
	}
}

// NotifyPermissionPrompt fires the permission_prompt notification right before
// a confirmation dialog is shown.
func NotifyPermissionPrompt(engine *Engine, tool, reason string) {
	if engine == nil {
		return
	}
	engine.DispatchAsync(Notification, NotificationInput("permission_prompt", tool+" needs approval: "+reason))
}
