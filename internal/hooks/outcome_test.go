package hooks

import "testing"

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
