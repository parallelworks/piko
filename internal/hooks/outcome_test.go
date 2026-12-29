package hooks

import (
	"strings"
	"testing"
)

// The /hooks entry for a refused call gives the first line of the reason the refusal gives, once.
func TestActivityGivesARefusalsReasonOnce(t *testing.T) {
	for name, tc := range map[string]struct{ reply, want string }{
		"deny":                               {`{"hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"not here"}}`, "not here"},
		"deny with several lines":            {`{"hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"not here\nask the owner"}}`, "not here"},
		"deny with a different block reason": {`{"decision":"block","reason":"too late","hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"not here"}}`, "too late"},
	} {
		t.Run(name, func(t *testing.T) {
			e := NewEngine(t.Context(), Config{}, Deps{})
			e.recordActivity(PreToolUse, merge([]hookResult{interpret(PreToolUse, cmdDef("x"), execResult{stdout: []byte(tc.reply)})}))
			if _, got, _ := strings.Cut(e.Activity()[0], " "); got != "PreToolUse → block: "+tc.want {
				t.Errorf("entry = %q, want the reason %q", got, tc.want)
			}
		})
	}
}

func TestReason(t *testing.T) {
	const (
		allow = `{"hookSpecificOutput":{"permissionDecision":"allow","permissionDecisionReason":"looks safe"}}`
		ask   = `{"hookSpecificOutput":{"permissionDecision":"ask","permissionDecisionReason":"check with a person"}}`
		deny  = `{"hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"not here"}}`
		stop  = `{"continue":false,"stopReason":"budget spent"}`
	)
	for _, tc := range []struct {
		name    string
		replies []string // one hook's each, in config order
		want    string
	}{
		{"allow with stop", []string{allow, stop}, "budget spent"},
		{"ask with stop", []string{ask, stop}, "budget spent"},
		{"allow with a stop that gives no reason", []string{allow, `{"continue":false}`}, "fallback"},
		{"allow with block", []string{allow, `{"decision":"block","reason":"not here"}`}, "not here"},
		{"allow with a block that gives no reason", []string{allow, `{"decision":"block"}`}, "fallback"},
		{"deny with stop", []string{stop, deny}, "not here"},
		{"deny", []string{deny}, "not here"},
		{"two denies", []string{deny, `{"hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"too late"}}`}, "not here\ntoo late"},
		{"deny with a blank block reason", []string{`{"decision":"block","reason":" ","hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"not here"}}`}, "not here"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, ev := range []Event{PreToolUse, PermissionRequest} {
				var results []hookResult
				for _, reply := range tc.replies {
					results = append(results, interpret(ev, cmdDef("x"), execResult{stdout: []byte(reply)}))
				}
				if got := Reason(merge(results), "fallback"); got != tc.want {
					t.Errorf("%s: reason = %q, want %q", ev, got, tc.want)
				}
			}
		})
	}
}
