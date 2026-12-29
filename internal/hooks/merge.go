package hooks

import "strings"

// merge folds all hook results for one event into an Outcome. Results are in
// config order; deterministic except updatedInput, where last-finished wins.
func merge(results []hookResult) Outcome {
	out := Outcome{Continue: true}

	lastFinished := -1
	for _, r := range results {
		if r.hookErr != nil {
			out.HookErrors = append(out.HookErrors, *r.hookErr)
			continue
		}
		if r.noContinue {
			out.Continue = false
			if out.StopReason == "" {
				out.StopReason = r.stopReason
			}
		}
		if r.block {
			out.Block = true
			out.BlockReason = joinReasons(out.BlockReason, r.blockReason)
		}
		out.Permission, out.PermissionReason = strongerPermission(
			out.Permission, out.PermissionReason, r.permission, r.permReason)
		if r.updatedInput != nil && r.finished > lastFinished {
			out.UpdatedInput = r.updatedInput
			lastFinished = r.finished
		}
		if r.addedContext != "" {
			out.AdditionalContext = append(out.AdditionalContext, r.addedContext)
		}
		if r.systemMessage != "" {
			out.SystemMessages = append(out.SystemMessages, r.systemMessage)
		}
		if r.worktreePath != "" {
			out.WorktreePath = r.worktreePath
		}
	}
	return out
}

// strongerPermission keeps the higher-severity decision: deny > ask > allow > "".
// Of hooks that decide alike, the first that gives a reason is quoted.
func strongerPermission(cur PermissionDecision, curReason string, next PermissionDecision, nextReason string) (PermissionDecision, string) {
	if rank(next) > rank(cur) || next == cur && strings.TrimSpace(curReason) == "" && strings.TrimSpace(nextReason) != "" {
		return next, nextReason
	}
	return cur, curReason
}

func rank(p PermissionDecision) int {
	switch p {
	case PermissionDeny:
		return 3
	case PermissionAsk:
		return 2
	case PermissionAllow:
		return 1
	default:
		return 0
	}
}

func joinReasons(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "\n" + b
	}
}
