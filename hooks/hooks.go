// Package hooks runs user-configured lifecycle hooks:
// shell commands, http endpoints, MCP tools, or LLM prompts fired on agent
// events, able to observe, block, or rewrite what the agent does.
package hooks

import "time"

type Event string

const (
	SessionStart        Event = "SessionStart"
	SessionEnd          Event = "SessionEnd"
	Setup               Event = "Setup"
	UserPromptSubmit    Event = "UserPromptSubmit"
	UserPromptExpansion Event = "UserPromptExpansion"
	Stop                Event = "Stop"
	StopFailure         Event = "StopFailure"
	PreToolUse          Event = "PreToolUse"
	PostToolUse         Event = "PostToolUse"
	PostToolUseFailure  Event = "PostToolUseFailure"
	PostToolBatch       Event = "PostToolBatch"
	PermissionRequest   Event = "PermissionRequest"
	PermissionDenied    Event = "PermissionDenied"
	Notification        Event = "Notification"
	MessageDisplay      Event = "MessageDisplay"
	SubagentStart       Event = "SubagentStart"
	SubagentStop        Event = "SubagentStop"
	TeammateIdle        Event = "TeammateIdle"
	TaskCreated         Event = "TaskCreated"
	TaskCompleted       Event = "TaskCompleted"
	ConfigChange        Event = "ConfigChange"
	CwdChanged          Event = "CwdChanged"
	DirectoryAdded      Event = "DirectoryAdded"
	FileChanged         Event = "FileChanged"
	InstructionsLoaded  Event = "InstructionsLoaded"
	WorktreeCreate      Event = "WorktreeCreate"
	WorktreeRemove      Event = "WorktreeRemove"
	PreCompact          Event = "PreCompact"
	PostCompact         Event = "PostCompact"
	Elicitation         Event = "Elicitation"
	ElicitationResult   Event = "ElicitationResult"
)

// EventSpec declares an event's matcher semantics and blocking behavior.
// Dormant events are valid in config but have no dispatch site yet; they light
// up when the underlying feature (subagents, MCP, worktrees, ...) lands.
type EventSpec struct {
	Name Event
	// Description is the one-line "when it fires" summary shown by /hooks.
	Description string
	// MatcherField names the payload field a group matcher tests ("" = the
	// event is matcher-less and every group runs).
	MatcherField string
	// Blockable means exit code 2 (or decision:"block") prevents the action.
	Blockable bool
	Dormant   bool
	// DormantNote explains why the event never fires today (shown by /hooks).
	DormantNote    string
	DefaultTimeout time.Duration
}

const defaultHookTimeout = 600 * time.Second

// Specs is the full event registry, in display order.
var Specs = []EventSpec{
	{Name: SessionStart, Description: "When a new session is started", MatcherField: "source"},
	// SessionEnd runs synchronously at CLI exit, so it gets a short default
	// rather than the 600s one to keep quitting bounded.
	{Name: SessionEnd, Description: "When the session ends", MatcherField: "reason", DefaultTimeout: 30 * time.Second},
	{Name: Setup, Description: "When pw code runs an init/maintenance mode", MatcherField: "trigger", Dormant: true, DormantNote: "fires when pw code gains an init/maintenance mode"},
	{Name: UserPromptSubmit, Description: "When the user submits a prompt", Blockable: true, DefaultTimeout: 30 * time.Second},
	{Name: UserPromptExpansion, Description: "When a custom command expands into a prompt", MatcherField: "command_name", Blockable: true},
	{Name: Stop, Description: "Right before the agent concludes its response", Blockable: true},
	{Name: StopFailure, Description: "When a turn ends in an error", MatcherField: "error"},
	{Name: PreToolUse, Description: "Before tool execution", MatcherField: "tool_name", Blockable: true},
	{Name: PostToolUse, Description: "After tool execution", MatcherField: "tool_name", Blockable: true},
	{Name: PostToolUseFailure, Description: "After a tool call fails", MatcherField: "tool_name"},
	{Name: PostToolBatch, Description: "After a parallel batch of tool calls completes", Blockable: true},
	{Name: PermissionRequest, Description: "Before a permission dialog is shown", MatcherField: "tool_name", Blockable: true},
	{Name: PermissionDenied, Description: "When a permission request is denied", MatcherField: "tool_name"},
	{Name: Notification, Description: "When notifications are sent", MatcherField: "notification_type"},
	{Name: MessageDisplay, Description: "When an assistant message is displayed", DefaultTimeout: 10 * time.Second},
	{Name: SubagentStart, Description: "When a subagent starts", MatcherField: "agent_type"},
	{Name: SubagentStop, Description: "Right before a subagent concludes its response", MatcherField: "agent_type", Blockable: true},
	{Name: TeammateIdle, Description: "When an agent teammate goes idle", Dormant: true, DormantNote: "fires when pw code gains agent teams"},
	{Name: TaskCreated, Description: "When a task is created", Dormant: true, DormantNote: "fires when pw code gains a task system"},
	{Name: TaskCompleted, Description: "When a task is completed", Dormant: true, DormantNote: "fires when pw code gains a task system"},
	{Name: ConfigChange, Description: "When settings change mid-session", MatcherField: "source"},
	{Name: CwdChanged, Description: "When the working directory changes", Dormant: true, DormantNote: "a cd in pw code's Bash doesn't carry over to the next call"},
	{Name: DirectoryAdded, Description: "When a directory is added to the workspace mid-session", Dormant: true, DormantNote: "extra directories are fixed at launch via --add-dir"},
	{Name: FileChanged, Description: "When pw code edits a workspace file", MatcherField: "file_path"},
	{Name: InstructionsLoaded, Description: "When instruction files are loaded", MatcherField: "file_path"},
	{Name: WorktreeCreate, Description: "When a worktree is created, in place of git"},
	{Name: WorktreeRemove, Description: "When a worktree a WorktreeCreate hook made is removed"},
	{Name: PreCompact, Description: "Before conversation compaction", MatcherField: "trigger", Blockable: true},
	{Name: PostCompact, Description: "After conversation compaction", MatcherField: "trigger"},
	{Name: Elicitation, Description: "When an MCP server requests user input", MatcherField: "server", Dormant: true, DormantNote: "fires when pw code surfaces MCP elicitation requests"},
	{Name: ElicitationResult, Description: "When an MCP elicitation request resolves", MatcherField: "server", Dormant: true, DormantNote: "fires when pw code surfaces MCP elicitation requests"},
}

var specByName = func() map[Event]EventSpec {
	m := make(map[Event]EventSpec, len(Specs))
	for _, s := range Specs {
		m[s.Name] = s
	}
	return m
}()

// Spec returns the registry entry for an event.
func Spec(ev Event) (EventSpec, bool) {
	s, ok := specByName[ev]
	return s, ok
}

func (s EventSpec) timeout() time.Duration {
	if s.DefaultTimeout > 0 {
		return s.DefaultTimeout
	}
	return defaultHookTimeout
}

// Input is one event occurrence handed to Dispatch. MatchValue is what group
// matchers test (tool name, source, trigger, ...); Fields are the
// event-specific payload fields, merged with the common envelope.
type Input struct {
	MatchValue string
	Fields     map[string]any
}

// PermissionDecision is a PreToolUse/PermissionRequest hook's verdict.
type PermissionDecision string

const (
	PermissionAllow PermissionDecision = "allow"
	PermissionDeny  PermissionDecision = "deny"
	PermissionAsk   PermissionDecision = "ask"
)

// Outcome is the merged result of every hook that ran for one event.
type Outcome struct {
	// Continue=false is a hard stop for the whole turn; StopReason is shown.
	Continue   bool
	StopReason string
	// Block is the event-level decision (meaning varies: prompt rejected, tool
	// feedback, "don't stop", "skip compaction"); BlockReason feeds the model
	// or user per event.
	Block       bool
	BlockReason string

	Permission       PermissionDecision
	PermissionReason string
	// UpdatedInput replaces tool args (PreToolUse) or the prompt
	// (UserPromptSubmit/UserPromptExpansion); nil means unchanged.
	UpdatedInput []byte

	AdditionalContext []string
	SystemMessages    []string
	// WorktreePath is where a WorktreeCreate hook made the worktree, as it ran or absolute.
	WorktreePath string
	// HookErrors are non-blocking failures, surfaced but never fatal.
	HookErrors []HookError
}

// HookError describes one failed (non-blocking) hook run.
type HookError struct {
	Source  string // settings file the hook came from
	Type    string
	Summary string
}
