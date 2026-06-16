package permissions

import "encoding/json"

// Decision is the result of Engine.Decide for a single tool invocation.
type Decision struct {
	Allow        bool   // tool may proceed (possibly after confirmation)
	Reason       string // populated when !Allow, or alongside NeedsConfirm
	NeedsConfirm bool   // caller must obtain user confirmation before executing
}

// Capability classifies a tool for permission purposes.
type Capability int

const (
	// CapRead covers read-only and planning tools.
	CapRead Capability = iota
	// CapEdit covers file-mutating tools (WriteFile, EditFile, NotebookEdit).
	CapEdit
	// CapBash covers tools that execute shell commands.
	CapBash
)

// CapabilityFor maps a tool name to its capability. This is the single source
// of truth for how the engine classifies a tool; plan-mode gating in
// plan_mode.go is the only other place tool names are special-cased.
func CapabilityFor(tool string) Capability {
	switch tool {
	case "WriteFile", "EditFile", "NotebookEdit":
		return CapEdit
	case "Bash":
		return CapBash
	default:
		return CapRead
	}
}

// Engine decides whether a tool call is permitted under the current mode.
type Engine struct {
	mode  Mode
	allow *Allowlist
}

// NewEngine builds an engine for the given mode. A nil allowlist is treated as
// empty.
func NewEngine(mode Mode, allow *Allowlist) *Engine {
	if allow == nil {
		allow = &Allowlist{}
	}
	return &Engine{mode: mode, allow: allow}
}

// Mode returns the current mode.
func (e *Engine) Mode() Mode { return e.mode }

// SetMode changes the current mode. Callers holding the same *Engine pointer
// (e.g. the tool registry) observe the change without rebuilding.
func (e *Engine) SetMode(m Mode) { e.mode = m }

// Decide reports whether a tool call is allowed and whether the caller must
// confirm with the user first. args is the raw tool-call arguments, used for
// allowlist glob matching and plan-mode plan-file detection.
func (e *Engine) Decide(tool string, args json.RawMessage) Decision {
	// Plan mode's hard constraints win over the allowlist (Bash stays denied
	// even if allowlisted), so it is checked first.
	if e.mode == ModePlan {
		return decidePlan(tool, args)
	}

	// An allowlist match pre-approves the call in any non-plan mode.
	if e.allow.Matches(tool, args) {
		return Decision{Allow: true}
	}

	switch e.mode {
	case ModeBypass:
		return Decision{Allow: true}

	case ModeReadOnly:
		if CapabilityFor(tool) == CapRead {
			return Decision{Allow: true}
		}
		return Decision{Allow: false, Reason: tool + " is not available in read-only mode"}

	case ModeAcceptEdits:
		switch CapabilityFor(tool) {
		case CapRead, CapEdit:
			return Decision{Allow: true}
		case CapBash:
			// Bash surfaces a confirmation in accept-edits mode.
			return Decision{Allow: true, NeedsConfirm: true, Reason: "shell command"}
		}
	}
	return Decision{Allow: false, Reason: "unknown permission mode"}
}
