package hooks

import "context"

type ctxKey int

const preApprovedKey ctxKey = iota

// WithPreApproved marks the tool call as approved by a PreToolUse hook (or an
// already-answered hook "ask"), so downstream confirmation prompts are skipped.
// It never overrides permission-engine denials or hard-blocked commands.
func WithPreApproved(ctx context.Context) context.Context {
	return context.WithValue(ctx, preApprovedKey, true)
}

// WithoutPreApproved clears a pending pre-approval so it cannot cross into a
// spawned subagent: a hook approving the delegating call must not blanket-approve
// every tool the delegate then runs.
func WithoutPreApproved(ctx context.Context) context.Context {
	return context.WithValue(ctx, preApprovedKey, false)
}

// PreApproved reports whether a hook already approved this tool call.
func PreApproved(ctx context.Context) bool {
	v, _ := ctx.Value(preApprovedKey).(bool)
	return v
}
