package tui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/internal/auth"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// SignInPrompt shows what a sign-in asks of the person; anything else it says arrives through Write.
type SignInPrompt interface {
	io.Writer
	BrowserURL(auth.BrowserPrompt)
	DeviceCode(auth.DeviceCodePrompt)
}

// RemoteControlStatus is what /rc reports and /settings toggles.
type RewindMode string

const (
	RewindCodeAndConversation RewindMode = "code_and_conversation"
	RewindConversation        RewindMode = "conversation"
	RewindCode                RewindMode = "code"
)

type RewindCheckpoint struct {
	ID         string
	Prompt     string
	CreatedAt  time.Time
	HasChanges bool
}

type RewindResult struct {
	Prompt        string
	FilesRestored int
	Mode          RewindMode
}

type RemoteControlStatus struct {
	Enabled bool
	URL     string
	// NewSessions is the machine's remoteControl setting; RemoteStart its
	// remoteStart setting.
	NewSessions bool
	RemoteStart bool
	Ceiling     string
	// Tunnel is the daemon's own platform link; nil when it has none.
	Tunnel *serverapi.RemoteTunnel
}

// rootSessionID names the main conversation's session in the switcher
// registry; every other id is a subagent task id.
const rootSessionID = "root"

// RootSessionID is rootSessionID for clients that address the main
// conversation from outside the package (TurnStartedMsg, HistoryChangedMsg).
const RootSessionID = rootSessionID

type agentState int

const (
	stateReady agentState = iota
	stateAskUser
	stateConfirm
	statePlanApprove
)

// agentModalOpen reports whether a prompt the agent raised owns the footer.
// Resetting the state under one orphans its response channel, which wedges every
// later prompt, so callers leave the state alone while it is up.
func agentModalOpen(s agentState) bool {
	switch s {
	case stateConfirm, stateAskUser, statePlanApprove:
		return true
	}
	return false
}

// AgentRunner drives a session; package code's ClientRunner and childRunner implement it.
type AgentRunner interface {
	// RunTurnStreaming runs a turn and sends real-time events.
	// Events are AgentStreamEvent structs with Type, Content, Name, Args, Result, IsError, Iters fields.
	RunTurnStreaming(ctx context.Context, prompt string, images ...ImageAttachment) <-chan any
	// SaveImageAttachment writes a pasted image into the session's cache folder
	// and returns the file path the transcript placeholder links to.
	SaveImageAttachment(seq int, data []byte, mime string) (string, error)
	// SaveTextAttachment writes a large pasted text where the agent's tools can
	// read it and returns that path.
	SaveTextAttachment(seq int, text string) (string, error)
	SetModelCatalog(models []parallelworks.ModelEntry)
	ToolCallingMode() string
	NoToolsMode() bool
	ProviderUsageAvailable() bool
	// EffectiveEffort returns the effort actually in force: the gateway-applied
	// level when reported, and active=false when the configured level was
	// dropped rather than applied.
	EffectiveEffort() (level string, active bool)
	UsageStatusLine() string
	// UsageTokens returns cumulative input and output token counts for the
	// live activity indicator's ↑/↓ display.
	UsageTokens() (input, output int64)

	SettingsService
	// RemoteControl reports whether the web app may drive this session.
	RemoteControl() bool
	// SetRemoteControl opens or closes this session to the web app.
	SetRemoteControl(enabled bool)
	// SetPermissionModeByName moves to a named mode, as approving a plan does.
	// An unknown name is ignored.
	SetPermissionModeByName(ctx context.Context, mode string)
	// PlanCommand runs /plan: the session moves its own mode, files its own
	// record, and answers with the plan it has, so this reports what to render.
	PlanCommand(args string) (PlanResult, error)
	// Remote reports that the session is hosted on another machine, so its plan
	// file and workspace are not reachable from here.
	Remote() bool
	// NotifyIdle fires the idle_prompt notification hook after the UI has sat
	// ready with no input for a while.
	NotifyIdle()

	// RunShellCommand runs a `!` shell command locally in the workspace,
	// records it and its output into the conversation, and returns the output
	// for display.
	RunShellCommand(ctx context.Context, command string) (string, error)

	// Goal support. GoalCommand applies /goal's argument and returns the text to
	// display; the session owns the loop, so any turn the command starts arrives
	// on the event feed. GoalStatus backs the marker above the composer.
	GoalCommand(args string) (string, error)
	GoalStatus() GoalStatus

	// Rewind support
	RewindCheckpoints() []RewindCheckpoint
	Rewind(ctx context.Context, checkpointID string, mode RewindMode) (RewindResult, error)

	// Slash command support
	HandleSlashCommand(ctx context.Context, name, args string) (string, error)
	// CompactConversation reports whether it compacted anything, so a refusal is
	// not rendered as a completed compaction.
	CompactConversation(ctx context.Context, args string) (string, bool, error)
	// HasSlashPrompt reports whether /name dispatches to a skill or custom
	// command rather than a built-in, so the expansion can be deferred.
	HasSlashPrompt(name string) bool
	// ValidateSlashPrompt checks argument quoting before a deferred resolver can
	// perform activation or dynamic shell side effects.
	ValidateSlashPrompt(name, args string) error
	// PaletteCommands returns the current built-in/skill/custom command palette
	// entries, so the palette can refresh after /skills reload.
	PaletteCommands() []SlashCommandInfo
	// ResolveSkill returns the expanded prompt for a user-invoked skill (ok=false
	// otherwise); checked before ResolveCustomCommand so skills win collisions.
	ResolveSkill(ctx context.Context, name, args string) (string, bool)
	// RecordCommandOutput records an informational slash command and its output
	// into the conversation so the model can reference it on the next turn.
	// No-op for commands whose output isn't worth sharing with the model.
	RecordCommandOutput(name, args, output string)
	// ResolveCustomCommand returns the resolved prompt for a user-defined slash
	// command, or ok=false if name is a built-in / unknown command.
	ResolveCustomCommand(ctx context.Context, name, args string) (string, bool)

	// SignIn hands the browser link or device code to prompt, or returns ErrPasteSignIn when only a paste can sign in.
	SignIn(ctx context.Context, prompt SignInPrompt) (string, error)
	// ReauthenticateWithCredential applies a token/API key captured by the
	// secure prompt subprocess.
	ReauthenticateWithCredential(ctx context.Context, credential string) (string, error)
	// CurrentClient returns the agent's active SDK client, which is swapped in
	// on re-authentication so the TUI can follow the freshly-authenticated one.
	CurrentClient() *parallelworks.Client

	SessionService
	// ResumeSession loads the given session into the agent (messages, model,
	// conversation id) so the conversation continues where it left off.
	ResumeSession(ctx context.Context, id string) error
	// CanResumeSession reports whether resuming id would be refused (the
	// session is live in another process) without changing any state, so the
	// picker can refuse before the current conversation's view is torn down.
	CanResumeSession(id string) error
	// QueueMessage hands text to the current session's own queue, behind its
	// running turn, so it still runs there after this window switches away.
	QueueMessage(text string) error
	// SessionLabel is the current session's display label, empty when it has
	// neither a rename nor a generated name.
	SessionLabel() string
	ConversationHistory() []HistoryItem
	// SearchFiles returns workspace files matching query for the @ file picker.
	SearchFiles(query string) []string

	// LoadInputHistory returns prompts previously submitted in this workspace.
	LoadInputHistory() []string
	// AppendInputHistory persists a submitted prompt for recall in later runs.
	AppendInputHistory(text string)

	HooksService
	MCPService
	// MCPPromptCommands returns palette entries for connected servers' prompts.
	MCPPromptCommands() []SlashCommandInfo
	// ResolveMCPPrompt renders the MCP prompt behind /mcp__<server>__<prompt>
	// with space-separated args into prompt text (blocking).
	ResolveMCPPrompt(ctx context.Context, name, args string) (string, error)

	// Subagent returns the live child agent for a subagent id (or nil), so the
	// switcher can view and prompt it like the root.
	Subagent(id string) AgentRunner
	// Subagents lists the session root's live children in spawn order, so the
	// switcher can rebuild its rows (e.g. children revived by a session resume).
	Subagents() []SubagentInfo
	// PendingSubagentWork reports whether queued background completions or
	// interim child messages await delivery, gating the idle auto-continuation.
	PendingSubagentWork() bool
	Username() string
	FetchUsername(ctx context.Context) string

	// StopSubagent cancels a child subagent's in-flight turn.
	StopSubagent(id string)
	// StopAllSubagents cancels every child subagent's in-flight turn.
	StopAllSubagents()
	DirectSubagent(ctx context.Context, id, text string) (bool, error)
	// Steer delivers a message into this session's running turn, injected at
	// the next model-call boundary. Reports false when no turn was live to take
	// it, so the caller submits a normal turn instead.
	Steer(ctx context.Context, text string) (bool, error)
	// ClearSubagents stops every child subagent and forgets it, releasing the
	// retained histories (used by /clear).
	ClearSubagents(ctx context.Context)
}

// ModelService is the part of AgentRunner the /model, /allocation and /effort pickers drive.
type ModelService interface {
	SetModel(model string)
	SaveModelPreference(model string)
	SetSubagentModel(model string)
	// ToolsEffectivelyDisabled is true under the launch flag or after the model rejected tools at runtime.
	ToolsEffectivelyDisabled() bool
	Allocation() string
	SetAllocation(allocation string)
	SaveAllocationPreference(allocation string)
	Effort() string
	SetEffort(effort string)
	// SupportedEfforts is empty when the platform doesn't know the model: offer the full vocabulary.
	SupportedEfforts() []string
	SaveEffortPreference(effort string)
}

// SettingsService is the part of AgentRunner the /settings menu drives, and the pickers it pushes.
type SettingsService interface {
	ModelService
	Model() string
	// SubagentModel is the default for delegated tasks; empty means children inherit the session's.
	SubagentModel() string
	PermissionModeString() string
	CyclePermissionMode(ctx context.Context) string
	AttributionEnabled() bool
	SetAttribution(ctx context.Context, enabled bool)
	AutoScrollEnabled() bool
	SetAutoScroll(enabled bool)
	ReduceMotionEnabled() bool
	SetReduceMotion(enabled bool)
	MouseClicksEnabled() bool
	SetMouseClicks(enabled bool)
	// The subagent setters apply at the session root and persist the choice.
	SubagentsDisabled() bool
	SetSubagentsDisabled(disabled bool)
	SubagentConcurrency() int
	SetSubagentConcurrency(n int)
	SubagentDepthLimit() int
	SetSubagentDepthLimit(n int)
	// SessionRetentionDays is how long the startup sweep keeps saved sessions; zero or less keeps them forever.
	SessionRetentionDays() int
	SetSessionRetentionDays(n int)
	// AutoCompactWindow caps the window auto-compaction sizes against; 0 is the model's own.
	AutoCompactWindow() int64
	SetAutoCompactWindow(n int64)
	// RemoteControlStatus is what /rc reports and /settings toggles.
	RemoteControlStatus() RemoteControlStatus
	// SetRemoteControlNewSessions sets whether new sessions on this machine start with remote control on.
	SetRemoteControlNewSessions(enabled bool)
	// SetRemoteStart sets whether the web app may start sessions here.
	SetRemoteStart(enabled bool)
	// CycleRemoteCeiling advances the widest mode the web app may drive and returns its name.
	CycleRemoteCeiling() string
}

// MCPService is the part of AgentRunner the /mcp browser drives.
type MCPService interface {
	MCPServers() []MCPServerInfo
	ReconnectMCPServer(ctx context.Context, name string)
	SetMCPServerEnabled(ctx context.Context, name string, enabled bool)
}

// SessionsChange is one change to the agents list: the sessions whose
// listing changed, with the current row of each still listed. Full asks for
// the whole list again, when changes outran the reader.
type SessionsChange struct {
	Ids  []string
	Rows []SessionInfo
	Full bool
}

// SessionService is the part of AgentRunner the resume picker drives.
type SessionService interface {
	ResumableSessions() []SessionInfo
	// AgentSessions lists every session for the agents list, this window's
	// own included and marked Current.
	AgentSessions() ([]SessionInfo, error)
	// WatchSessions delivers each change to the list AgentSessions reads. The
	// channel closes when the feed drops; stop ends it.
	WatchSessions() (changes <-chan SessionsChange, stop func(), err error)
	// RenameSavedSession relabels a saved session by id, active or not.
	RenameSavedSession(id, name string) error
	// SessionHistory reads a saved session for a preview, without adopting it.
	SessionHistory(id string) ([]HistoryItem, error)
	// StopSession interrupts a session's turn; an unloaded session has
	// nothing to stop.
	StopSession(id string) error
	// ArchiveSession stops a session's work and drops it from the agents
	// list; opening it again restores it.
	ArchiveSession(id string) error
	PinSession(id string, pinned bool) error
	DeleteSavedSession(id string) error
	// ForkSavedSession copies a session and returns the copy's id.
	ForkSavedSession(id string) (string, error)
	// NewSession starts a session in workspace, or with worktree in a new git
	// worktree of it.
	NewSession(workspace string, worktree bool) (SessionInfo, error)
	// AgentsGrouping is the agents list's saved grouping: "project",
	// "status" or "model".
	AgentsGrouping() string
	SetAgentsGrouping(grouping string)
	// AgentsKeymap is the user's agents-list key overrides, action to keys.
	AgentsKeymap() map[string][]string
}

// HooksService is the part of AgentRunner the /hooks browser reads.
type HooksService interface {
	HookStatus() HooksStatus
}

// SubagentInfo describes one live child of the session root for the switcher.
type SubagentInfo struct {
	ID          string
	Description string
	Background  bool
	Color       string
	AgentType   string
}

// SplitSlashInvocation parses a "/name args" prompt (ok=false otherwise); the
// single parser for every dispatch path so input can't resolve differently.
func SplitSlashInvocation(text string) (name, args string, ok bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") || len(text) == 1 {
		return "", "", false
	}
	rest := text[1:]
	// TrimSpace from the separator on: a fixed +1 slice would leave orphan bytes
	// after a multi-byte whitespace rune.
	if i := strings.IndexFunc(rest, unicode.IsSpace); i >= 0 {
		return rest[:i], strings.TrimSpace(rest[i:]), true
	}
	return rest, "", true
}

// /plan's answer leaves one of five things for the window to do, crossing from
// the session as strings for the same reason the permission modes do.
const (
	PlanAnswer = "answer"
	PlanShow   = "show"
	PlanTurn   = "turn"
	PlanOpen   = "open"
	PlanQuiet  = "quiet"
)

// PlanResult is what /plan answered. Output carries prose the session wrote; the
// line naming the plan file is composed here instead, because it wraps to the
// window's width.
type PlanResult struct {
	Action string
	Output string
	Body   string
	Path   string
}

// HistoryItem is one renderable entry of the conversation, used when a resumed
// session is redrawn into the transcript.
type HistoryItem struct {
	// Kind is "user", "assistant", "thinking", "tool_call", "tool_result",
	// "notice", "plan_view", or "goal_view" — a recorded /plan or /goal, whose
	// ToolName is the invocation and whose Text is the plan file it named or the
	// answer it gave, rather than anything to do with a tool.
	Kind     string
	Text     string
	ToolName string
	ToolArgs string
	FromMain bool // user-role message authored by the main session's model, not the human
	// Goal carries a "goal_progress" record's fields, already decoded: the
	// transport types are the daemon's, and tui does not import them.
	Goal *GoalProgressMsg
	// PlanBody is a "plan_view" record's plan as the file reads now, resolved by
	// the session because the file is on its host rather than the viewer's.
	PlanBody string
}

// SessionInfo is the raw session metadata the picker filters and sorts client-side.
type SessionInfo struct {
	Id        string
	Name      string // user /rename label; "" if none
	AutoName  string // harness-generated label; "" if none
	Preview   string // first user message
	Workspace string
	Model     string
	Messages  int
	CreatedAt time.Time
	UpdatedAt time.Time
	// Status is the session's live state ("running", "awaiting_approval",
	// "live_elsewhere"; empty or "idle" otherwise), rendered as the row's
	// status dot. LiveHost names the holder for live_elsewhere.
	Status   string
	LiveHost string
	// Hosted marks an idle session this machine's daemon still holds loaded.
	Hosted   bool
	Branch   string
	Archived bool
	Pinned   bool
	Effort   string
	// Tokens are the session's input and output token totals.
	Tokens [2]int64
	// Error is why the last turn failed, while the daemon still hosts it.
	Error   string
	Current bool
}

// Title is the session's display label, or a placeholder when it has none.
func (s SessionInfo) Title() string {
	if label := serverapi.SessionLabel(s.Name, s.AutoName, s.Preview); label != "" {
		return label
	}
	return emptySessionTitle
}

const emptySessionTitle = "(empty session)"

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
	InitialPrompt string             // auto-submitted as the first user turn (--agent initialPrompt)
	// AgentCenter opens the agents list at launch (`pw agents`) in place of
	// the resume picker.
	AgentCenter bool
	// IsPlanFile reports whether a written path is a plan document, whose diff
	// the plan block repeats. Injected because the file lives on the session's
	// host: where this machine keeps its own plans says nothing about it. Nil
	// (tests) folds nothing.
	IsPlanFile func(path string) bool
	// OnDraft, when set, receives the composer's text as it changes so other
	// windows attached to the same session can mirror it live; the receiver
	// owns debouncing. Nil (in-process, tests) disables mirroring.
	OnDraft func(string)
}

// SlashCommandInfo describes a slash command for the palette overlay.
type SlashCommandInfo struct {
	Name        string
	Usage       string
	Description string
	// MCP marks a dynamically merged MCP prompt entry, so re-merges replace
	// them without touching a user command that happens to carry an mcp__ name.
	MCP bool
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
	events  <-chan any
	session string
}

// promptSpec is a turn's prompt: literal text, or a deferred resolver run on
// the turn goroutine (it may execute shell, so it must not block the UI and
// must cancel with the turn). text always holds what the user typed.
type promptSpec struct {
	text    string
	resolve func(ctx context.Context) string
}

func (p promptSpec) value(ctx context.Context) string {
	if p.resolve != nil {
		return p.resolve(ctx)
	}
	return p.text
}

func runAgentTurn(agent AgentRunner, ctx context.Context, prompt promptSpec, images []ImageAttachment, session string) tea.Cmd {
	return func() tea.Msg {
		events := agent.RunTurnStreaming(ctx, prompt.value(ctx), images...)
		return agentStartedMsg{events: events, session: session}
	}
}

// StreamEvent is the shape readNextAgentEvent decodes agent events through.
// The sender (code.AgentStreamEvent) must satisfy it, and the code package
// pins that with `var _ tui.StreamEvent = AgentStreamEvent{}` — a renamed
// getter would otherwise still build and silently kill the whole event pump.
type StreamEvent interface {
	GetType() string
	GetContent() string
	GetName() string
	GetArgs() string
	GetResult() string
	GetIsError() bool
	GetIters() int
	GetID() string
	GetBackground() bool
	GetColor() string
	GetAgentType() string
	GetInterim() bool
	GetStartLine() int
	GetInterrupted() bool
}

// readNextAgentEvent pumps one event off a session's channel and tags the
// produced message with that session id so the model routes it to the right
// session's transcript. subagent_* events additionally carry their own child id.
func readNextAgentEvent(ch <-chan any, session string) tea.Cmd {
	return func() tea.Msg {
		if ch == nil {
			return nil
		}
		// A nil message re-arms nothing and would end the pump mid-turn, so an
		// event this TUI does not render (user_note) is skipped, not returned.
		for evt := range ch {
			if msg := agentEventMsg(evt, session); msg != nil {
				return msg
			}
		}
		return nil
	}
}

func agentEventMsg(evt any, session string) tea.Msg {
	// Confirm requests arrive on the same channel as tool events so they
	// are processed strictly in order with the tool_start that caused them.
	// A pre-stamped session (a subagent's forwarded confirm) is preserved.
	if cm, ok := evt.(ConfirmRequestMsg); ok {
		if cm.Session == "" {
			cm.Session = session
		}
		return cm
	}

	if e, ok := evt.(StreamEvent); ok {
		switch e.GetType() {
		case "chunk":
			return agentStreamChunkMsg{Content: e.GetContent(), Session: session}
		case "reasoning":
			return agentReasoningMsg{Content: e.GetContent(), Session: session}
		case "notice":
			return agentNoticeMsg{Content: e.GetContent(), Session: session}
		case "warning":
			return agentNoticeMsg{Content: e.GetContent(), Session: session, Warn: true}
		case "retract":
			return agentRetractMsg{Session: session}
		case "tool_start":
			return agentToolStartMsg{Name: e.GetName(), Args: e.GetArgs(), StartLine: e.GetStartLine(), Session: session}
		case "tool_update":
			return agentToolUpdateMsg{Name: e.GetName(), Args: e.GetArgs(), Session: session}
		case "tool_end":
			return agentToolEndMsg{Name: e.GetName(), Result: e.GetResult(), IsError: e.GetIsError(), Session: session}
		case "done":
			return agentTurnDoneMsg{Content: e.GetContent(), Iterations: e.GetIters(), Session: session}
		case "error":
			return agentErrorMsg{Err: fmt.Errorf("%s", e.GetContent()), Session: session, Interrupted: e.GetInterrupted()}
		case "subagent_start":
			return SubagentEventMsg{Type: "subagent_start", ID: e.GetID(), Description: e.GetName(), Background: e.GetBackground(), Color: e.GetColor(), AgentType: e.GetAgentType(), Session: session, Chain: true}
		case "subagent_action":
			return SubagentEventMsg{Type: "subagent_action", ID: e.GetID(), Action: e.GetContent(), Session: session, Chain: true}
		case "subagent_end":
			return SubagentEventMsg{Type: "subagent_end", ID: e.GetID(), Summary: e.GetResult(), IsError: e.GetIsError(), Session: session, Chain: true}
		case "subagent_delivered":
			return SubagentEventMsg{Type: "subagent_delivered", ID: e.GetID(), Description: e.GetName(), Summary: e.GetResult(), Action: e.GetContent(), Interim: e.GetInterim(), Session: session, Chain: true}
		}
	}

	return nil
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
