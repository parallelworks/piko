package tui

import (
	"time"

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

// agentStreamChunkMsg delivers a text chunk during streaming.
type agentStreamChunkMsg struct {
	Content string
}

// agentToolStartMsg signals a tool is about to execute.
type agentToolStartMsg struct {
	Name string
	Args string
}

// agentToolEndMsg signals a tool finished executing.
type agentToolEndMsg struct {
	Name    string
	Result  string
	IsError bool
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
}

// agentErrorMsg signals an error in the agent loop.
type agentErrorMsg struct {
	Err error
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
}

// ConfirmResult holds the user's decision from a permission prompt.
type ConfirmResult struct {
	Allowed     bool
	AllowDir    bool   // true = whitelist this directory for the session
	DenyMessage string // optional message from user explaining why denied
}

// ConfirmRequestMsg is sent when a dangerous command needs confirmation.
type ConfirmRequestMsg struct {
	Command string
	Reason  string
	Result  chan<- ConfirmResult
}

var confirmOptions = []string{
	"Yes, allow this command",
	"Yes, and allow this directory for the session",
	"No, deny this command",
	"No, and provide feedback to the agent",
}
