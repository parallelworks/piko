package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

type (
	RewindMode          = serverapi.RewindMode
	RewindCheckpoint    = serverapi.RewindCheckpoint
	ReviewDenial        = serverapi.ReviewDenial
	RewindResult        = serverapi.RewindResponse
	ForkResult          = serverapi.ForkResponse
	SubagentInfo        = serverapi.Subagent
	HistoryItem         = serverapi.HistoryItem
	GoalStatus          = serverapi.GoalStatus
	RemoteControlStatus = permissions.RemoteControlStatus
)

const (
	RewindCodeAndConversation = serverapi.RewindCodeAndConversation
	RewindConversation        = serverapi.RewindConversation
	RewindCode                = serverapi.RewindCode
)

// rootSessionID names the main conversation's session in the switcher
// registry; every other id is a subagent task id.
const rootSessionID = "root"

// RootSessionID is rootSessionID for clients that address the main
// conversation from outside the package (TurnStartedMsg, HistoryChangedMsg).
const RootSessionID = rootSessionID

// AgentRunner drives a session; package code's ClientRunner and childRunner implement it.
type AgentRunner interface {
	// RunTurnStreaming runs a turn and sends its events: AgentEvent values and ConfirmRequestMsg prompts.
	RunTurnStreaming(ctx context.Context, prompt string, pastes []serverapi.PasteRef, images ...ImageAttachment) <-chan any
	// SaveImageAttachment writes a pasted image into the session's cache folder
	// and returns the file path the transcript placeholder links to.
	SaveImageAttachment(seq int, data []byte, mime string) (string, error)
	// DeniesRead reports whether a deny rule of the session covers reading the file at path, which is on this machine.
	DeniesRead(path string) (bool, error)
	// SaveTextAttachment saves a collapsed paste with the session, which
	// numbers it.
	SaveTextAttachment(text string) (TextAttachment, error)
	SetModelCatalog(models []parallelworks.ModelEntry)
	// ModelName is the name shown in place of model's ID, or the ID when it has none.
	ModelName(model string) string
	ToolCallingMode() string
	// EffectiveEffort returns the effort actually in force: the gateway-applied
	// level when reported, and active=false when the configured level was
	// dropped rather than applied.
	EffectiveEffort() (level string, active bool)
	// WorktreeDir is where the session works in the worktree it moved into, "" while it works where it launched.
	WorktreeDir() string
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
	// RequestRecap has the session recapped while the user is away; cancelling ctx stops it.
	RequestRecap(ctx context.Context)

	// RunShellCommand records the `!` run for the session to reply to; progress hears its newest lines until it returns.
	RunShellCommand(ctx context.Context, command string, progress func(serverapi.ShellProgress)) (ShellResult, error)
	// BackgroundCommands moves the running Bash calls, and the `!` command this window runs, to the background shells.
	BackgroundCommands(ctx context.Context) error
	// DetachShellCommand moves only the `!` command this window runs to the background shells, reporting whether one moved.
	DetachShellCommand(ctx context.Context) (bool, error)

	// Goal support. GoalCommand applies /goal's argument and returns the text to
	// display; the session owns the loop, so any turn the command starts arrives
	// on the event feed. GoalStatus backs the marker above the composer.
	GoalCommand(args string) (string, error)
	GoalStatus() GoalStatus
	// GoalCondition reads the unfinished goal's condition for /goal edit, empty with none.
	GoalCondition() (string, error)

	// Rewind support
	RewindCheckpoints() []RewindCheckpoint
	Rewind(ctx context.Context, checkpointID string, mode RewindMode) (RewindResult, error)

	// ReviewDenials and ApproveReviewDenial back /approve.
	ReviewDenials() []ReviewDenial
	ApproveReviewDenial(ctx context.Context, id string) error

	// Slash command support
	HandleSlashCommand(ctx context.Context, name, args string) (string, error)
	// CompactConversation reports whether it compacted anything, so a refusal is
	// not rendered as a completed compaction. Its text is the summary, or why nothing was compacted.
	CompactConversation(ctx context.Context, args string) (string, bool, error)
	// HasSlashPrompt reports whether /name dispatches to a skill or custom
	// command rather than a built-in, so the expansion can be deferred.
	HasSlashPrompt(name string) bool
	// ValidateSlashPrompt checks availability and structured arguments before a deferred resolver runs.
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

	// SignIn hands the browser link or device code to prompt, or returns host.ErrPasteSignIn when only a paste can sign in.
	SignIn(ctx context.Context, prompt host.SignInPrompt) (string, error)
	// ReauthenticateWithCredential applies a token/API key captured by the
	// secure prompt subprocess.
	ReauthenticateWithCredential(ctx context.Context, credential string) (string, error)
	// CurrentClient returns the agent's active SDK client, which is swapped in
	// on re-authentication so the TUI can follow the freshly-authenticated one.
	CurrentClient() *parallelworks.Client

	SessionService
	// HoldsSession reports that a launch into the agents list or the resume picker still holds its session back.
	HoldsSession() bool
	// StartSession creates the session such a launch held back until the
	// window left its picker, reporting whether it did.
	StartSession() (bool, error)
	// ResumeSession loads the given session into the agent (messages, model,
	// conversation id) so the conversation continues where it left off;
	// moveHere runs it in this window's workspace instead of its own.
	ResumeSession(ctx context.Context, id string, moveHere bool) (ResumedSession, error)
	// CanResumeSession reports whether resuming id would be refused (the
	// session is live in another process) without changing any state, so the
	// picker can refuse before the current conversation's view is torn down.
	CanResumeSession(id string) error
	// QueueMessage hands text to the current session's own queue, behind its
	// running turn, so it still runs there after this window switches away.
	QueueMessage(text string, pastes []serverapi.PasteRef) error
	// RestoreSession brings back the archived session this runner drives, so a message can run in it.
	RestoreSession() error
	// SessionLabel is the current session's display label, empty when it has
	// neither a rename nor a generated name.
	SessionLabel() string
	// ForkSession runs /fork on the daemon; an error means no copy was made, and a refused prompt is told in Output.
	ForkSession(prompt string, pastes []serverapi.PasteRef) (ForkResult, error)
	BranchSession() (ForkResult, error)
	ConversationHistory() []HistoryItem
	// SearchFiles returns workspace files matching query for the @ file picker.
	SearchFiles(query string) []string

	// LoadInputHistory returns prompts previously submitted in this workspace.
	LoadInputHistory() []InputEntry
	// AppendInputHistory persists a submitted prompt for recall in later runs.
	AppendInputHistory(entry InputEntry)
	// SessionId is the session this runner drives, which saved its transcript's pastes.
	SessionId() string

	HooksService
	MCPService
	ShellService
	SkillsService
	PermissionsService
	DiffService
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
	// interim child messages await delivery.
	PendingSubagentWork() bool
	// RunningShells counts the main session's background commands still running.
	RunningShells() int
	RunningMonitors() int
	// SubagentUsage holds each of the session's children's own token counts, keyed by id.
	SubagentUsage() map[string]serverapi.SubagentUsage
	Username() string
	FetchUsername(ctx context.Context)

	// StopSubagent cancels a child subagent's in-flight turn.
	StopSubagent(id string)
	// StopAllSubagents cancels every child subagent's in-flight turn.
	StopAllSubagents()
	// DismissSubagent takes an idle child off the session's list for every window; running again lists it again.
	DismissSubagent(id string) error
	DirectSubagent(ctx context.Context, id, text string, pastes []serverapi.PasteRef, images []ImageAttachment) (noteID string, delivered bool, err error)
	// Steer delivers a message into this session's running turn, injected at
	// the next model-call boundary, and returns the id naming it. Reports false
	// when no turn was live to take it, so the caller submits a normal turn instead.
	Steer(ctx context.Context, text string, pastes []serverapi.PasteRef, images []ImageAttachment) (noteID string, delivered bool, err error)
	// WithdrawSteers takes back steered messages by id, returning those taken back; the model already has the rest.
	WithdrawSteers(ctx context.Context, noteIDs []string) ([]string, error)
	// SendNow has the running turn take the steered messages at once.
	SendNow(ctx context.Context) error
	// ClearSubagents stops every child subagent and forgets it, releasing the
	// retained histories (used by /clear).
	ClearSubagents(ctx context.Context)
}

// ModelService is the part of AgentRunner the /model, /allocation and /effort pickers drive.
type ModelService interface {
	Model() string
	SetModel(model string)
	SaveModelPreference(model string)
	// SubagentModel is the default for delegated tasks; empty means children inherit the session's.
	SubagentModel() string
	SetSubagentModel(model string)
	// ToolsEffectivelyDisabled is true under the launch flag or after the model rejected tools at runtime.
	ToolsEffectivelyDisabled() bool
	Allocation() string
	EffectiveAllocation() string
	SetAllocation(allocation string)
	SaveAllocationPreference(allocation string)
	Effort() string
	SetEffort(effort string)
	// SupportedEfforts is empty when the platform doesn't know the model, which then gets a level as picked.
	SupportedEfforts() []string
	// SaveEffortPreference sets effort as SetEffort does, and keeps it for new sessions.
	SaveEffortPreference(effort string)
}

// SettingsService is the part of AgentRunner the /settings menu drives, and the pickers it pushes.
type SettingsService interface {
	ModelService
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
	RecapEnabled() bool
	SetRecap(enabled bool)
	// AutoUpdateEnabled is whether the daemon installs a newer pw the platform serves.
	AutoUpdateEnabled() bool
	SetAutoUpdate(enabled bool)
	// The subagent setters apply at the session root and persist the choice.
	SubagentsDisabled() bool
	SetSubagentsDisabled(disabled bool)
	SubagentConcurrency() int
	SetSubagentConcurrency(n int)
	SubagentDailyLimit() int
	SetSubagentDailyLimit(n int)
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
	// EnableExistingRemoteControl opens saved sessions once, without changing the default.
	EnableExistingRemoteControl() (serverapi.EnableExistingResult, error)
	// SetRemoteStart sets whether the web app may start sessions here.
	SetRemoteStart(enabled bool)
	// SetRemoteShell sets whether the web app may run ! commands in sessions here.
	SetRemoteShell(enabled bool)
	// CycleRemoteCeiling advances the widest mode the web app may drive and returns its name.
	CycleRemoteCeiling() string
	// SetRemoteCeiling sets the widest mode the web app may drive, by its name.
	SetRemoteCeiling(mode string)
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
	// StopSession interrupts a session's turn and pauses its goal; an unloaded
	// session has nothing to stop.
	StopSession(id string) error
	// ArchiveSession stops a session's work and lists it as archived; opening
	// it again restores it.
	ArchiveSession(id string) error
	// UnarchiveSession restores an archived session without opening it.
	UnarchiveSession(id string) error
	PinSession(id string, pinned bool) error
	// DeleteSavedSession deletes a session, and with worktreeRoot set the worktree there that SessionWorktree reported
	// it could remove.
	DeleteSavedSession(id, worktreeRoot string) error
	// SessionWorktree is the worktree a session works in, with what removing it would delete.
	SessionWorktree(id string) (serverapi.SessionWorktree, error)
	// ForkSavedSession copies a session and returns the copy's id.
	ForkSavedSession(id string) (string, error)
	NewSession(workspace string) (SessionInfo, error)
	// NewBlankSession is NewSession for a window that only leaves the one it is in: its SessionStart hooks wait for its first turn.
	NewBlankSession(workspace string) (SessionInfo, error)
	// NewWorktreeSession starts a session in workspace that works in its
	// repository's worktree name, reopened when it exists; "" makes a new one.
	NewWorktreeSession(workspace, name string) (SessionInfo, error)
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

// ShellService is the part of AgentRunner the /tasks panel drives.
type ShellService interface {
	Shells(ctx context.Context) ([]serverapi.Shell, error)
	ShellOutput(ctx context.Context, id string) (serverapi.ShellOutput, error)
	StopShell(ctx context.Context, id string) error
}

// CommandService is the part of AgentRunner that runs a slash command.
type CommandService interface {
	HandleSlashCommand(ctx context.Context, name, args string) (string, error)
}

// noteCommandService answers a command with its note apart, so the terminal can say how to run it again.
type noteCommandService interface {
	SlashCommandAnswer(ctx context.Context, name, args string) (serverapi.CommandResponse, error)
}

// SkillsService is the part of AgentRunner the /skills browser drives; its changes run as /skills subcommands.
type SkillsService interface {
	CommandService
	SkillsStatus(context.Context) (SkillsStatus, error)
}

// PermissionsService is the part of AgentRunner the Permissions panel reads its rules from, and adds directories through.
type PermissionsService interface {
	PermissionRules() (serverapi.PermissionRules, error)
	DirectoryService
}

// DirectoryService is the part of AgentRunner /add-dir's dialogs check a typed directory with, on the daemon's filesystem.
type DirectoryService interface {
	CheckDirectory(ctx context.Context, path string) (serverapi.DirectoryCheck, error)
}

// DiffService is the part of AgentRunner the /diff panel reads.
type DiffService interface {
	WorkspaceDiff(ctx context.Context) (serverapi.WorkspaceDiff, error)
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

// ShellResult is a finished `!` command's output, and the turn the session started to reply to it, nil when none did.
type ShellResult struct {
	Output string
	Reply  *TurnStartedMsg
}

// SessionInfo is the raw session metadata the picker filters and sorts client-side.
type SessionInfo struct {
	Id        string
	Name      string // user /rename label; "" if none
	AutoName  string // harness-generated label; "" if none
	Preview   string // first user message
	Workspace string
	// Worktree is the root of the worktree the session works in, if any.
	Worktree  string
	Model     string
	Messages  int
	CreatedAt time.Time
	UpdatedAt time.Time
	// Status is the row's dot: "running", "awaiting_approval" or "live_elsewhere", whose holder LiveHost names.
	Status string
	// WantsAnswer marks an awaiting_approval session held only by questions.
	WantsAnswer bool
	LiveHost    string
	// Hosted marks an idle session this machine's daemon still holds loaded.
	Hosted       bool
	Branch       string
	PullRequests []string
	// PullRequestStates is each pull request's state as gh last reported it, keyed by URL.
	PullRequestStates map[string]string
	Archived          bool
	Pinned            bool
	Effort            string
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
	ImageOutput      *ImageOutput
	Ctx              context.Context // base context; turns derive cancellable children
	Client           *parallelworks.Client
	Agent            AgentRunner
	Commands         []SlashCommandInfo // for the slash palette, pre-sorted by name
	ResumePicker     bool               // start in the session-resume picker
	ResumeHistory    bool               // render the agent's loaded conversation on start
	Banner           Banner             // re-shown on /clear
	Workspace        string             // where this window starts new sessions and moves resumed ones
	SessionWorkspace string             // where the launch's session runs, which `pw piko -r` leaves in place
	InitialPrompt    string             // auto-submitted as the first user turn (--agent initialPrompt)
	// AgentCenter opens the agents list at launch (`pw agents`) in place of
	// the resume picker.
	AgentCenter bool
	// IsPlanFile reports whether a written path is a plan document, whose diff
	// the plan block repeats. Injected because the file lives on the session's
	// host: where this machine keeps its own plans says nothing about it. Nil
	// (tests) folds nothing.
	IsPlanFile func(path string) bool
	// ResumeCommand is the shell command that opens session id where this TUI connected.
	ResumeCommand func(id string) string
	// OnDraft, when set, receives the composer's text as it changes so other
	// windows attached to the same session can mirror it live; the receiver
	// owns debouncing. Nil (in-process, tests) disables mirroring.
	OnDraft      func(InputEntry)
	WorktreeExit func(context.Context, string, bool) (serverapi.SessionWorktree, bool, error)
	// IntroducePiko plays the notice that pw code is now piko over the window; PikoIntroduced runs once it is dismissed.
	IntroducePiko  bool
	PikoIntroduced func()
}

// ResumedSession is what the window needs to show a session it resumed.
type ResumedSession struct {
	Workspace string
	Banner    Banner
	// StartFeed sends the session's waiting prompts and events, which the window takes once it shows the session.
	StartFeed func()
}

type SlashCommandInfo = serverapi.SlashCommand

// InputEntry is input text with the saved pastes its placeholders send, as ↑ history and shared drafts hold it.
type InputEntry struct {
	Text   string
	Pastes []serverapi.PasteRef
	// dropped holds the paths of images dropped into a message, by placeholder, while this window is open.
	dropped map[string]string
}

// appendHistory adds e unless it duplicates the last entry (bash ignoredups).
func appendHistory(hist []InputEntry, e InputEntry) []InputEntry {
	if n := len(hist); n > 0 && hist[n-1].Text == e.Text && slices.Equal(hist[n-1].Pastes, e.Pastes) {
		return hist
	}
	return append(hist, e)
}

// seedFromConversation appends a resumed conversation's typed user prompts, their pastes
// tagged with session, skipping recorded command/shell blocks and commands nobody typed, which
// the input would run. A prompt that opens with a ! is skipped unmarked too, as an older daemon
// marks nothing: a shell command run in a terminal is in hist and recorded as a block, though one
// sent as piko -p '!ls' is a prompt and is not recalled. A prompt already in hist takes the
// resumed session's pastes rather than showing twice, unless it names more: the session's
// history leaves out a paste that came from another one.
func seedFromConversation(hist []InputEntry, items []HistoryItem, session string) []InputEntry {
	at := make(map[string]int, len(hist))
	for i, h := range hist {
		at[h.Text] = i
	}
	for _, it := range items {
		if it.Kind != "user" || it.Scheduled != nil || it.Untyped || isShellPrefix(it.Text) || isRecordedBlock(it.Text) {
			continue
		}
		pastes := savedPasteRefs(it.Pastes, session)
		i, seen := at[it.Text]
		switch {
		case !seen:
			at[it.Text] = len(hist)
			hist = append(hist, InputEntry{Text: it.Text, Pastes: pastes})
		case len(pastes) > 0 && len(pastes) >= len(hist[i].Pastes):
			hist[i].Pastes = pastes
		}
	}
	return hist
}

// savedPasteRefs names the pastes of a message session recorded.
func savedPasteRefs(views []PasteView, session string) []serverapi.PasteRef {
	var refs []serverapi.PasteRef
	for _, p := range views {
		if p.Id > 0 {
			refs = append(refs, serverapi.PasteRef{Placeholder: p.Placeholder, Id: p.Id, Session: session})
		}
	}
	return refs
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
	stopped <-chan struct{}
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

func runAgentTurn(agent AgentRunner, ctx context.Context, prompt promptSpec, pastes []serverapi.PasteRef, images []ImageAttachment, session string) tea.Cmd {
	return func() tea.Msg {
		events := agent.RunTurnStreaming(ctx, prompt.value(ctx), pastes, images...)
		return agentStartedMsg{events: events, session: session, stopped: ctx.Done()}
	}
}

// AgentEvent is what readNextAgentEvent decodes; each sender pins it, since a renamed getter would still build and silently stop the pump.
type AgentEvent interface {
	GetImages() []serverapi.ImageContent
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
	GetNoteID() string
	GetNotice() string
	GetStartLine() int
	GetCallID() string
	GetInterrupted() bool
	GetDecision() *serverapi.ToolDecision
	GetTurnEnd() *serverapi.TurnEnd
	GetRecorded() bool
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
		// event this TUI does not render is skipped, not returned.
		for evt := range ch {
			if msg := agentEventMsg(evt, session); msg != nil {
				return streamEventMsg{events: ch, session: session, msg: msg}
			}
		}
		return nil
	}
}

// streamEventMsg carries the channel it was read from, so Update drops a stopped turn's late read.
type streamEventMsg struct {
	events  <-chan any
	session string
	msg     tea.Msg
}

// drainEvents reads an abandoned turn channel to its end, since a full one stalls the session's feed.
func drainEvents(ch <-chan any) {
	go func() {
		for range ch {
		}
	}()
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

	if e, ok := evt.(AgentEvent); ok {
		switch e.GetType() {
		case "chunk":
			return agentStreamChunkMsg{Content: e.GetContent(), Session: session}
		case "reasoning":
			return agentReasoningMsg{Content: e.GetContent(), Session: session}
		case "notice":
			return agentNoticeMsg{Content: e.GetContent(), Session: session, Recorded: e.GetRecorded()}
		case "user_note":
			return agentUserNoteMsg{Content: e.GetContent(), NoteID: e.GetNoteID(), Session: session, Images: e.GetImages()}
		case "warning":
			return agentNoticeMsg{Content: e.GetContent(), Session: session, Warn: true, Recorded: e.GetRecorded()}
		case "retract":
			return agentRetractMsg{Session: session}
		case serverapi.EventPromptRead:
			return agentPromptReadMsg{Session: session}
		case serverapi.EventUsageLimitWait:
			return agentUsageLimitWaitMsg{Session: session, Waiting: e.GetContent() != ""}
		case "tool_start":
			return agentToolStartMsg{Name: e.GetName(), Args: e.GetArgs(), CallID: e.GetCallID(), StartLine: e.GetStartLine(), Session: session}
		case "tool_update":
			return agentToolUpdateMsg{Name: e.GetName(), CallID: e.GetCallID(), Args: e.GetArgs(), Session: session}
		case "decision":
			if d := e.GetDecision(); d != nil {
				return agentDecisionMsg{Decision: *d, Session: session}
			}
		case "images":
			return agentImagesMsg{Images: e.GetImages(), Session: session}
		case "tool_end":
			return agentToolEndMsg{Name: e.GetName(), CallID: e.GetCallID(), Result: e.GetResult(), IsError: e.GetIsError(), Session: session}
		case "done":
			return agentTurnDoneMsg{Content: e.GetContent(), Iterations: e.GetIters(), Session: session, TurnEnd: e.GetTurnEnd()}
		case "error":
			return agentErrorMsg{Err: fmt.Errorf("%s", e.GetContent()), Session: session, Interrupted: e.GetInterrupted(), TurnEnd: e.GetTurnEnd()}
		case "subagent_start":
			return SubagentEventMsg{Type: "subagent_start", ID: e.GetID(), Description: e.GetName(), Background: e.GetBackground(), Color: e.GetColor(), AgentType: e.GetAgentType(), Session: session, Chain: true}
		case "subagent_action":
			return SubagentEventMsg{Type: "subagent_action", ID: e.GetID(), Action: e.GetContent(), Session: session, Chain: true}
		case "subagent_end":
			return SubagentEventMsg{Type: "subagent_end", ID: e.GetID(), Summary: e.GetResult(), IsError: e.GetIsError(), Interrupted: e.GetInterrupted(), Session: session, Chain: true}
		case "subagent_user_note":
			return SubagentEventMsg{Type: "subagent_user_note", ID: e.GetID(), Action: e.GetContent(), NoteID: e.GetNoteID(), Session: session, Chain: true}
		case "subagent_decision":
			return SubagentEventMsg{Type: "subagent_decision", ID: e.GetID(), Decision: e.GetDecision(), Session: session, Chain: true}
		case "subagent_delivered":
			return SubagentEventMsg{Type: "subagent_delivered", ID: e.GetID(), Notice: e.GetNotice(), Session: session, Chain: true}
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
		return modelsLoadedMsg{Models: resp.Data, Issues: resp.ProviderIssues}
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
		return modelMetadataLoadedMsg{client: client, Models: resp.Data, Issues: resp.ProviderIssues}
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
