package hooks

import "strings"

// Notices formats an outcome's user-facing notes (system messages and
// non-blocking hook failures) for display.
func Notices(out Outcome) []string {
	notices := append([]string(nil), out.SystemMessages...)
	for _, he := range out.HookErrors {
		notices = append(notices, "hook error: "+he.Summary)
	}
	return notices
}

// Reason is the first of an outcome's block, denial and stop reasons that isn't blank, or fallback.
// An allow or ask can come with a stop, and its reason isn't why the call is refused.
func Reason(out Outcome, fallback string) string {
	var denial string
	if out.Permission == PermissionDeny {
		denial = out.PermissionReason
	}
	for _, r := range []string{out.BlockReason, denial, out.StopReason} {
		if strings.TrimSpace(r) != "" {
			return r
		}
	}
	return fallback
}
