package permissions

import (
	"encoding/json"
	"strings"
	"sync/atomic"
)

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
	// CapMCP covers tools provided by external MCP servers.
	CapMCP
)

// MCPToolPrefix namespaces tools discovered from MCP servers: mcp__<server>__<tool>.
const MCPToolPrefix = "mcp__"

func CapabilityFor(tool string) Capability {
	switch {
	case strings.HasPrefix(tool, MCPToolPrefix):
		return CapMCP
	case tool == "WriteFile" || tool == "EditFile" || tool == "NotebookEdit":
		return CapEdit
	case tool == "Bash":
		return CapBash
	default:
		return CapRead
	}
}

// Engine decides whether a tool call is permitted under the current mode.
// mode and allow are atomic: written from the TUI goroutine, read during tool
// decisions on the turn goroutine.
type Engine struct {
	mode  atomic.Int32
	allow atomic.Pointer[Allowlist]
}

// NewEngine builds an engine for the given mode. A nil allowlist is treated as
// empty.
func NewEngine(mode Mode, allow *Allowlist) *Engine {
	e := &Engine{}
	e.mode.Store(int32(mode))
	e.SetAllowlist(allow)
	return e
}

// Mode returns the current mode.
func (e *Engine) Mode() Mode { return Mode(e.mode.Load()) }

// SetMode changes the current mode. Callers holding the same *Engine pointer
// (e.g. the tool registry) observe the change without rebuilding.
func (e *Engine) SetMode(m Mode) { e.mode.Store(int32(m)) }

// Allowlist returns the current allowlist.
func (e *Engine) Allowlist() *Allowlist { return e.allow.Load() }

// SetAllowlist swaps the allowlist wholesale; an in-flight decision keeps
// reading the one it loaded.
func (e *Engine) SetAllowlist(a *Allowlist) {
	if a == nil {
		a = &Allowlist{}
	}
	e.allow.Store(a)
}

func (e *Engine) Decide(tool string, args json.RawMessage) Decision {
	mode := e.Mode()

	// Plan mode's hard constraints (Bash denied even if allowlisted) take precedence over the allowlist.
	if mode == ModePlan {
		return decidePlan(tool, args)
	}

	// An allowlist match pre-approves the call in any non-plan mode.
	if e.allow.Load().Matches(tool, args) {
		return Decision{Allow: true}
	}

	switch mode {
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
		case CapMCP:
			// External MCP tools require confirmation unless allowlisted.
			return Decision{Allow: true, NeedsConfirm: true, Reason: "MCP tool"}
		}
	}
	return Decision{Allow: false, Reason: "unknown permission mode"}
}
