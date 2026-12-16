package hooks

import "context"

type ctxKey int

const preApprovedKey ctxKey = iota

type approval int

const (
	notApproved approval = iota
	hookApproved
	askAnswered
)

// WithPreApproved marks the tool call as approved by a PreToolUse hook's allow, so downstream confirmation prompts are skipped.
// It never overrides permission-engine denials, hard-blocked commands or an ask rule.
func WithPreApproved(ctx context.Context) context.Context {
	return context.WithValue(ctx, preApprovedKey, hookApproved)
}

// WithAskAnswered marks the tool call as approved by a person at a PreToolUse hook's "ask", which settles its ask rules too.
func WithAskAnswered(ctx context.Context) context.Context {
	return context.WithValue(ctx, preApprovedKey, askAnswered)
}

// WithoutPreApproved clears a pending pre-approval so it cannot cross into a
// spawned subagent: a hook approving the delegating call must not blanket-approve
// every tool the delegate then runs.
func WithoutPreApproved(ctx context.Context) context.Context {
	return context.WithValue(ctx, preApprovedKey, notApproved)
}

// PreApproved reports whether a hook, or a person at a hook's "ask", already approved this tool call.
func PreApproved(ctx context.Context) bool {
	v, _ := ctx.Value(preApprovedKey).(approval)
	return v != notApproved
}

// AskAnswered reports whether a person approved this tool call at a hook's "ask".
func AskAnswered(ctx context.Context) bool {
	v, _ := ctx.Value(preApprovedKey).(approval)
	return v == askAnswered
}
