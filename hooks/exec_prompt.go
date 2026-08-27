package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// VerdictInstruction is the reply contract ParseVerdict reads. Exported so
// callers outside the engine that ask the same yes/no question — /goal's
// evaluator — state it identically.
const VerdictInstruction = "\n\nRespond with only a JSON object: {\"ok\": boolean, \"reason\": string}."

// runPrompt asks the LLM a yes/no question about the event; {"ok": false}
// behaves like a blocking (exit 2) result, unparseable replies fail open.
func runPrompt(ctx context.Context, deps Deps, def HookDef, payload []byte) execResult {
	if deps.Completer == nil {
		return execResult{err: errors.New("prompt hook skipped: no model completer available")}
	}
	prompt := expandArguments(def.Prompt, payload) + VerdictInstruction
	reply, err := deps.Completer.Complete(ctx, def.Model, prompt)
	if err != nil {
		return execResult{err: err}
	}
	return verdictResult(reply, def)
}

// verdictResult maps an {ok, reason} model reply onto exit-code semantics.
func verdictResult(reply string, def HookDef) execResult {
	ok, reason, err := ParseVerdict(reply)
	if err != nil {
		// interpret() picks the failure direction: tool guards fail closed,
		// everything else fails open.
		return execResult{err: errors.New(def.kind() + " hook returned an unparseable verdict")}
	}
	if !ok {
		return execResult{exitCode: 2, stderr: []byte(reason)}
	}
	return execResult{}
}

// ParseVerdict extracts the {ok, reason} object from a model reply, tolerating
// fences and surrounding prose. Exported for the agent-hook bridge.
func ParseVerdict(reply string) (ok bool, reason string, err error) {
	var v struct {
		OK     bool   `json:"ok"`
		Reason string `json:"reason"`
	}
	start := strings.IndexByte(reply, '{')
	end := strings.LastIndexByte(reply, '}')
	if start < 0 || end <= start {
		return false, "", errors.New("no JSON object in reply")
	}
	if err := json.Unmarshal([]byte(reply[start:end+1]), &v); err != nil {
		return false, "", err
	}
	return v.OK, v.Reason, nil
}
