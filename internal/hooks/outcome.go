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

// Reason is the first of an outcome's block, permission and stop reasons that isn't blank, or fallback.
func Reason(out Outcome, fallback string) string {
	for _, r := range []string{out.BlockReason, out.PermissionReason, out.StopReason} {
		if strings.TrimSpace(r) != "" {
			return r
		}
	}
	return fallback
}
