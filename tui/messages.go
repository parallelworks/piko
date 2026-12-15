package tui

import (
	"errors"
	"time"

	tea "charm.land/bubbletea/v2"
	parallelworks "github.com/parallelworks/sdk/go/v8"

	"github.com/parallelworks/piko/serverapi"
)

// exitConfirmTimeout is how long the "press ctrl+c again to exit" prompt stays
// armed before it auto-disarms.
const exitConfirmTimeout = 2 * time.Second

// exitDisarmMsg clears a pending exit confirmation. gen guards against a stale
// timer disarming a newer arming.
type exitDisarmMsg struct{ gen int }

// disarmExitCmd fires exitDisarmMsg after the confirm window elapses.
func disarmExitCmd(gen int) tea.Cmd {
	return tea.Tick(exitConfirmTimeout, func(time.Time) tea.Msg { return exitDisarmMsg{gen: gen} })
}

// keyNoteFor is how long a key's result stays on the mode line when no key clears it sooner.
const keyNoteFor = 3 * time.Second

// keyNoteExpiredMsg clears the key note shown as gen.
type keyNoteExpiredMsg struct{ gen int }

func expireKeyNoteCmd(gen int) tea.Cmd {
	return tea.Tick(keyNoteFor, func(time.Time) tea.Msg { return keyNoteExpiredMsg{gen: gen} })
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

// agentUserNoteMsg is a steered message the model has just been handed.
type agentUserNoteMsg struct {
	Content string
	NoteID  string
	Session string
	Images  []serverapi.ImageContent
}

// agentNoticeMsg delivers authoritative turn feedback outside assistant text.
// Warn renders it in the warning style instead of dim.
type agentNoticeMsg struct {
	Content string
	Session string
	Warn    bool
	// Recorded is a line the session's history holds too, which a reseed draws in its place.
	Recorded bool
}

// agentRetractMsg withdraws the in-flight assistant message: the connection
// dropped mid-response and the replacement will stream it again from the start.
type agentRetractMsg struct {
	Session string
}

// agentPromptReadMsg reports the model has read the turn's prompt, so a stop now keeps it.
type agentPromptReadMsg struct {
	Session string
}

// agentToolStartMsg signals a tool is about to execute.
type agentToolStartMsg struct {
	Name      string
	Args      string
	CallID    string
	StartLine int // resolved by the producer before the edit landed; 0 = unknown
	Session   string
}

type agentImagesMsg struct {
	Images  []serverapi.ImageContent
	Session string
}

// agentToolEndMsg signals a tool finished executing.
type agentToolEndMsg struct {
	Name    string
	CallID  string
	Result  string
	IsError bool
	Session string
}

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
	Action      string
	Summary     string
	IsError     bool
	Background  bool
	Color       string
	Notice      string // on subagent_delivered: the notice the main conversation recorded
	AgentType   string // custom agent type the child runs as; empty for plain Task children
	NoteID      string // on subagent_user_note: the id the child's Steer gave the message
	// Decision is on subagent_decision: who answered one of the child's approvals, or a review of one starting.
	Decision    *serverapi.ToolDecision
	Interrupted bool   // a subagent_end ends a task someone stopped
	Session     string // parent session whose channel carried a chained event
	Chain       bool
}

// agentToolUpdateMsg signals a PreToolUse hook rewrote the pending tool's args.
type agentToolUpdateMsg struct {
	Name    string
	CallID  string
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
	Issues []parallelworks.ProviderIssue
}

type modelMetadataLoadedMsg struct {
	Models []parallelworks.ModelEntry
	Issues []parallelworks.ProviderIssue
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
	TurnEnd    *serverapi.TurnEnd
}

// agentErrorMsg signals an error in the agent loop.
type agentErrorMsg struct {
	Err     error
	Session string
	// Interrupted marks the error ending a turn someone stopped: not a failure.
	Interrupted bool
	TurnEnd     *serverapi.TurnEnd
}

// HookStatusMsg names the hook dispatch currently running (empty = done) so
// the activity line can show what the turn is actually waiting on.
type HookStatusMsg struct{ Text string }

type agentUsageLimitWaitMsg struct {
	Session string
	Waiting bool
}

// ErrPromptUnread stops a turn whose window saw no sign the model read the prompt, which goes back to it.
var ErrPromptUnread = errors.New("the turn was stopped before the model read its prompt")

// TurnStartedMsg announces a turn another client started on a session this
// TUI watches: the model adopts Events exactly as it does its own turn's
// channel and streams it live. Cancel asks the daemon to interrupt the turn
// (Esc), since no local context backs it.
type TurnStartedMsg struct {
	Session string
	Events  <-chan any
	Cancel  func()
	// TakeBack is Cancel for a stop made before this window saw the model read the prompt.
	TakeBack func()
	// StartedAt dates a turn that was already running when the window opened the session.
	StartedAt            time.Time
	WaitingForUsageLimit bool
	// Thinking marks a turn whose history, read as the window opened the session, ends in the thought it streams.
	Thinking bool
}

// HistoryChangedMsg reports the session's recorded conversation was rewritten
// out of band — another client compacted or cleared it, or the event feed
// truncated — so the transcript must reseed from ConversationHistory.
type HistoryChangedMsg struct {
	Session        string
	Rewind         bool
	UntaggedRewind bool
}

// SessionClearedMsg is a clear made elsewhere; unlike HistoryChangedMsg, nothing is left to reseed.
type SessionClearedMsg struct{ Text string }

// ForeignMessageMsg carries a message another client submitted to the same
// session, so every attached window shows the same conversation.
type ForeignMessageMsg struct {
	Images  []serverapi.ImageContent
	Session string
	Text    string
	// Scheduled is set when a scheduled task sent the message, not a person.
	Scheduled *serverapi.ScheduledRun
}

// StateRefreshMsg reports the session's control surface (mode, model, effort,
// usage) changed from another client; it exists purely to trigger a repaint,
// since the runner's getters already serve the fresh values.
type StateRefreshMsg struct{}

// CommandsChangedMsg tells the palette to reload the session's commands from the runner.
type CommandsChangedMsg struct{}

// PeerDraftMsg mirrors another window's composer as it types, with the pastes
// its placeholders send; empty Text clears the mirror (the peer submitted or
// erased the draft).
type PeerDraftMsg struct {
	Text   string
	Pastes []serverapi.PasteRef
}

// AmbientNoticeMsg is an out-of-band transcript notice from the session's
// daemon (hook startup notes, connection warnings) that belongs to no turn.
type AmbientNoticeMsg struct {
	Text string
	Warn bool
}

// SessionNoticeMsg is a line about the main session, such as its model or a hook's warning, that its history also holds.
type SessionNoticeMsg struct {
	Text string
	Warn bool
}

// SessionArchivedMsg reports the window's session archived at At; Remote means through the platform, such as the web app,
// and Agent by the session's own agent.
type SessionArchivedMsg struct {
	Session string
	At      time.Time
	Remote  bool
	Agent   bool
}

// SessionRestoredMsg reports the archived session this window drives was restored.
type SessionRestoredMsg struct {
	Session string
	Remote  bool
}

// AnnouncementMsg is the message piko shows when it starts; From names the organization when it is the organization's.
type AnnouncementMsg struct {
	From string
	Text string
}

// RecapMsg is the main conversation's recap, written while the user was away.
type RecapMsg struct {
	Text string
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
	// ResumeAt is when a usage limit, or with Err an outage, lets the loop check the goal again.
	ResumeAt time.Time
	// Waited is set on a check-in: how long the check has waited on background work.
	Waited  time.Duration
	Elapsed time.Duration
	Tokens  int64
}

func GoalProgressFromWire(p serverapi.GoalProgress) GoalProgressMsg {
	var resumeAt time.Time
	if p.ResumeAt != nil {
		resumeAt = *p.ResumeAt
	}
	return GoalProgressMsg{
		Turns:     p.Turns,
		Condition: p.Condition,
		Reason:    p.Reason,
		Achieved:  p.Outcome == serverapi.GoalOutcomeAchieved,
		Stopped:   p.Outcome == serverapi.GoalOutcomeStopped,
		Err:       p.Err,
		ResumeAt:  resumeAt,
		Waited:    time.Duration(p.WaitedMs) * time.Millisecond,
		Elapsed:   time.Duration(p.ElapsedMs) * time.Millisecond,
		Tokens:    p.Tokens,
	}
}

// MCPStatusMsg announces the outcome of connecting to one MCP server, sent as
// servers resolve in the background.
type MCPStatusMsg struct {
	Server      string
	ToolCount   int
	PromptCount int
	Err         error
}

type AskOption = serverapi.AskOption

type AskQuestion = serverapi.AskQuestion

// AskAnswer answers an AskUserQuestion, one answer per question; Chat means "Chat about this".
type AskAnswer struct {
	Answers []serverapi.AskQuestionAnswer
	Chat    bool
}

// AskUserRequestMsg is sent when the agent asks the user questions; a question with no options takes free text.
type AskUserRequestMsg struct {
	Questions []AskQuestion
	Response  chan<- AskAnswer
	Done      <-chan struct{} // resolution signal, as on ConfirmRequestMsg
}

// PlanDecision answers a plan review: Mode is where approval leaves plan mode for, Clear restarts from the plan alone, and Plan may carry ctrl+g's edit.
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
	AllowDir    bool // true = whitelist this directory for the session
	AllowSite   bool // true = allow all browser actions on the call's site for the session
	AllowRules  []string
	DenyMessage string
}

// ConfirmRequestMsg is sent when a dangerous command needs confirmation.
type ConfirmRequestMsg struct {
	// Tool is empty from a daemon that predates it; the dialog then infers it.
	Tool    string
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
	// closed on arrival is a phantom; closing it later dismisses it, shown or queued.
	Done <-chan struct{}
	// CallID is the tool call the prompt is for, whose answer the transcript files under it.
	CallID string
}
