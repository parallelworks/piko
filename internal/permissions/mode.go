package permissions

// Mode is one of the five permission modes.
type Mode int

const (
	// ModeReadOnly allows read tools and non-mutating shell; edits are denied.
	ModeReadOnly Mode = iota
	// ModeAcceptEdits auto-approves in-workspace file edits; shell still prompts.
	ModeAcceptEdits
	// ModeBypass executes every tool without prompting.
	ModeBypass
	// ModePlan allows reads, non-mutating shell, and plan-file edits.
	ModePlan
	// ModeAuto is accept-edits with an automatic reviewer answering what would ask the user.
	ModeAuto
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
	case ModeAuto:
		return "auto"
	default:
		return "unknown"
	}
}

// Modes lists every mode in shift+tab order, bypass after auto.
var Modes = []Mode{ModeReadOnly, ModeAcceptEdits, ModeAuto, ModeBypass, ModePlan}

// HookString is permission_mode in hook payloads: Claude Code's mode names where the modes
// match, so hooks written for Claude Code read them, and "readOnly", a mode Claude Code lacks.
func (m Mode) HookString() string {
	switch m {
	case ModeReadOnly:
		return "readOnly"
	case ModeAcceptEdits:
		return "acceptEdits"
	case ModeBypass:
		return "bypassPermissions"
	case ModePlan:
		return "plan"
	case ModeAuto:
		return "auto"
	default:
		return "unknown"
	}
}

// rank orders modes by authority, so a subagent can be narrowed below its
// session but never widened past it. The Mode constants are not declared in
// authority order, so the ranking is explicit. Plan is not strictly ordered —
// it denies tools read-only allows — so Engine.Decide additionally applies
// plan as a hard gate across the parent chain (planGated).
func (m Mode) rank() int {
	switch m {
	case ModePlan:
		return 1
	case ModeAcceptEdits:
		return 2
	case ModeAuto:
		return 3
	case ModeBypass:
		return 4
	default: // ModeReadOnly
		return 0
	}
}

// Clamp returns whichever of mode and ceiling has the lesser authority.
func Clamp(mode, ceiling Mode) Mode {
	if ceiling.rank() < mode.rank() {
		return ceiling
	}
	return mode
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
	case "auto":
		return ModeAuto, true
	default:
		return 0, false
	}
}

// Cycle returns the next mode for Shift+Tab cycling:
// read-only -> accept-edits -> auto -> plan -> read-only, with
// bypass-permissions after auto only when bypass is available to the session.
func (m Mode) Cycle(bypass bool) Mode {
	switch m {
	case ModeReadOnly:
		return ModeAcceptEdits
	case ModeAcceptEdits:
		return ModeAuto
	case ModeAuto:
		if bypass {
			return ModeBypass
		}
		return ModePlan
	case ModeBypass:
		return ModePlan
	default:
		return ModeReadOnly
	}
}
