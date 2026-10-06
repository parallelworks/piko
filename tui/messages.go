package tui

import (
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// exitConfirmTimeout is how long the "press ctrl+c again to exit" prompt stays
// armed before it auto-disarms, matching Claude Code's brief window.
const exitConfirmTimeout = 2 * time.Second

// exitDisarmMsg clears a pending exit confirmation. gen guards against a stale
// timer disarming a newer arming.
type exitDisarmMsg struct{ gen int }

// disarmExitCmd fires exitDisarmMsg after the confirm window elapses.
func disarmExitCmd(gen int) tea.Cmd {
	return tea.Tick(exitConfirmTimeout, func(time.Time) tea.Msg { return exitDisarmMsg{gen: gen} })
}

// clearDisarmMsg clears a pending "esc again to clear" confirmation. gen guards
// against a stale timer disarming a newer arming.
type clearDisarmMsg struct{ gen int }

// disarmClearCmd fires clearDisarmMsg after the confirm window elapses.
func disarmClearCmd(gen int) tea.Cmd {
	return tea.Tick(exitConfirmTimeout, func(time.Time) tea.Msg { return clearDisarmMsg{gen: gen} })
}

// --- BubbleTea message types for the agent TUI ---

// Session is the id of the agent session an event belongs to (rootSessionID or a
// subagent id), so the model routes it to the right session's transcript.

// agentStreamChunkMsg delivers a text chunk during streaming.
type agentStreamChunkMsg struct {
	Content string
	Session string
}

type agentReasoningMsg struct {
	Content string
	Session string
}

// agentNoticeMsg delivers authoritative turn feedback outside assistant text.
// Warn renders it in the warning style instead of dim.
type agentNoticeMsg struct {
	Content string
	Session string
	Warn    bool
}

// agentRetractMsg withdraws the in-flight assistant message: the connection
// dropped mid-response and the replacement will stream it again from the start.
type agentRetractMsg struct {
	Session string
}

// agentToolStartMsg signals a tool is about to execute.
type agentToolStartMsg struct {
	Name      string
	Args      string
	StartLine int // resolved by the producer before the edit landed; 0 = unknown
	Session   string
}

// agentToolEndMsg signals a tool finished executing.
type agentToolEndMsg struct {
	Name    string
	Result  string
	IsError bool
	Session string
}

// SubagentWorkQueuedMsg signals that a background completion or interim child
// message queued for the root model, so an idle session can continue on it.
type SubagentWorkQueuedMsg struct{}

// SessionNameMsg reports the session's label changed, so viewers repaint and
// the daemon pushes the new state to every other attached client.
type SessionNameMsg struct{}

// SubagentEventMsg is one subagent lifecycle event ("subagent_start",
// "subagent_action", "subagent_end", "subagent_delivered"). Chain marks an
// event read from a live turn's channel: its handler must keep pumping that
// channel, and drops the event if the turn is gone. Out-of-band events
// (background children after their spawning turn ended, via prog.Send) leave
// Chain false and apply unconditionally.
type SubagentEventMsg struct {
	Type        string
	ID          string
	Description string
	Action      string // an action line, or on subagent_delivered the whole report
	Summary     string
	IsError     bool
	Background  bool
	Color       string
	Interim     bool   // a subagent_delivered event carries a mid-task message, not a completion
	AgentType   string // custom agent type the child runs as; empty for plain Task children
	Session     string // parent session whose channel carried a chained event
	Chain       bool
}

// usernameLoadedMsg delivers the authenticated username once resolved, so
// transcript headers can name the person instead of "you".
type usernameLoadedMsg struct{ name string }

// activeConfirm is the permission request currently on screen, set and cleared
// as one unit so no field can go stale independently.
type activeConfirm struct {
	ch      chan<- ConfirmResult
	agent   string // requesting agent's name shown on the dialog and decision notice
	session string // requesting agent's session id, for its mode and display color
	mode    string // requesting agent's permission mode, carried with the request
	command string
	reason  string
	// ruleRow is fixed when the dialog opens so a resize cannot shift the row set under the cursor.
	ruleRow bool
	rules   textinput.Model
	ruleErr string
	// shownAt gates answer keys briefly after the dialog appears: it can swap
	// in asynchronously mid-keystroke, and an in-flight Enter must not approve.
	shownAt time.Time
	done    <-chan struct{}
}

// agentToolUpdateMsg signals a PreToolUse hook rewrote the pending tool's args.
type agentToolUpdateMsg struct {
	Name    string
	Args    string
	Session string
}

// idleNotifyMsg fires the idle_prompt notification hook if the UI is still
// idle when it lands (Gen guards against activity since it was armed).
type idleNotifyMsg struct {
	Gen int
}

// modelsLoadedMsg delivers the list of available models.
type modelsLoadedMsg struct {
	Models []parallelworks.ModelEntry
}

type modelMetadataLoadedMsg struct {
	Models []parallelworks.ModelEntry
}

// modelsErrMsg signals an error fetching models.
type modelsErrMsg struct {
	Err error
}

// allocationsLoadedMsg delivers the list of allocations the user can access.
type allocationsLoadedMsg struct {
	Allocations []parallelworks.Allocation
}

// allocationsErrMsg signals an error fetching allocations.
type allocationsErrMsg struct {
	Err error
}

// agentTurnDoneMsg signals the full turn is complete.
type agentTurnDoneMsg struct {
	Content    string
	Iterations int
	Session    string
}

// agentErrorMsg signals an error in the agent loop.
type agentErrorMsg struct {
	Err     error
	Session string
	// Interrupted marks the error ending a turn someone stopped: not a failure.
	Interrupted bool
}

// HookStatusMsg names the hook dispatch currently running (empty = done) so
// the activity line can show what the turn is actually waiting on.
type HookStatusMsg struct{ Text string }

// TurnStartedMsg announces a turn another client started on a session this
// TUI watches: the model adopts Events exactly as it does its own turn's
// channel and streams it live. Cancel asks the daemon to interrupt the turn
// (Esc), since no local context backs it.
type TurnStartedMsg struct {
	Session string
	Events  <-chan any
	Cancel  func()
}

// HistoryChangedMsg reports the session's recorded conversation was rewritten
// out of band — another client compacted or cleared it, or the event feed
// truncated — so the transcript must reseed from ConversationHistory.
type HistoryChangedMsg struct{ Session string }

// SessionClearedMsg is a clear made elsewhere; unlike HistoryChangedMsg, nothing is left to reseed.
type SessionClearedMsg struct{ Text string }

// ForeignMessageMsg carries a message another client submitted to the same
// session, so every attached window shows the same conversation.
type ForeignMessageMsg struct {
	Session string
	Text    string
}

// StateRefreshMsg reports the session's control surface (mode, model, effort,
// usage) changed from another client; it exists purely to trigger a repaint,
// since the runner's getters already serve the fresh values.
type StateRefreshMsg struct{}

// PeerDraftMsg mirrors another window's composer as it types; empty Text
// clears the mirror (the peer submitted or erased the draft).
type PeerDraftMsg struct{ Text string }

// AmbientNoticeMsg is an out-of-band transcript notice from the session's
// daemon (hook startup notes, connection warnings) that belongs to no turn.
type AmbientNoticeMsg struct {
	Text string
	Warn bool
}

// GoalProgressMsg is one step of the session's /goal loop. It mirrors the wire's
// goal payload so the TUI renders the step itself rather than printing a line
// the daemon formatted for it.
type GoalProgressMsg struct {
	Turns int
	// Condition and Reason are what the step judged and what it decided, shown
	// when the line is opened.
	Condition string
	Reason    string
	Achieved  bool
	// Stopped means the loop is not continuing. Without an Err there is nothing
	// to report: the goal was cleared or paused mid-check, or a turn took the
	// slot the loop wanted.
	Stopped bool
	Err     string
	Elapsed time.Duration
	Tokens  int64
}

// MCPStatusMsg announces the outcome of connecting to one MCP server, sent as
// servers resolve in the background.
type MCPStatusMsg struct {
	Server      string
	ToolCount   int
	PromptCount int
	Err         error
}

// AskOption is one selectable choice in a structured AskUserQuestion.
type AskOption struct {
	Label       string
	Description string
}

// AskAnswer is the user's response to an AskUserQuestion prompt. Chat means the
// user chose to discuss the question instead of answering it, with Text carrying
// their message. Empty Text without Chat means the prompt was dismissed.
type AskAnswer struct {
	Text string
	Chat bool
}

// AskUserRequestMsg is sent when the agent needs user input. When Options is
// empty the TUI prompts for free text; otherwise it shows a selectable list.
type AskUserRequestMsg struct {
	Question    string
	Header      string
	MultiSelect bool
	Options     []AskOption
	Response    chan<- AskAnswer
	Done        <-chan struct{} // resolution signal, as on ConfirmRequestMsg
}

// PlanDecision is the user's answer to a plan approval prompt. Mode names the
// permission mode the session switched to on approval, Clear means the
// conversation is being restarted from the plan alone, and Plan carries the
// body as approved — ctrl+g may have edited it.
type PlanDecision struct {
	Approved bool
	Mode     string
	Clear    bool
	Feedback string
	Plan     string
}

// PlanRequestMsg is sent when the agent has finished a plan and wants to leave
// plan mode to build it.
type PlanRequestMsg struct {
	Plan     string
	Path     string
	Response chan<- PlanDecision
	Done     <-chan struct{} // resolution signal, as on ConfirmRequestMsg
}

// ConfirmResult holds the user's decision from a permission prompt.
type ConfirmResult struct {
	Allowed     bool
	AllowDir    bool     // true = whitelist this directory for the session
	AllowRules  []string // allow rules to save for this workspace
	DenyMessage string   // optional message from user explaining why denied
}

// ConfirmRequestMsg is sent when a dangerous command needs confirmation.
type ConfirmRequestMsg struct {
	Command string
	Reason  string
	Result  chan<- ConfirmResult
	Session string
	// Agent names the subagent asking, for out-of-band child confirms delivered
	// via prog.Send rather than a turn's event channel.
	Agent string
	// Mode is the requesting agent's permission mode; carried with the request
	// because its session row may not have materialized when the dialog shows.
	Mode string
	// Done closes once the request stops being this window's to answer. Already
	// closed on arrival is a phantom; closing while the dialog is up dismisses it.
	Done <-chan struct{}
}

type confirmRow uint8

const (
	confirmAllow confirmRow = iota
	confirmAllowDir
	confirmAllowRules
	confirmDeny
	confirmFeedback
)
