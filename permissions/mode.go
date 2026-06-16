// Package permissions implements the four permission modes
// (read-only, accept-edits, bypass-permissions, plan), an allowlist matcher for
// pre-approving specific tool invocations, and the decision engine that gates
// every tool call.
package permissions

// Mode is one of the four permission modes.
type Mode int

const (
	// ModeReadOnly allows only read tools; all edits and shell are denied.
	ModeReadOnly Mode = iota
	// ModeAcceptEdits auto-approves in-workspace file edits; shell still prompts.
	ModeAcceptEdits
	// ModeBypass executes every tool without prompting.
	ModeBypass
	// ModePlan allows reads plus plan-file edits; shell is hard-denied.
	ModePlan
)

// String returns the canonical mode name.
func (m Mode) String() string {
	switch m {
	case ModeReadOnly:
		return "read-only"
	case ModeAcceptEdits:
		return "accept-edits"
	case ModeBypass:
		return "bypass-permissions"
	case ModePlan:
		return "plan"
	default:
		return "unknown"
	}
}

// ParseMode parses a canonical mode string.
func ParseMode(s string) (Mode, bool) {
	switch s {
	case "read-only":
		return ModeReadOnly, true
	case "accept-edits":
		return ModeAcceptEdits, true
	case "bypass-permissions":
		return ModeBypass, true
	case "plan":
		return ModePlan, true
	default:
		return 0, false
	}
}

// Cycle returns the next mode for Shift+Tab cycling:
// read-only -> accept-edits -> bypass-permissions -> plan -> read-only.
func (m Mode) Cycle() Mode {
	switch m {
	case ModeReadOnly:
		return ModeAcceptEdits
	case ModeAcceptEdits:
		return ModeBypass
	case ModeBypass:
		return ModePlan
	default:
		return ModeReadOnly
	}
}
