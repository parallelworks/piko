package permissions

import (
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
)

// Decision is the result of Engine.Decide for a single tool invocation.
type Decision struct {
	Allow        bool   // tool may proceed (possibly after confirmation)
	Reason       string // populated when !Allow, or alongside NeedsConfirm
	NeedsConfirm bool   // caller must obtain user confirmation before executing
	// AskRule marks a confirmation an ask rule requires: a person or a PermissionRequest hook answers it, never a PreToolUse hook's allow or the reviewer.
	AskRule bool
}

// Capability classifies a tool for permission purposes.
type Capability int

const (
	// CapRead covers read-only and planning tools.
	CapRead Capability = iota
	// CapEdit covers file-mutating tools (WriteFile, EditFile, NotebookEdit) and the worktree tools, which create, move and remove checkouts.
	CapEdit
	// CapBash covers tools that execute shell commands.
	CapBash
	// CapMCP covers tools provided by external MCP servers.
	CapMCP
	// CapExec covers tools that run code outside the shell, such as NotebookRun in a notebook's kernel.
	CapExec
	// CapBrowser covers the browser tools, which decide in their own Execute through DecideSite: the site they act on
	// is the tab's, which their arguments don't carry.
	CapBrowser
)

// MCPToolPrefix namespaces tools discovered from MCP servers: mcp__<server>__<tool>.
const MCPToolPrefix = "mcp__"

// KernelConfirmReason is the confirm reason for NotebookRun, whose prompt shows the code alone.
const KernelConfirmReason = "code in the notebook kernel"

func CapabilityFor(tool string) Capability {
	switch {
	case strings.HasPrefix(tool, MCPToolPrefix):
		return CapMCP
	case tool == "WriteFile" || tool == "EditFile" || tool == "NotebookEdit" || tool == "EnterWorktree" || tool == "ExitWorktree":
		return CapEdit
	case tool == "Bash":
		return CapBash
	case tool == "NotebookRun":
		return CapExec
	case IsBrowserTool(tool):
		return CapBrowser
	default:
		return CapRead
	}
}

type ruleSet struct {
	allow *Allowlist
	ask   *Asklist
	deny  *Denylist
}

// DefaultRemoteCeiling caps remote permission modes, not the OS privileges of approved tools.
const DefaultRemoteCeiling = ModeAuto

// Engine decides whether a tool call is permitted under the current mode.
// mode and rules are atomic: written from the TUI goroutine, read during tool
// decisions on the turn goroutine.
type Engine struct {
	mode atomic.Int32
	// offline refuses the shell commands that reach the network, for an agent kept off it.
	offline atomic.Bool
	// rules come from --allowedTools, settings and /permissions; swapped wholesale, so no decision reads new allow rules with old ask or deny rules.
	rules atomic.Pointer[ruleSet]
	// A subagent's engine follows its parent's mode instead of holding its
	// own, so changing the session's mode reaches running children in both
	// directions; ceiling is the most authority this child may ever reach.
	parent        atomic.Pointer[Engine]
	checkerSource atomic.Pointer[Engine] // A checker inherits restrictions, never the source's grants or mode.
	ceiling       atomic.Int32
	// skill allowed-tools; only suppress the accept-edits shell confirm, never lift a mode ceiling
	skillAllow *Allowlist
	// Remote turns skip standing grants and use the clamped mode's approval rules.
	remoteTurn                  atomic.Bool
	fullSandbox, webFullSandbox atomic.Bool
	// remoteCeiling is the owner's cap on remote turns; a followed engine
	// resolves its session's, so one setting reaches every child.
	remoteCeiling atomic.Int32
	// planFrom is the mode the session left for plan mode; one that starts in plan counts as read-only, which Claude Code calls default.
	planFrom atomic.Int32
	// planReviewOff is the user's useAutoModeDuringPlan set to false.
	planReviewOff atomic.Bool
}

// TightenSandbox pins a trusted workspace's requirements across worktree moves and delegated turns.
func (e *Engine) TightenSandbox(required, forWeb bool) {
	if required {
		e.fullSandbox.Store(true)
	}
	if forWeb {
		e.webFullSandbox.Store(true)
	}
}

func (e *Engine) SandboxRequired(remote bool) bool {
	for ; e != nil; e = e.parent.Load() {
		if e.fullSandbox.Load() || remote && e.webFullSandbox.Load() || e.checkerSource.Load().SandboxRequired(remote) {
			return true
		}
	}
	return false
}

// SetOffline keeps this engine's shell off the network.
func (e *Engine) SetOffline(offline bool) { e.offline.Store(offline) }

// AutoReview reports whether the automatic reviewer, not a person, answers this engine's confirmations now, a narrowed child's included. Plan mode keeps it unless the session entered plan from bypass, the user turned useAutoModeDuringPlan off, or a web turn's ceiling is below auto.
func (e *Engine) AutoReview() bool {
	remote, ceiling := e.RemoteTurn(), e.RemoteCeiling()
	if !e.planGated() {
		return e.sessionModeFor(remote, ceiling) == ModeAuto
	}
	if remote && Clamp(ModeAuto, ceiling) != ModeAuto {
		return false
	}
	return e.planReviewed()
}

// planReviewed reports whether the reviewer answers in plan mode: in an auto session whose child is narrowed to plan, or in a session that entered plan from any mode but bypass.
func (e *Engine) planReviewed() bool {
	if p := e.parent.Load(); p != nil {
		return p.planReviewed()
	}
	if e.planReviewOff.Load() {
		return false
	}
	mode := Mode(e.mode.Load())
	return mode == ModeAuto || mode == ModePlan && Mode(e.planFrom.Load()) != ModeBypass
}

// SetPlanReview applies the user's useAutoModeDuringPlan setting.
func (e *Engine) SetPlanReview(on bool) { e.planReviewOff.Store(!on) }

// SessionBypass reports whether this engine's session asks no one now, so a narrowed child keeps its refusals but skips its confirmations.
func (e *Engine) SessionBypass() bool {
	return e.sessionModeFor(e.RemoteTurn(), e.RemoteCeiling()) == ModeBypass && !e.planGated()
}

func (e *Engine) sessionModeFor(remote bool, ceiling Mode) Mode {
	if remote {
		return Clamp(e.SessionMode(), ceiling)
	}
	return e.SessionMode()
}

// SetRemoteCeiling caps what a remote turn on this engine may drive.
func (e *Engine) SetRemoteCeiling(m Mode) { e.remoteCeiling.Store(int32(m)) }

// RemoteCeiling is the cap a remote turn is clamped to.
func (e *Engine) RemoteCeiling() Mode {
	if p := e.parent.Load(); p != nil {
		return p.RemoteCeiling()
	}
	return Mode(e.remoteCeiling.Load())
}

// SetRemoteTurn records whether the turn now driving this engine originated
// from a remote client.
func (e *Engine) SetRemoteTurn(v bool) { e.remoteTurn.Store(v) }

// RemoteTurn reports whether decisions are currently made for a remote origin.
func (e *Engine) RemoteTurn() bool {
	if e.remoteTurn.Load() {
		return true
	}
	source := e.checkerSource.Load()
	return source != nil && source.RemoteTurn()
}

// CheckFor shares only restrictions: a review or hook may use a separate mode and rule set, but not a weaker sandbox.
func (e *Engine) CheckFor(source *Engine, remote bool) {
	e.checkerSource.Store(source)
	e.SetRemoteTurn(remote)
}

func (e *Engine) TurnMode() Mode {
	return e.TurnModeForOrigin(e.RemoteTurn(), e.RemoteCeiling())
}

// TurnModeForOrigin uses the caller's origin, not the last turn to drive this engine.
func (e *Engine) TurnModeForOrigin(remote bool, ceiling Mode) Mode {
	mode := e.Mode()
	if remote {
		return Clamp(mode, ceiling)
	}
	return mode
}

func (e *Engine) Following() bool { return e.parent.Load() != nil }

// Follow makes this engine resolve its mode from parent at decision time,
// never exceeding ceiling. A followed engine's own SetMode adjusts the
// ceiling, so cycling the mode inside a subagent window narrows or widens
// that child while the session stays its upper bound.
func (e *Engine) Follow(parent *Engine, ceiling Mode) {
	e.ceiling.Store(int32(ceiling))
	e.parent.Store(parent)
}

// NewEngine builds an engine for the given mode. A nil allowlist is treated as
// empty.
func NewEngine(mode Mode, allow *Allowlist) *Engine {
	e := &Engine{skillAllow: &Allowlist{}}
	e.mode.Store(int32(mode))
	e.remoteCeiling.Store(int32(DefaultRemoteCeiling))
	if allow == nil {
		allow = &Allowlist{}
	}
	e.rules.Store(&ruleSet{allow: allow, ask: &Asklist{}, deny: &Denylist{}})
	return e
}

// Mode returns the mode in force now: a followed engine resolves its parent's
// current mode clamped to its ceiling, so a mid-flight session change applies
// to the very next decision.
func (e *Engine) Mode() Mode {
	if p := e.parent.Load(); p != nil {
		return Clamp(p.Mode(), Mode(e.ceiling.Load()))
	}
	return Mode(e.mode.Load())
}

func (e *Engine) SessionMode() Mode {
	if p := e.parent.Load(); p != nil {
		return p.SessionMode()
	}
	return Mode(e.mode.Load())
}

func (e *Engine) PlanGated() bool { return e.planGated() }

// SetMode changes the current mode. Callers holding the same *Engine pointer
// (e.g. the tool registry) observe the change without rebuilding. On a
// followed engine it sets the ceiling instead — a child can be narrowed on its
// own, but never raised above its session.
func (e *Engine) SetMode(m Mode) {
	if e.parent.Load() != nil {
		e.ceiling.Store(int32(m))
		return
	}
	// Recorded before the mode, so no decision reads plan with the previous entry's origin.
	if old := e.mode.Load(); m == ModePlan && Mode(old) != ModePlan {
		e.planFrom.Store(old)
	}
	e.mode.Store(int32(m))
}

// Allowlist returns the current allowlist. A followed engine resolves its
// parent's, so removing a session allow rule reaches running children at once,
// mirroring how mode-following makes a session change the emergency brake.
func (e *Engine) Allowlist() *Allowlist { return e.ruleSet().allow }

// Asklist returns the current ask rules, resolved as Allowlist is.
func (e *Engine) Asklist() *Asklist { return e.ruleSet().ask }

// Denylist returns the current deny rules, resolved as Allowlist is.
func (e *Engine) Denylist() *Denylist { return e.ruleSet().deny }

// Rules returns the allow rules, then the ask rules, then the deny rules, from one snapshot.
func (e *Engine) Rules() []Rule {
	rules := e.ruleSet()
	return slices.Concat(rules.allow.Rules(), rules.ask.Rules(), rules.deny.Rules())
}

func (e *Engine) ruleSet() *ruleSet {
	if p := e.parent.Load(); p != nil {
		return p.ruleSet()
	}
	return e.rules.Load()
}

// SetRules swaps every rule at once; an in-flight decision keeps reading the set
// it loaded. On a followed engine it edits the session's rules, since rules are
// session-global (and persisted as such).
func (e *Engine) SetRules(rules []Rule) {
	if p := e.parent.Load(); p != nil {
		p.SetRules(rules)
		return
	}
	var allow, ask, deny []Rule
	for _, r := range rules {
		switch r.Kind {
		case KindAsk:
			ask = append(ask, r)
		case KindDeny:
			deny = append(deny, r)
		default:
			// --allowedTools rules carry no kind.
			r.Kind = KindAllow
			allow = append(allow, r)
		}
	}
	e.rules.Store(&ruleSet{allow: NewAllowlistRules(allow), ask: NewAsklist(ask), deny: NewDenylist(deny)})
}

// AddSkillAllowedTools merges a skill's allowed-tools into the skill-grant
// list. Grants only suppress the accept-edits shell confirm — never lift a
// mode ceiling — and unscoped entries are rejected, so a skill can't escalate.
func (e *Engine) AddSkillAllowedTools(raw []string) { e.skillAllow.AddScoped(raw) }

// ResetSkillAllowedTools drops the turn-scoped skill grants.
func (e *Engine) ResetSkillAllowedTools() { e.skillAllow.Reset() }

// SkillAllowedTools returns the effective turn-scoped skill grants.
func (e *Engine) SkillAllowedTools() []string { return e.skillAllow.Entries() }

// CycleMode advances this engine's own control to the next mode and returns the
// resulting effective mode. On a followed engine it advances the ceiling to the
// next value that changes the effective mode — cycling the raw ceiling can pass
// through values the session clamp hides, leaving shift+tab dead — and leaves
// it untouched when the session floor makes every value equivalent.
func (e *Engine) CycleMode(bypass bool) Mode {
	if p := e.parent.Load(); p != nil {
		cur := e.Mode()
		parentMode := p.Mode()
		candidate := cur
		for range 4 {
			candidate = candidate.Cycle(bypass)
			if Clamp(parentMode, candidate) != cur {
				e.ceiling.Store(int32(candidate))
				return e.Mode()
			}
		}
		return cur
	}
	next := Mode(e.mode.Load()).Cycle(bypass)
	e.mode.Store(int32(next))
	return next
}

// planGated reports whether this engine or any session above it is in plan
// mode. Plan is a hard gate, not a rung on the authority ladder: it denies tools
// (SendMessage, edits outside a plan file) that lower-ranked read-only allows or
// treats differently, so a child clamped below plan must still intersect with
// plan's denials or the session's emergency brake would not reach it.
func (e *Engine) planGated() bool {
	if p := e.parent.Load(); p != nil {
		return Mode(e.ceiling.Load()) == ModePlan || p.planGated()
	}
	return Mode(e.mode.Load()) == ModePlan
}

func (e *Engine) Decide(tool string, args json.RawMessage) Decision {
	return e.decide(tool, args, e.RemoteTurn(), e.RemoteCeiling())
}

// DecideForOrigin uses an explicit caller's origin without changing the engine's active turn.
func (e *Engine) DecideForOrigin(tool string, args json.RawMessage, remote bool, ceiling Mode) Decision {
	return e.decide(tool, args, remote, ceiling)
}

func (e *Engine) decide(tool string, args json.RawMessage, remote bool, ceiling Mode) Decision {
	rules := e.ruleSet()
	d := e.decideInMode(rules, tool, args, remote, ceiling)
	return e.withAskRule(d, remote, ceiling, func() (string, bool) { return rules.ask.Asks(tool, args) })
}

// withAskRule applies the ask rule that asks finds, then lets bypass answer the confirmation that remains.
func (e *Engine) withAskRule(d Decision, remote bool, ceiling Mode, asks func() (string, bool)) Decision {
	if !d.Allow {
		return d
	}
	// An ask rule confirms whatever the mode would run, ahead of bypass and every allow rule or grant, but never turns a refusal into a prompt.
	if reason, ok := asks(); ok {
		if d.NeedsConfirm {
			reason = d.Reason + "; " + reason
		}
		return Decision{Allow: true, NeedsConfirm: true, Reason: reason, AskRule: true}
	}
	if d.NeedsConfirm && !e.planGated() && e.sessionModeFor(remote, ceiling) == ModeBypass {
		return Decision{Allow: true}
	}
	return d
}

func (e *Engine) decideInMode(rules *ruleSet, tool string, args json.RawMessage, remote bool, ceiling Mode) Decision {
	// A deny rule outranks every mode, bypass included, and every allow rule or grant.
	if reason, ok := rules.deny.Denies(tool, args); ok {
		return Decision{Allow: false, Reason: reason}
	}
	if CapabilityFor(tool) == CapBrowser {
		return Decision{Allow: true}
	}
	mode := e.TurnModeForOrigin(remote, ceiling)

	// Plan mode's hard constraints (mutating Bash denied even if allowlisted) take precedence over the allowlist.
	if mode == ModePlan {
		return decidePlan(tool, args)
	}
	// Plan anywhere above intersects: what plan denies stays denied, while an
	// allowed call still falls through to this engine's own narrower mode. A
	// confirmation plan requires is part of that gate — dropping it would let an
	// allow rule run in a clamped child what the plan session itself prompts for.
	if e.planGated() {
		if d := decidePlan(tool, args); !d.Allow || d.NeedsConfirm {
			return d
		}
	}

	// An allowlist match pre-approves the call in any non-plan mode — except on
	// a remote turn: the saved rules are the local user's standing authority,
	// and a remote origin gets the confirm path instead of inheriting them. Auto
	// mode sets aside a rule that would run any code without the reviewer, in a
	// subagent it narrowed too, or the session's model could delegate around it.
	setAside := mode == ModeAuto || e.SessionMode() == ModeAuto
	if !remote && rules.allow.matches(tool, args, setAside) {
		return Decision{Allow: true}
	}

	switch mode {
	case ModeBypass:
		return Decision{Allow: true}

	case ModeReadOnly:
		switch CapabilityFor(tool) {
		case CapRead:
			return Decision{Allow: true}
		case CapBash:
			command := extractCommand(args)
			if e.offline.Load() {
				if ReachesNetwork(command) {
					return Decision{Allow: false, Reason: "this agent has no network access"}
				}
				// A test or build runs code nobody reviewed, with the network and writes read-only mode exists to deny.
				if RunsWorkspaceCode(command) {
					return Decision{Allow: false, Reason: "this agent can't run the workspace's code"}
				}
			}
			return decideNonMutatingBash(command, ModeReadOnly)
		}
		return Decision{Allow: false, Reason: tool + " is not available in read-only mode"}

	case ModeAcceptEdits, ModeAuto:
		switch CapabilityFor(tool) {
		case CapRead, CapEdit:
			return Decision{Allow: true}
		case CapBash:
			// Inspection runs unreviewed; anything else goes to the reviewer, including a test or build of code nobody reviewed, with no sandbox to contain it.
			if mode == ModeAuto {
				command := extractCommand(args)
				if d := decideNonMutatingBash(command, ModeReadOnly); d.Allow && !d.NeedsConfirm && !RunsWorkspaceCode(command) {
					return d
				}
			}
			// Skill allowed-tools suppress the confirmation; otherwise Bash
			// prompts. Not on a remote turn: a grant staged by a remote skill
			// invocation must still round-trip an approval.
			if !remote && e.skillAllow.matches(tool, args, setAside) {
				return Decision{Allow: true}
			}
			return Decision{Allow: true, NeedsConfirm: true, Reason: ShellConfirmReason}
		case CapMCP:
			// External MCP tools require confirmation unless allowlisted.
			return Decision{Allow: true, NeedsConfirm: true, Reason: "MCP tool"}
		case CapExec:
			return Decision{Allow: true, NeedsConfirm: true, Reason: KernelConfirmReason}
		}
	}
	return Decision{Allow: false, Reason: "unknown permission mode"}
}
