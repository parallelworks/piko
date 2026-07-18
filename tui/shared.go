package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

type agentState int

const (
	stateReady agentState = iota
	stateStreaming
	stateToolExec
	stateShellExec
	stateModelSelect
	stateAllocationSelect
	stateLoadingAllocations
	stateLoadingModels
	stateAskUser
	stateConfirm
	stateSessionSelect
	stateSettings
	stateLoadingPrompt // an MCP prompt command is being rendered server-side
	stateMCPSelect
)

// AgentRunner is the interface the TUI uses to drive the agent.
// Implemented by *code.Agent — avoids import cycle.
type AgentRunner interface {
	// RunTurnStreaming runs a turn and sends real-time events.
	// Events are AgentStreamEvent structs with Type, Content, Name, Args, Result, IsError, Iters fields.
	RunTurnStreaming(ctx context.Context, prompt string, images ...ImageAttachment) <-chan any
	// SaveImageAttachment writes a pasted image into the session's cache folder
	// and returns the file path the transcript placeholder links to.
	SaveImageAttachment(seq int, data []byte, mime string) (string, error)
	Model() string
	SetModel(model string)
	SetModelCatalog(models []parallelworks.ModelEntry)
	ProviderUsageAvailable() bool
	Allocation() string
	SetAllocation(allocation string)
	UsageStatusLine() string
	// UsageTokens returns cumulative input and output token counts for the
	// live activity indicator's ↑/↓ display.
	UsageTokens() (input, output int64)

	// SaveModelPreference persists the model choice for next time.
	SaveModelPreference(model string)
	// SaveAllocationPreference persists the allocation choice for next time.
	SaveAllocationPreference(allocation string)

	// PermissionModeString returns the current permission mode as a string.
	PermissionModeString() string
	// CyclePermissionMode advances to the next permission mode.
	CyclePermissionMode() string

	// Interactive settings menu preferences.
	AttributionEnabled() bool
	SetAttribution(enabled bool)
	AutoScrollEnabled() bool
	SetAutoScroll(enabled bool)
	ReduceMotionEnabled() bool
	SetReduceMotion(enabled bool)

	// RunShellCommand runs a `!` shell command locally in the workspace,
	// records it and its output into the conversation, and returns the output
	// for display.
	RunShellCommand(ctx context.Context, command string) (string, error)

	// Slash command support
	HandleSlashCommand(ctx context.Context, name, args string) (string, error)
	// RecordCommandOutput records an informational slash command and its output
	// into the conversation so the model can reference it on the next turn.
	// No-op for commands whose output isn't worth sharing with the model.
	RecordCommandOutput(name, args, output string)
	// ResolveCustomCommand returns the resolved prompt for a user-defined slash
	// command, or ok=false if name is a built-in / unknown command.
	ResolveCustomCommand(name, args string) (string, bool)

	// Reauthenticate prompts for and applies a new token/API key mid-session.
	Reauthenticate() (string, error)
	// ReauthenticateWithCredential applies a token/API key captured by the
	// secure prompt subprocess.
	ReauthenticateWithCredential(credential string) (string, error)
	// CurrentClient returns the agent's active SDK client, which is swapped in
	// on re-authentication so the TUI can follow the freshly-authenticated one.
	CurrentClient() *parallelworks.Client

	// ResumableSessions lists saved sessions for the resume picker.
	ResumableSessions() []SessionInfo
	// ResumeSession loads the given session into the agent (messages, model,
	// conversation id) so the conversation continues where it left off.
	ResumeSession(id string) error
	ConversationHistory() []HistoryItem
	// SessionHistory returns a saved session's conversation as display items,
	// read-only — for previewing a session without resuming it.
	SessionHistory(id string) ([]HistoryItem, error)
	// SearchFiles returns workspace files matching query for the @ file picker.
	SearchFiles(query string) []string

	// LoadInputHistory returns prompts previously submitted in this workspace.
	LoadInputHistory() []string
	// AppendInputHistory persists a submitted prompt for recall in later runs.
	AppendInputHistory(text string)

	// MCP server management for the /mcp browser.
	MCPServers() []MCPServerInfo
	ReconnectMCPServer(name string)
	SetMCPServerEnabled(name string, enabled bool)
	// MCPPromptCommands returns palette entries for connected servers' prompts.
	MCPPromptCommands() []SlashCommandInfo
	// ResolveMCPPrompt renders the MCP prompt behind /mcp__<server>__<prompt>
	// with space-separated args into prompt text (blocking).
	ResolveMCPPrompt(ctx context.Context, name, args string) (string, error)
}

// HistoryItem is one renderable entry of the conversation, used when a resumed
// session is redrawn into the transcript.
type HistoryItem struct {
	Kind     string // "user", "assistant", "tool_call", "tool_result"
	Text     string
	ToolName string
	ToolArgs string
}

// SessionInfo is the raw session metadata the picker filters and sorts client-side.
type SessionInfo struct {
	Id        string
	Name      string // user /rename label; "" if none
	Preview   string // first user message
	Workspace string
	Model     string
	Messages  int
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Title is the session's rename, else its first message, else a placeholder.
func (s SessionInfo) Title() string {
	switch {
	case s.Name != "":
		return s.Name
	case s.Preview != "":
		return s.Preview
	default:
		return "(empty session)"
	}
}

// Config holds parameters for creating a new agent TUI.
type Config struct {
	Ctx           context.Context // base context; turns derive cancellable children
	Client        *parallelworks.Client
	Agent         AgentRunner
	Commands      []SlashCommandInfo // for the slash palette, pre-sorted by name
	ResumePicker  bool               // start in the session-resume picker
	ResumeHistory bool               // render the agent's loaded conversation on start
	Banner        string             // re-shown on /clear
	Workspace     string             // workspace root, for resolving edited-file paths to line numbers
}

// SlashCommandInfo describes a slash command for the palette overlay.
type SlashCommandInfo struct {
	Name        string
	Usage       string
	Description string
}

// appendHistory adds text unless it duplicates the last entry (bash ignoredups).
func appendHistory(hist []string, text string) []string {
	if n := len(hist); n > 0 && hist[n-1] == text {
		return hist
	}
	return append(hist, text)
}

// seedFromConversation appends a resumed conversation's typed user prompts,
// skipping recorded command/shell blocks and any already in hist.
func seedFromConversation(hist []string, items []HistoryItem) []string {
	seen := make(map[string]bool, len(hist))
	for _, h := range hist {
		seen[h] = true
	}
	for _, it := range items {
		if it.Kind != "user" || isRecordedBlock(it.Text) || seen[it.Text] {
			continue
		}
		seen[it.Text] = true
		hist = append(hist, it.Text)
	}
	return hist
}

// isRecordedBlock reports whether a user message is a recorded slash-command or
// shell block persisted for the model rather than a prompt the user typed, so it
// never resurfaces in up-arrow recall.
func isRecordedBlock(text string) bool {
	t := strings.TrimSpace(text)
	return strings.HasPrefix(t, "<command-input>") || strings.HasPrefix(t, "<shell-input>")
}

type agentStartedMsg struct {
	events <-chan any
}

func runAgentTurn(agent AgentRunner, ctx context.Context, prompt string, images []ImageAttachment) tea.Cmd {
	return func() tea.Msg {
		events := agent.RunTurnStreaming(ctx, prompt, images...)
		return agentStartedMsg{events: events}
	}
}

func readNextAgentEvent(ch <-chan any) tea.Cmd {
	return func() tea.Msg {
		if ch == nil {
			return nil
		}
		evt, ok := <-ch
		if !ok {
			return nil
		}

		// Confirm requests arrive on the same channel as tool events so they
		// are processed strictly in order with the tool_start that caused them.
		if cm, ok := evt.(ConfirmRequestMsg); ok {
			return cm
		}

		// Type-assert the AgentStreamEvent and convert to TUI messages.
		type streamEvt interface {
			GetType() string
			GetContent() string
			GetName() string
			GetArgs() string
			GetResult() string
			GetIsError() bool
			GetIters() int
		}

		if e, ok := evt.(streamEvt); ok {
			switch e.GetType() {
			case "chunk":
				return agentStreamChunkMsg{Content: e.GetContent()}
			case "tool_start":
				return agentToolStartMsg{Name: e.GetName(), Args: e.GetArgs()}
			case "tool_end":
				return agentToolEndMsg{Name: e.GetName(), Result: e.GetResult(), IsError: e.GetIsError()}
			case "done":
				return agentTurnDoneMsg{Content: e.GetContent(), Iterations: e.GetIters()}
			case "error":
				return agentErrorMsg{Err: fmt.Errorf("%s", e.GetContent())}
			}
		}

		return nil
	}
}

func fetchModelsCmd(ctx context.Context, client *parallelworks.Client) tea.Cmd {
	return func() tea.Msg {
		resp, err := client.ListAiChatModels(ctx)
		if err != nil {
			return modelsErrMsg{Err: err}
		}
		return modelsLoadedMsg{Models: resp.Data}
	}
}

func fetchModelMetadataCmd(ctx context.Context, client *parallelworks.Client) tea.Cmd {
	return func() tea.Msg {
		if client == nil {
			return nil
		}
		resp, err := client.ListAiChatModels(ctx)
		if err != nil {
			return nil
		}
		return modelMetadataLoadedMsg{Models: resp.Data}
	}
}

func fetchAllocationsCmd(ctx context.Context, client *parallelworks.Client) tea.Cmd {
	return func() tea.Msg {
		resp, err := client.ListUserAllocations(ctx)
		if err != nil {
			return allocationsErrMsg{Err: err}
		}
		return allocationsLoadedMsg{Allocations: *resp}
	}
}

// clearHint is shown right-aligned above the input while a clear is armed.
const clearHint = "Esc again to clear"

// escAgainHintView right-aligns the clear confirmation hint to the input width.
func escAgainHintView(width int) string {
	pad := max(width-lipgloss.Width(clearHint), 0)
	return strings.Repeat(" ", pad) + dimStyle.Render(clearHint)
}
