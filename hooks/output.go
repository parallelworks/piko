package hooks

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// execResult is the raw outcome of one hook run. Non-command handlers
// synthesize exit codes so all five types share one interpretation path:
// 0 = success (stdout may be reply JSON), 2 = blocking error (stderr is the
// reason), anything else = non-blocking error.
type execResult struct {
	exitCode  int
	stdout    []byte
	stderr    []byte
	truncated bool  // stdout/body exceeded the output cap
	err       error // spawn/transport failure; treated as non-blocking
}

// permissionDecisionObject is the nested decision reply.
type permissionDecisionObject struct {
	Behavior     string          `json:"behavior,omitempty"` // "allow" | "deny"
	Message      string          `json:"message,omitempty"`
	UpdatedInput json.RawMessage `json:"updatedInput,omitempty"`
}

// hookSpecificOutput is the hookSpecificOutput reply object.
type hookSpecificOutput struct {
	HookEventName            string                    `json:"hookEventName,omitempty"`
	PermissionDecision       string                    `json:"permissionDecision,omitempty"`
	PermissionDecisionReason string                    `json:"permissionDecisionReason,omitempty"`
	Decision                 *permissionDecisionObject `json:"decision,omitempty"`
	UpdatedInput             json.RawMessage           `json:"updatedInput,omitempty"`
	AdditionalContext        string                    `json:"additionalContext,omitempty"`
	WorktreePath             string                    `json:"worktreePath,omitempty"`
}

// hookOutput is the stdout reply JSON.
type hookOutput struct {
	Continue           *bool               `json:"continue,omitempty"`
	StopReason         string              `json:"stopReason,omitempty"`
	Decision           string              `json:"decision,omitempty"` // "block" ("approve" legacy-accepted)
	Reason             string              `json:"reason,omitempty"`
	SuppressOutput     bool                `json:"suppressOutput,omitempty"` // accepted for CC schema parity; unused
	SystemMessage      string              `json:"systemMessage,omitempty"`
	UpdatedInput       json.RawMessage     `json:"updatedInput,omitempty"`
	AdditionalContext  string              `json:"additionalContext,omitempty"`
	HookSpecificOutput *hookSpecificOutput `json:"hookSpecificOutput,omitempty"`
}

// hookResult is one hook's interpreted contribution, ready for merging.
type hookResult struct {
	finished int // completion sequence number (last-finished updatedInput wins)

	noContinue    bool
	stopReason    string
	block         bool
	blockReason   string
	permission    PermissionDecision
	permReason    string
	updatedInput  []byte
	addedContext  string
	systemMessage string
	worktreePath  string
	hookErr       *HookError // non-blocking failure
}

// interpret applies the shared exit-code and reply-JSON semantics for one run.
func interpret(ev Event, def HookDef, r execResult) hookResult {
	res := hookResult{}
	spec, _ := Spec(ev)

	if r.err != nil {
		// LLM-backed tool guards fail closed: a timeout or garbage verdict must
		// not silently bypass the check they implement. Other events keep
		// fail-open (blocking Stop/PreCompact on a flaky hook inverts intent).
		if (ev == PreToolUse || ev == PermissionRequest) && (def.kind() == "prompt" || def.kind() == "agent") {
			reason := def.Display() + " failed; failing closed: " + r.err.Error()
			res.block = true
			res.blockReason = reason
			res.permission = PermissionDeny
			res.permReason = reason
			return res
		}
		res.hookErr = &HookError{Source: def.source, Type: def.kind(),
			Summary: strings.TrimSpace(def.Display() + " failed: " + r.err.Error())}
		return res
	}

	switch {
	case r.exitCode == 0:
		interpretSuccess(ev, def, &res, r)
	case r.exitCode == 2 && spec.Blockable:
		reason := strings.TrimSpace(string(r.stderr))
		if reason == "" {
			reason = "blocked by " + def.Display()
		}
		res.block = true
		res.blockReason = reason
		if ev == PreToolUse || ev == PermissionRequest {
			res.permission = PermissionDeny
			res.permReason = reason
		}
	default:
		summary := firstLine(r.stderr)
		if summary == "" {
			summary = firstLine(r.stdout)
		}
		res.hookErr = &HookError{Source: def.source, Type: def.kind(),
			Summary: strings.TrimSpace(def.Display() + " failed (exit " + strconv.Itoa(r.exitCode) + "): " + summary)}
	}
	return res
}

func interpretSuccess(ev Event, def HookDef, res *hookResult, r execResult) {
	trimmed := bytes.TrimSpace(r.stdout)
	// A command hook names the worktree on its last line, after whatever a shell printed; an HTTP hook in its reply.
	if ev == WorktreeCreate && def.kind() != "http" {
		res.worktreePath = lastLine(ansiEscape.ReplaceAllString(string(trimmed), ""))
		return
	}
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var out hookOutput
		if err := json.Unmarshal(trimmed, &out); err == nil {
			applyOutput(ev, res, out)
			return
		}
		// JSON-shaped but unparseable: may have carried a verdict or rewrite,
		// so it must not read as a clean pass.
		summary := def.Display() + " returned unparseable JSON output"
		if r.truncated {
			summary = def.Display() + " output exceeded the " + strconv.Itoa(maxHookOutputBytes/1024) + "KB cap; truncated reply JSON discarded"
		}
		res.hookErr = &HookError{Source: def.source, Type: def.kind(), Summary: summary}
		return
	}
	// Plain stdout: context for the context-injecting events, informational
	// elsewhere.
	if len(trimmed) > 0 && (ev == UserPromptSubmit || ev == UserPromptExpansion || ev == SessionStart) {
		res.addedContext = string(trimmed)
	}
}

func applyOutput(ev Event, res *hookResult, out hookOutput) {
	spec, _ := Spec(ev)
	if ev == WorktreeCreate && out.HookSpecificOutput != nil {
		res.worktreePath = out.HookSpecificOutput.WorktreePath
	}
	if out.Continue != nil && !*out.Continue {
		res.noContinue = true
		res.stopReason = out.StopReason
	}
	if out.Decision == "block" && spec.Blockable {
		res.block = true
		res.blockReason = out.Reason
		if ev == PreToolUse || ev == PermissionRequest {
			res.permission = PermissionDeny
			res.permReason = out.Reason
		}
	}
	// Legacy auto-approve: decision "approve" maps to allow.
	if out.Decision == "approve" && (ev == PreToolUse || ev == PermissionRequest) {
		res.permission = PermissionAllow
		res.permReason = out.Reason
	}
	res.systemMessage = out.SystemMessage
	if len(out.UpdatedInput) > 0 {
		res.updatedInput = out.UpdatedInput
	}
	if out.AdditionalContext != "" {
		res.addedContext = out.AdditionalContext
	}

	if hso := out.HookSpecificOutput; hso != nil {
		if hso.AdditionalContext != "" {
			res.addedContext = hso.AdditionalContext
		}
		if len(hso.UpdatedInput) > 0 {
			res.updatedInput = hso.UpdatedInput
		}
		// Nested decision object; permissionDecision below wins if both appear.
		if d := hso.Decision; d != nil && (ev == PreToolUse || ev == PermissionRequest) {
			if len(d.UpdatedInput) > 0 {
				res.updatedInput = d.UpdatedInput
			}
			switch d.Behavior {
			case "allow":
				res.permission = PermissionAllow
				res.permReason = d.Message
				res.block = false
				res.blockReason = ""
			case "deny":
				res.permission = PermissionDeny
				res.permReason = d.Message
				if spec.Blockable {
					res.block = true
					if res.blockReason == "" {
						res.blockReason = d.Message
					}
				}
			}
		}
		// permissionDecision wins over the legacy decision field, including any
		// block state that field set. Like the nested decision object above, it
		// only applies to the permission-gating events.
		if ev == PreToolUse || ev == PermissionRequest {
			switch PermissionDecision(hso.PermissionDecision) {
			case PermissionAllow:
				res.permission = PermissionAllow
				res.permReason = hso.PermissionDecisionReason
				res.block = false
				res.blockReason = ""
			case PermissionDeny:
				res.permission = PermissionDeny
				res.permReason = hso.PermissionDecisionReason
				if spec.Blockable {
					res.block = true
					if res.blockReason == "" {
						res.blockReason = hso.PermissionDecisionReason
					}
				}
			case PermissionAsk:
				res.permission = PermissionAsk
				res.permReason = hso.PermissionDecisionReason
				res.block = false
				res.blockReason = ""
			case "defer":
				// "defer" has no pw code analog; ask is the closest safe verdict.
				res.permission = PermissionAsk
				res.permReason = hso.PermissionDecisionReason
				res.block = false
				res.blockReason = ""
				res.systemMessage = joinReasons(res.systemMessage, `permissionDecision "defer" is not supported by pw code; treating as "ask"`)
			case "":
			default:
				// An unrecognized verdict must not read as a clean pass.
				res.systemMessage = joinReasons(res.systemMessage, "unknown permissionDecision "+strconv.Quote(hso.PermissionDecision)+"; ignored")
			}
		}
	}
}

func firstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	first, _, _ := strings.Cut(s, "\n")
	return first
}

// ansiEscape matches CSI and OSC terminal escape sequences, which a shell banner may print ahead of a hook's own output.
var ansiEscape = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\))`)

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
