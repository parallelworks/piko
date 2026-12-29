package hooks

import (
	"context"
	"errors"
)

// runAgent delegates to a bounded read-only mini agent that can inspect the
// workspace before returning its {ok, reason} verdict.
func runAgent(ctx context.Context, deps Deps, def HookDef, payload []byte) execResult {
	if deps.Agent == nil {
		return execResult{err: errors.New("agent hook skipped: no agent runner available")}
	}
	prompt := expandArguments(def.Prompt, payload) + VerdictInstruction
	ok, reason, err := deps.Agent.RunHookAgent(ctx, prompt, def.Prompt)
	if err != nil {
		return execResult{err: err}
	}
	if !ok {
		return execResult{exitCode: 2, stderr: []byte(reason)}
	}
	return execResult{}
}
