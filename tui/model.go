package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/ai/chats"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

type agentState int

const (
	stateReady agentState = iota
	stateStreaming
	stateToolExec
	stateModelSelect
	stateAllocationSelect
	stateLoadingAllocations
	stateLoadingModels
	stateAskUser
	stateConfirm
	stateSessionSelect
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

	// Slash command support
	HandleSlashCommand(ctx context.Context, name, args string) (string, error)
	// ResolveCustomCommand returns the resolved prompt for a user-defined slash
	// command, or ok=false if name is a built-in / unknown command.
	ResolveCustomCommand(name, args string) (string, bool)

	// ResumableSessions lists saved sessions for the resume picker.
	ResumableSessions() []SessionInfo
	// ResumeSession loads the given session into the agent (messages, model,
	// conversation id) so the conversation continues where it left off.
	ResumeSession(id string) error
	ConversationHistory() []HistoryItem
	// SearchFiles returns workspace files matching query for the @ file picker.
	SearchFiles(query string) []string

	// LoadInputHistory returns prompts previously submitted in this workspace.
	LoadInputHistory() []string
	// AppendInputHistory persists a submitted prompt for recall in later runs.
	AppendInputHistory(text string)
}

// HistoryItem is one renderable entry of the conversation, used when a resumed
// session is redrawn into the transcript.
type HistoryItem struct {
	Kind     string // "user", "assistant", "tool_call", "tool_result"
	Text     string
	ToolName string
	ToolArgs string
}

// SessionInfo describes a saved session for the resume picker.
type SessionInfo struct {
	Id       string
	Title    string // first user message preview
	Subtitle string // model · message count · timestamp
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

// Model is the BubbleTea model for the interactive coding agent.
type Model struct {
	composer
	client *parallelworks.Client

	ctx           context.Context    // base context for agent turns
	cancelTurn    context.CancelFunc // cancels the in-flight turn, if any
	resumePending bool               // render the agent's loaded history on first resize
	banner        string             // re-shown on /clear
	workspace     string             // workspace root, for resolving edited-file paths to line numbers

	state     agentState
	streamBuf string
	// turnTextCommitted: streamed text was already flushed at a tool boundary, so an empty final response isn't "(empty response from model)".
	turnTextCommitted bool

	turnStart time.Time // when the current turn began, for the activity indicator
	turnWord  string    // status word for the current turn, picked once at turn start

	currentTool     string
	currentToolArgs string

	spinner spinner.Model

	// Allocation selection state
	allocationList   []parallelworks.Allocation
	allocationCursor int

	// Session resume picker state
	sessionList   []SessionInfo
	sessionCursor int
	// pendingPrompt is set when the user tried to send a message that requires
	// an allocation; we run the picker first, then send this prompt.
	pendingPrompt string
	pendingImages []ImageAttachment

	// queued holds messages the user submitted while a turn was running. They
	// are sent one per turn, in order, as each turn completes.
	queued []string

	// Agent event channel for real-time streaming
	agentEvents <-chan any

	// AskUser / Confirm
	askQuestion    string
	askHeader      string
	askOptions     []AskOption
	askMultiSelect bool
	askCursor      int
	askSelected    map[int]bool
	askOther       bool // free-text entry chosen from the option list
	askChat        bool // "chat about this" chosen: free text goes back as discussion, not an answer
	askFeedback    bool // deny-feedback prompt: esc must answer (empty) — its channel reader cannot be interrupted
	askResponseCh  chan<- AskAnswer
	confirmCh      chan<- ConfirmResult
	confirmCursor  int // selected option in confirm menu

	width    int
	height   int
	quitting bool
	// exitArmed is set after a first ctrl+c on an empty idle prompt; the next
	// ctrl+c quits. Any other key, or a short timeout, disarms it.
	exitArmed  bool
	exitArmGen int
	// clearArmed is set after a first esc on a non-empty prompt; the next esc
	// clears the input. Any other key, or a short timeout, disarms it.
	clearArmed  bool
	clearArmGen int
}

// NewModel creates a new agent TUI model.
func NewModel(cfg Config) Model {
	DetectColorScheme()

	ta := newInputTextarea()

	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("12"))

	initialState := stateReady
	var sessions []SessionInfo
	if cfg.ResumePicker {
		ta.Blur()
		initialState = stateSessionSelect
		sessions = cfg.Agent.ResumableSessions()
	} else if cfg.Agent.Model() == "" {
		ta.Blur()
		initialState = stateLoadingModels
	}

	baseCtx := cfg.Ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}

	history := cfg.Agent.LoadInputHistory()
	if cfg.ResumeHistory {
		history = seedFromConversation(history, cfg.Agent.ConversationHistory())
	}

	m := Model{
		composer: composer{
			agent:        cfg.Agent,
			textarea:     ta,
			commands:     cfg.Commands,
			inputHistory: history,
			historyIdx:   len(history),
		},
		client:        cfg.Client,
		ctx:           baseCtx,
		resumePending: cfg.ResumeHistory,
		banner:        cfg.Banner,
		workspace:     cfg.Workspace,
		state:         initialState,
		sessionList:   sessions,
		spinner:       sp,
	}
	if cfg.ResumeHistory {
		m.seedImageCounter(cfg.Agent.ConversationHistory())
	}
	return m
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink}
	if m.agent.Model() == "" {
		cmds = append(cmds, m.spinner.Tick, fetchModelsCmd(m.ctx, m.client))
	}
	return tea.Batch(cmds...)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return m.handleKey(msg)

	case tea.PasteMsg:
		// v2 delivers bracketed paste as its own message; forward it or paste is dropped.
		if m.state != stateReady && (m.state != stateAskUser || !m.askOther) {
			return m, nil
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		if m.state == stateReady {
			m.refreshFileMatches()
		}
		return m, cmd

	case clipboardImageMsg:
		if m.state != stateReady && m.state != stateStreaming && m.state != stateToolExec {
			return m, nil
		}
		if notice := clipboardNotice(msg); notice != "" {
			return m, printMessage(dimStyle.Render(notice))
		}
		if msg.text != "" {
			m.textarea.InsertString(msg.text)
			m.noteBufferEdited()
			if m.state == stateReady {
				m.refreshFileMatches()
			}
			return m, nil
		}
		if err := m.attachImage(msg.data, msg.mime); err != nil {
			return m, printMessage(errorStyle.Render("Could not attach image: " + err.Error()))
		}
		if m.state == stateReady {
			m.refreshFileMatches()
		}
		return m, nil

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.textarea.SetWidth(max(m.lineW(), 12))
		// Render a resumed conversation once, after the width is known.
		if m.resumePending {
			m.resumePending = false
			if hist := m.renderHistory(m.agent.ConversationHistory()); hist != "" {
				return m, printMessage(hist)
			}
		}
		return m, nil

	case spinner.TickMsg:
		// Keep tick alive through confirm/ask modals so the spinner doesn't freeze mid-turn.
		if m.agentEvents != nil || m.state == stateLoadingAllocations || m.state == stateLoadingModels {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			return m, cmd
		}
		return m, nil

	case exitDisarmMsg:
		if m.exitArmed && msg.gen == m.exitArmGen {
			m.exitArmed = false
		}
		return m, nil

	case clearDisarmMsg:
		if m.clearArmed && msg.gen == m.clearArmGen {
			m.clearArmed = false
		}
		return m, nil

	case agentStartedMsg:
		m.agentEvents = msg.events
		m.state = stateStreaming
		m.turnStart = time.Now()
		m.turnWord = randomActivityWord()
		return m, tea.Batch(m.spinner.Tick, readNextAgentEvent(m.agentEvents))

	case agentStreamChunkMsg:
		// Ignore late events after an interrupt; rescheduling a read on nil blocks forever.
		if m.agentEvents == nil {
			return m, nil
		}
		m.streamBuf += msg.Content
		// An active interactive prompt owns the live region — overwriting its
		// state would erase the menu with the agent still waiting on an answer.
		if m.state == stateConfirm || m.state == stateAskUser {
			return m, readNextAgentEvent(m.agentEvents)
		}
		m.state = stateStreaming
		return m, readNextAgentEvent(m.agentEvents)

	case agentToolStartMsg:
		if m.agentEvents == nil {
			return m, nil
		}
		m.currentTool = msg.Name
		m.currentToolArgs = msg.Args
		header := "  " + toolDotStyle.Render("●") + " " + toolNameStyle.Render(msg.Name)
		if summary := summarizeToolArgs(msg.Args); summary != "" {
			header += toolArgsStyle.Render("(" + summary + ")")
		}
		// Flush streamed text before switching the live region to the tool spinner, or it vanishes until the turn completes.
		var cmds []tea.Cmd
		if strings.TrimSpace(m.streamBuf) != "" {
			rendered := RenderMarkdown(m.streamBuf, m.contentWidth())
			cmds = append(cmds, printMessage(aiPrefixStyle.Render(m.agent.Model())+"\n"+rendered))
			m.turnTextCommitted = true
		}
		m.streamBuf = ""
		cmds = append(cmds, printMessage(header))
		// Same guard as above: never clobber a pending confirm/ask prompt.
		if m.state != stateConfirm && m.state != stateAskUser {
			m.state = stateToolExec
		}
		return m, tea.Batch(tea.Sequence(cmds...), readNextAgentEvent(m.agentEvents))

	case agentToolEndMsg:
		if m.agentEvents == nil {
			return m, nil
		}
		summary := summarizeToolResult(msg.Result)
		gutter := "    " + toolGutterStyle.Render("⎿") + " "
		var line string
		if msg.IsError {
			line = gutter + errorStyle.Render(summary)
		} else {
			line = gutter + toolResultStyle.Render(summary)
			startLine := diffStartLine(m.workspace, msg.Name, m.currentToolArgs)
			if diff := renderEditDiff(msg.Name, m.currentToolArgs, m.lineW(), startLine); diff != "" {
				line += "\n" + diff
			}
		}
		return m, tea.Batch(tea.Println(line), readNextAgentEvent(m.agentEvents))

	case agentTurnDoneMsg:
		if m.agentEvents == nil {
			return m, nil
		}
		// Use streamed buffer if available, otherwise use event content.
		content := m.streamBuf
		if content == "" {
			content = msg.Content
		}
		m.streamBuf = ""
		m.currentTool = ""
		m.agentEvents = nil
		m.turnStart = time.Time{}
		m.releaseTurn()
		m.state = stateReady
		m.textarea.Focus()

		var cmds []tea.Cmd
		if content != "" {
			rendered := RenderMarkdown(content, m.contentWidth())
			cmds = append(cmds, printMessage(aiPrefixStyle.Render(m.agent.Model())+"\n"+rendered))
		} else if !m.turnTextCommitted {
			cmds = append(cmds, printMessage(dimStyle.Render("  (empty response from model)")))
		}
		m.turnTextCommitted = false
		usage := m.agent.UsageStatusLine()
		cmds = append(cmds, printMessage(dimStyle.Render(fmt.Sprintf("  [%s · %d iterations]", usage, msg.Iterations))))

		return m.drainQueue(cmds)

	case agentErrorMsg:
		// Ignore a stale error from a turn the user already interrupted, so the
		// cancel doesn't surface as a spurious "context canceled" error.
		if m.agentEvents == nil {
			return m, nil
		}
		m.streamBuf = ""
		m.agentEvents = nil
		m.turnStart = time.Time{}
		m.releaseTurn()
		m.state = stateReady
		m.textarea.Focus()
		// Don't auto-fire queued messages into a failing turn; drop them so the
		// user can react to the error first.
		var cmds []tea.Cmd
		cmds = append(cmds, printMessage(errorStyle.Render("Agent error: "+msg.Err.Error())))
		if len(m.queued) > 0 {
			m.queued = nil
			cmds = append(cmds, printMessage(dimStyle.Render("  (discarded queued messages)")))
		}
		return m, tea.Sequence(cmds...)

	case modelsLoadedMsg:
		m.modelListAll = msg.Models
		m.modelList = msg.Models
		m.modelFilter = ""
		m.modelCursor = 0
		m.state = stateModelSelect
		return m, nil

	case modelsErrMsg:
		m.state = stateReady
		m.textarea.Focus()
		return m, printMessage(errorStyle.Render("Error fetching models: " + msg.Err.Error()))

	case allocationsLoadedMsg:
		if len(msg.Allocations) == 0 {
			m.state = stateReady
			m.pendingPrompt = ""
			m.textarea.Focus()
			return m, printMessage(errorStyle.Render("No allocations available. Contact your org admin to get access to an allocation."))
		}
		m.allocationList = msg.Allocations
		m.allocationCursor = 0
		m.state = stateAllocationSelect
		return m, nil

	case allocationsErrMsg:
		m.state = stateReady
		m.pendingPrompt = ""
		m.textarea.Focus()
		return m, printMessage(errorStyle.Render("Error fetching allocations: " + msg.Err.Error()))

	case AskUserRequestMsg:
		// A question surfacing after the turn was interrupted has no turn to
		// answer it — dismiss immediately so nothing is left waiting.
		if m.agentEvents == nil {
			msg.Response <- AskAnswer{}
			return m, nil
		}
		m.resetAsk()
		m.state = stateAskUser
		m.askQuestion = msg.Question
		m.askHeader = msg.Header
		m.askOptions = msg.Options
		m.askMultiSelect = msg.MultiSelect
		m.askResponseCh = msg.Response
		m.askSelected = map[int]bool{}
		m.askOther = len(msg.Options) == 0 // no options → straight to free text
		if m.askOther {
			m.textarea.SetValue("")
			m.textarea.Placeholder = "Answer the question above..."
			m.textarea.Focus()
		} else {
			m.textarea.Blur()
		}
		return m, nil

	case ConfirmRequestMsg:
		// A prompt surfacing after the turn was interrupted has no menu to
		// answer it — deny immediately so nothing is left waiting.
		if m.agentEvents == nil {
			msg.Result <- ConfirmResult{Allowed: false}
			return m, nil
		}
		m.state = stateConfirm
		m.confirmCh = msg.Result
		m.confirmCursor = 0

		promptText := errorStyle.Render("Permission approval required") + "\n" +
			dimStyle.Render("  Tool          ") + "Bash\n" +
			dimStyle.Render("  Mode          ") + m.agent.PermissionModeString() + "\n" +
			dimStyle.Render("  Reason        ") + msg.Reason + "\n" +
			dimStyle.Render("  Command       ") + msg.Command
		return m, tea.Batch(printMessage(promptText), readNextAgentEvent(m.agentEvents))
	}

	return m, nil
}

func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	// Any key other than a follow-up ctrl+c cancels a pending exit confirmation.
	if msg.String() != "ctrl+c" {
		m.exitArmed = false
	}
	// Likewise, any key but a second esc cancels a pending clear confirmation.
	if msg.String() != "esc" {
		m.clearArmed = false
	}

	switch msg.String() {
	case "ctrl+c":
		// While a turn is running, ctrl+c stops it (matching the status bar).
		if m.state == stateStreaming || m.state == stateToolExec {
			cmd := m.interruptTurn()
			return m, cmd
		}
		// An open question or permission prompt belongs to a running turn too —
		// stop the turn, don't exit the whole session.
		if m.state == stateAskUser {
			return m.cancelAsk()
		}
		if m.state == stateConfirm {
			return m.cancelConfirm()
		}
		// A single ctrl+c shouldn't discard the session: at the idle prompt the
		// first press clears a non-empty input, and on an empty prompt it arms
		// exit so a deliberate second press is required to quit.
		if m.state == stateReady {
			if strings.TrimSpace(m.textarea.Value()) != "" {
				m.textarea.Reset()
				m.historyIdx = len(m.inputHistory)
				m.historyDraft = ""
				return m, nil
			}
			if !m.exitArmed {
				m.exitArmed = true
				m.exitArmGen++
				return m, disarmExitCmd(m.exitArmGen)
			}
		}
		m.releaseTurn()
		m.quitting = true
		return m, tea.Quit
	}

	if m.state == stateConfirm {
		switch msg.String() {
		case "up", "k":
			if m.confirmCursor > 0 {
				m.confirmCursor--
			}
			return m, nil
		case "down", "j":
			if m.confirmCursor < len(confirmOptions)-1 {
				m.confirmCursor++
			}
			return m, nil
		case "enter":
			switch m.confirmCursor {
			case 0: // Yes, allow this command
				if m.confirmCh != nil {
					m.confirmCh <- ConfirmResult{Allowed: true}
					m.confirmCh = nil
				}
				m.state = stateToolExec
				return m, printMessage(successStyle.Render("  Approved."))
			case 1: // Yes, allow all edits in this directory
				if m.confirmCh != nil {
					m.confirmCh <- ConfirmResult{Allowed: true, AllowDir: true}
					m.confirmCh = nil
				}
				m.state = stateToolExec
				return m, printMessage(successStyle.Render("  Approved (directory whitelisted for session)."))
			case 2: // No, deny
				if m.confirmCh != nil {
					m.confirmCh <- ConfirmResult{Allowed: false}
					m.confirmCh = nil
				}
				m.state = stateToolExec
				return m, printMessage(dimStyle.Render("  Denied."))
			case 3: // No, with feedback
				// askOther must be set or handleAskKey swallows keystrokes into the empty option list.
				confirmCh := m.confirmCh
				m.confirmCh = nil
				m.resetAsk()
				m.state = stateAskUser
				m.askQuestion = "Provide feedback for the agent:"
				m.askHeader = "Feedback"
				m.askMultiSelect = false
				m.askOther = true
				m.askFeedback = true
				feedbackCh := make(chan AskAnswer, 1)
				m.askResponseCh = feedbackCh
				m.textarea.SetValue("")
				m.textarea.Placeholder = "Type feedback for why this was denied..."
				m.textarea.Focus()
				// Relay the typed feedback to the waiting tool as a denial. The
				// goroutine captures only the channels, never the model value.
				go func() {
					feedback := <-feedbackCh
					if confirmCh != nil {
						confirmCh <- ConfirmResult{Allowed: false, DenyMessage: feedback.Text}
					}
				}()
				return m, printMessage(dimStyle.Render("  Denied. Type feedback:"))
			}
			return m, nil
		case "esc":
			// Esc = deny.
			if m.confirmCh != nil {
				m.confirmCh <- ConfirmResult{Allowed: false}
				m.confirmCh = nil
			}
			m.state = stateToolExec
			return m, printMessage(dimStyle.Render("  Denied."))
		}
		return m, nil
	}

	if m.state == stateModelSelect {
		return m.handleModelSelectKey(msg)
	}

	if m.state == stateAllocationSelect {
		return m.handleAllocationSelectKey(msg)
	}

	if m.state == stateSessionSelect {
		return m.handleSessionSelectKey(msg)
	}

	if m.state == stateAskUser {
		return m.handleAskKey(msg)
	}

	// Slash command palette navigation (ready state, typing a slash command).
	if m.paletteActive() {
		cmds := m.filteredCommands()
		switch msg.String() {
		case "up", "ctrl+p":
			if m.paletteCursor > 0 {
				m.paletteCursor--
			}
			return m, nil
		case "down", "ctrl+n":
			if m.paletteCursor < len(cmds)-1 {
				m.paletteCursor++
			}
			return m, nil
		case "tab":
			if m.paletteCursor < len(cmds) {
				m.textarea.SetValue("/" + cmds[m.paletteCursor].Name + " ")
				m.paletteCursor = 0
			}
			return m, nil
		case "enter":
			if m.paletteCursor < len(cmds) {
				m.textarea.SetValue("/" + cmds[m.paletteCursor].Name)
				m.paletteCursor = 0
			}
			// fall through to the main enter handler below
		}
	}

	// @ file picker navigation (ready state, typing a file reference).
	if m.filePickerActive() {
		switch msg.String() {
		case "up", "ctrl+p":
			if m.fileCursor > 0 {
				m.fileCursor--
			}
			return m, nil
		case "down", "ctrl+n":
			if m.fileCursor < len(m.fileMatches)-1 {
				m.fileCursor++
			}
			return m, nil
		case "tab", "enter":
			m.insertFileSelection()
			return m, nil
		}
	}

	switch msg.String() {
	case "esc":
		if m.showShortcuts {
			m.showShortcuts = false
			return m, nil
		}
		switch m.state {
		case stateReady:
			// First esc arms the clear and shows the hint; the second one clears
			// the input and exits history browsing so the recall cursor stays in sync.
			if strings.TrimSpace(m.textarea.Value()) != "" {
				if !m.clearArmed {
					m.clearArmed = true
					m.clearArmGen++
					return m, disarmClearCmd(m.clearArmGen)
				}
				m.textarea.Reset()
				m.historyIdx = len(m.inputHistory)
				m.historyDraft = ""
				m.clearArmed = false
			}
		case stateStreaming, stateToolExec:
			// Cancel the in-flight turn so the HTTP stream and any running tool
			// actually stop, preserving the partial response.
			cmd := m.interruptTurn()
			return m, cmd
		}
		return m, nil

	case "ctrl+d":
		if m.state != stateReady {
			return m, nil
		}
		// Ctrl+D is EOF on an empty prompt, else forward-delete — many Delete keys emit Ctrl+D.
		if m.textarea.Value() == "" {
			m.quitting = true
			return m, tea.Quit
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		m.refreshFileMatches()
		return m, cmd

	case "ctrl+l":
		// Conventional screen redraw — clears the view but keeps the conversation.
		return m, tea.ClearScreen

	case "ctrl+v":
		// Intercepts the textarea's text-paste binding to also handle images;
		// pasteImageCmd falls back to the text clipboard itself.
		switch m.state {
		case stateReady, stateStreaming, stateToolExec:
			return m, pasteImageCmd()
		}
		return m, nil

	case "shift+tab":
		// New mode applies to the next tool decision, not the in-flight tool.
		switch m.state {
		case stateReady, stateStreaming, stateToolExec:
			m.agent.CyclePermissionMode()
		}
		return m, nil

	case "?":
		// At an empty prompt ? opens the shortcuts grid; with text it's a literal
		// character, so fall through to the textarea.
		if m.state == stateReady && strings.TrimSpace(m.textarea.Value()) == "" {
			m.showShortcuts = !m.showShortcuts
			return m, nil
		}

	case "enter":
		text := strings.TrimSpace(m.textarea.Value())
		if text == "" {
			return m, nil
		}
		m.recordHistory(text)
		m.textarea.Reset()
		// While the agent is busy, Enter queues the message instead of dropping
		// it; queued messages are sent automatically as each turn completes.
		if m.state == stateStreaming || m.state == stateToolExec {
			m.queued = append(m.queued, text)
			return m, nil
		}
		if m.state != stateReady {
			return m, nil
		}
		return m.submitMessage(text)
	}

	// Typing flows to the input box when idle (where it also drives history
	// recall, the slash palette, and the @ file picker) or while a turn runs
	// (composing a queued message).
	switch m.state {
	case stateReady:
		// Any key that edits or navigates the input dismisses the shortcuts grid.
		m.showShortcuts = false
		// Up/Down recall history; fall through to the textarea mid-line so multi-line editing works.
		switch msg.String() {
		case "up":
			if m.historyPrev() {
				return m, nil
			}
		case "down":
			if m.historyNext() {
				return m, nil
			}
		}
		// Typing changes the palette filter; restart the selection at the top.
		m.paletteCursor = 0
		browsing := m.browsingHistory()
		before := ""
		if browsing {
			before = m.textarea.Value()
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		// Editing a recalled entry turns it into the live draft, re-enabling the palette.
		if browsing && m.textarea.Value() != before {
			m.historyIdx = len(m.inputHistory)
			m.historyDraft = ""
		}
		m.refreshFileMatches()
		return m, cmd
	case stateStreaming, stateToolExec:
		// Up on an empty input pulls the most recently queued message back into
		// the box to edit or drop it, the way Claude Code recalls a queued line.
		// Guard on empty input so it never clobbers a message being composed.
		if msg.String() == "up" && len(m.queued) > 0 && strings.TrimSpace(m.textarea.Value()) == "" {
			m.textarea.SetValue(m.queued[len(m.queued)-1])
			m.queued = m.queued[:len(m.queued)-1]
			return m, nil
		}
		// Mid-turn keystrokes compose a queued message. The palette and @ picker
		// only show when idle, so skip the file walk here.
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		return m, cmd
	}

	return m, nil
}

// appendHistory adds text unless it duplicates the last entry (bash ignoredups).
func appendHistory(hist []string, text string) []string {
	if n := len(hist); n > 0 && hist[n-1] == text {
		return hist
	}
	return append(hist, text)
}

// seedFromConversation appends a resumed conversation's user prompts, skipping any already in hist.
func seedFromConversation(hist []string, items []HistoryItem) []string {
	seen := make(map[string]bool, len(hist))
	for _, h := range hist {
		seen[h] = true
	}
	for _, it := range items {
		if it.Kind == "user" && !seen[it.Text] {
			seen[it.Text] = true
			hist = append(hist, it.Text)
		}
	}
	return hist
}

func (m Model) handleModelSelectKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	total := len(m.modelList)
	switch msg.String() {
	case "esc":
		if m.modelFilter != "" {
			// Clear filter first.
			m.modelFilter = ""
			m.filterModels()
			return m, nil
		}
		m.state = stateReady
		m.modelList = nil
		m.modelListAll = nil
		m.textarea.Focus()
		return m.drainQueue(nil)
	// Navigation uses arrows/pgup/pgdn/home/end only — j/k/g/G are deliberately
	// not bound here so those letters can be typed into the type-ahead filter.
	case "up":
		if m.modelCursor > 0 {
			m.modelCursor--
		}
		return m, nil
	case "down":
		if m.modelCursor < total-1 {
			m.modelCursor++
		}
		return m, nil
	case "pgup", "ctrl+u":
		m.modelCursor -= 10
		if m.modelCursor < 0 {
			m.modelCursor = 0
		}
		return m, nil
	case "pgdown", "ctrl+f":
		if total == 0 {
			return m, nil
		}
		m.modelCursor += 10
		if m.modelCursor >= total {
			m.modelCursor = total - 1
		}
		return m, nil
	case "home":
		m.modelCursor = 0
		return m, nil
	case "end":
		if total > 0 {
			m.modelCursor = total - 1
		}
		return m, nil
	case "enter":
		if len(m.modelList) > 0 {
			selected := m.modelList[m.modelCursor]
			m.agent.SetModel(selected.ID)
			m.agent.SaveModelPreference(selected.ID)
			m.modelList = nil
			m.modelListAll = nil
			m.modelFilter = ""

			if chats.IsOrgModel(selected.ID) && m.agent.Allocation() == "" {
				m.state = stateLoadingAllocations
				return m, tea.Batch(
					printMessage(dimStyle.Render("Model: "+selected.ID)),
					m.spinner.Tick,
					fetchAllocationsCmd(m.ctx, m.client),
				)
			}

			m.state = stateReady
			m.textarea.Focus()
			return m.drainQueue([]tea.Cmd{printMessage(dimStyle.Render("Model: " + selected.ID))})
		}
		return m, nil
	case "backspace":
		if len(m.modelFilter) > 0 {
			m.modelFilter = m.modelFilter[:len(m.modelFilter)-1]
			m.filterModels()
		}
		return m, nil
	}

	// Type-ahead filter: any printable character filters the list.
	if len(msg.String()) == 1 {
		ch := msg.String()[0]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '/' || ch == ':' || ch == '.' {
			m.modelFilter += string(ch)
			m.filterModels()
			return m, nil
		}
	}

	return m, nil
}

func (m Model) handleAllocationSelectKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.state = stateReady
		m.allocationList = nil
		// Give the deferred message back instead of dropping it: its echo is
		// already in the transcript and its images left the pending map.
		if m.pendingPrompt != "" {
			m.textarea.SetValue(m.pendingPrompt)
			m.restoreImages(m.pendingImages)
		}
		m.pendingPrompt = ""
		m.pendingImages = nil
		m.textarea.Focus()
		return m.drainQueue(nil)
	case "up", "k":
		if m.allocationCursor > 0 {
			m.allocationCursor--
		}
		return m, nil
	case "down", "j":
		if m.allocationCursor < len(m.allocationList)-1 {
			m.allocationCursor++
		}
		return m, nil
	case "enter":
		if len(m.allocationList) > 0 {
			selected := m.allocationList[m.allocationCursor]
			m.agent.SetAllocation(selected.Name)
			m.agent.SaveAllocationPreference(selected.Name)
			m.allocationList = nil

			// If a prompt was queued waiting for an allocation, send it now.
			if m.pendingPrompt != "" {
				prompt := m.pendingPrompt
				images := m.pendingImages
				m.pendingPrompt = ""
				m.pendingImages = nil
				m.state = stateStreaming
				m.streamBuf = ""
				m.textarea.Blur()
				turnCtx, cancel := context.WithCancel(m.ctx)
				m.cancelTurn = cancel
				return m, tea.Batch(
					printMessage(dimStyle.Render("Allocation: "+selected.Name)),
					m.spinner.Tick,
					runAgentTurn(m.agent, turnCtx, prompt, images),
				)
			}

			m.state = stateReady
			m.textarea.Focus()
			return m.drainQueue([]tea.Cmd{printMessage(dimStyle.Render("Allocation: " + selected.Name))})
		}
		return m, nil
	}
	return m, nil
}

// agentStartedMsg carries the event channel from the streaming agent turn.
type agentStartedMsg struct {
	events <-chan any
}

func runAgentTurn(agent AgentRunner, ctx context.Context, prompt string, images []ImageAttachment) tea.Cmd {
	return func() tea.Msg {
		events := agent.RunTurnStreaming(ctx, prompt, images...)
		return agentStartedMsg{events: events}
	}
}

// submitMessage routes one line of user input: slash commands run their
// action, everything else starts (or defers, via startTurn) an agent turn.
// text must already be trimmed and non-empty.
func (m Model) submitMessage(text string) (tea.Model, tea.Cmd) {
	m.lastSent = text
	if strings.HasPrefix(text, "/") {
		parts := strings.SplitN(text[1:], " ", 2)
		cmdName := parts[0]
		cmdArgs := ""
		if len(parts) > 1 {
			cmdArgs = strings.TrimSpace(parts[1])
		}

		// Special: /model opens model selector.
		if cmdName == "model" && cmdArgs == "" {
			m.textarea.Blur()
			m.state = stateLoadingModels
			return m, tea.Batch(m.spinner.Tick, fetchModelsCmd(m.ctx, m.client))
		}
		// Special: /allocation opens allocation selector.
		if cmdName == "allocation" && cmdArgs == "" {
			m.textarea.Blur()
			m.state = stateLoadingAllocations
			return m, tea.Batch(m.spinner.Tick, fetchAllocationsCmd(m.ctx, m.client))
		}
		// Special: /resume opens the session picker.
		if cmdName == "resume" {
			m.sessionList = m.agent.ResumableSessions()
			m.sessionCursor = 0
			m.textarea.Blur()
			m.state = stateSessionSelect
			return m, nil
		}

		// Custom (user-defined) command: resolve its template and run it as a
		// turn, echoing the invocation rather than the expanded prompt.
		if prompt, ok := m.agent.ResolveCustomCommand(cmdName, cmdArgs); ok {
			echo := slashCmdStyle.Render("/"+cmdName) + " " + dimStyle.Render(cmdArgs)
			return m.startTurn(echo, prompt, nil)
		}

		result, err := m.agent.HandleSlashCommand(m.ctx, cmdName, cmdArgs)
		if err != nil {
			return m, printMessage(errorStyle.Render("Error: " + err.Error()))
		}
		// /clear wipes the screen and re-shows the banner, like a fresh start.
		if cmdName == "clear" {
			m.resetImages()
			seq := []tea.Cmd{tea.ClearScreen}
			if m.banner != "" {
				seq = append(seq, tea.Println(m.banner))
			}
			seq = append(seq, printMessage(dimStyle.Render(result)))
			return m, tea.Sequence(seq...)
		}
		return m, printMessage(result)
	}

	images := m.takeImages(text)
	m.pruneImages(append(m.queued, m.textarea.Value())...)
	return m.startTurn(userPrefixStyle.Render("you")+"\n"+linkifyImagePlaceholders(text, images), text, images)
}

// drainQueue pops queued messages into fresh turns while the agent is idle.
// A queued slash command like /help completes synchronously without starting a
// turn (so no agentTurnDoneMsg fires to drain the rest); looping here keeps the
// queue moving until a message starts a turn or opens a picker, or it empties.
func (m Model) drainQueue(cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	var model tea.Model = m
	for {
		cur, ok := model.(Model)
		if !ok || cur.state != stateReady || len(cur.queued) == 0 {
			break
		}
		next := cur.queued[0]
		cur.queued = cur.queued[1:]
		var cmd tea.Cmd
		model, cmd = cur.submitMessage(next)
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if len(cmds) == 0 {
		return model, nil
	}
	return model, tea.Sequence(cmds...)
}

// startTurn prints echo, then either defers for an allocation pick (org models
// without an allocation) or starts a cancellable agent turn with prompt.
func (m Model) startTurn(echo, prompt string, images []ImageAttachment) (tea.Model, tea.Cmd) {
	if chats.IsOrgModel(m.agent.Model()) && m.agent.Allocation() == "" {
		m.pendingPrompt = prompt
		m.pendingImages = images
		m.textarea.Blur()
		m.state = stateLoadingAllocations
		return m, tea.Batch(printMessage(echo), m.spinner.Tick, fetchAllocationsCmd(m.ctx, m.client))
	}
	m.state = stateStreaming
	m.streamBuf = ""
	m.turnTextCommitted = false
	// The input box stays focused during the turn so the user can compose and
	// queue follow-up messages while the agent works.
	turnCtx, cancel := context.WithCancel(m.ctx)
	m.cancelTurn = cancel
	return m, tea.Batch(printMessage(echo), m.spinner.Tick, runAgentTurn(m.agent, turnCtx, prompt, images))
}

// releaseTurn cancels and clears the in-flight turn's context, freeing its
// resources. Safe to call when no turn is active.
func (m *Model) releaseTurn() {
	if m.cancelTurn != nil {
		m.cancelTurn()
		m.cancelTurn = nil
	}
}

// cancelConfirm denies the pending command and stops the turn.
func (m Model) cancelConfirm() (tea.Model, tea.Cmd) {
	if m.confirmCh != nil {
		m.confirmCh <- ConfirmResult{Allowed: false}
		m.confirmCh = nil
	}
	cmd := m.interruptTurn()
	return m, cmd
}

// interruptTurn cancels the in-flight turn; commits any streamed text to the transcript before clearing.
func (m *Model) interruptTurn() tea.Cmd {
	m.releaseTurn()
	var cmds []tea.Cmd
	if strings.TrimSpace(m.streamBuf) != "" {
		rendered := RenderMarkdown(m.streamBuf, m.contentWidth())
		cmds = append(cmds, printMessage(aiPrefixStyle.Render(m.agent.Model())+"\n"+rendered))
	}
	m.streamBuf = ""
	m.turnTextCommitted = false
	m.agentEvents = nil
	m.turnStart = time.Time{}
	m.state = stateReady
	m.textarea.Focus()
	// Stopping the turn drops anything queued behind it — the user is bailing
	// out, not lining up more work. With nothing queued, restore the interrupted
	// message for editing; restoring it over discarded queued text would revive
	// a stale prompt in place of the user's newest intent.
	if len(m.queued) > 0 {
		m.queued = nil
		cmds = append(cmds, printMessage(dimStyle.Render("  (interrupted — discarded queued messages)")))
	} else {
		m.restoreLastSent()
		cmds = append(cmds, printMessage(dimStyle.Render("  (interrupted)")))
	}
	return tea.Sequence(cmds...)
}

// printMessage commits one transcript message preceded by a blank line so
// consecutive messages render with a visible gap between them.
func printMessage(s string) tea.Cmd {
	return tea.Println("\n" + s)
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

func fetchAllocationsCmd(ctx context.Context, client *parallelworks.Client) tea.Cmd {
	return func() tea.Msg {
		resp, err := client.ListUserAllocations(ctx)
		if err != nil {
			return allocationsErrMsg{Err: err}
		}
		return allocationsLoadedMsg{Allocations: *resp}
	}
}

func (m Model) View() tea.View {
	if m.quitting {
		return tea.NewView("")
	}

	var b strings.Builder

	switch m.state {
	case stateStreaming:
		if m.streamBuf != "" {
			b.WriteString(aiPrefixStyle.Render(m.agent.Model()) + "\n")
			b.WriteString(ansi.Hardwrap(m.streamBuf, m.lineW(), false) + "\n")
		}
		b.WriteString(m.activityView() + "\n")
	case stateToolExec:
		b.WriteString(m.activityView() + "\n")
	case stateLoadingAllocations:
		b.WriteString(m.spinner.View() + " Fetching allocations...\n")
	case stateLoadingModels:
		b.WriteString(m.spinner.View() + " Fetching models...\n")
	}

	if m.state == stateModelSelect {
		total := len(m.modelList)
		header := boldStyle.Render("Select a model") +
			dimStyle.Render(fmt.Sprintf(" (%d/%d)", m.modelCursor+1, total))
		if m.modelFilter != "" {
			header += "  " + slashCmdStyle.Render("filter: "+m.modelFilter)
		}
		b.WriteString(header + "\n\n")

		// Show a windowed view centered on cursor.
		maxVisible := 20

		start := max(m.modelCursor-maxVisible/2, 0)
		end := start + maxVisible
		if end > total {
			end = total
			start = max(end-maxVisible, 0)
		}

		if start > 0 {
			b.WriteString(dimStyle.Render(fmt.Sprintf("  ↑ %d more above", start)) + "\n")
		}

		for i := start; i < end; i++ {
			model := m.modelList[i]
			cursor := "  "
			if i == m.modelCursor {
				cursor = "> "
			}
			name := model.ID
			if model.Name != nil && *model.Name != "" && *model.Name != model.ID {
				name = *model.Name + dimStyle.Render(" ("+model.ID+")")
			}
			if i == m.modelCursor {
				b.WriteString(boldStyle.Render(cursor+name) + "\n")
			} else {
				b.WriteString(cursor + name + "\n")
			}
		}

		if end < total {
			b.WriteString(dimStyle.Render(fmt.Sprintf("  ↓ %d more below", total-end)) + "\n")
		}
		b.WriteString("\n")
	}

	if m.state == stateAllocationSelect {
		b.WriteString(boldStyle.Render("Select an allocation") + "\n\n")
		for i, alloc := range m.allocationList {
			cursor := "  "
			if i == m.allocationCursor {
				cursor = "> "
			}
			usage := ""
			if alloc.Used != nil {
				usage = dimStyle.Render(fmt.Sprintf(" ($%.2f / $%.2f used)", *alloc.Used, alloc.Total))
			}
			name := alloc.Name + usage
			if i == m.allocationCursor {
				b.WriteString(boldStyle.Render(cursor+name) + "\n")
			} else {
				b.WriteString(cursor + name + "\n")
			}
		}
		b.WriteString("\n")
	}

	if m.state == stateSessionSelect {
		b.WriteString(m.sessionPickerView())
	}

	switch m.state {
	case stateReady, stateStreaming, stateToolExec:
		if m.paletteActive() {
			b.WriteString(m.paletteView())
		} else if m.filePickerActive() {
			b.WriteString(m.filePickerView())
		}
		b.WriteString(m.queuedView())
		if m.clearArmed {
			b.WriteString(escAgainHintView(m.lineW()) + "\n")
		}
		b.WriteString(m.inputView() + "\n")
	case stateAskUser:
		b.WriteString(m.askModalView())
	case stateModelSelect:
		b.WriteString(dimStyle.Render("  type to filter · ↑/↓ navigate · enter select · esc cancel") + "\n")
	case stateAllocationSelect:
		b.WriteString(dimStyle.Render("  ↑/↓ navigate · enter select · esc cancel") + "\n")
	case stateSessionSelect:
		b.WriteString(dimStyle.Render("  ↑/↓ navigate · enter resume · esc cancel") + "\n")
	case stateConfirm:
		for i, opt := range confirmOptions {
			if i == m.confirmCursor {
				b.WriteString(boldStyle.Render("> "+opt) + "\n")
			} else {
				b.WriteString(dimStyle.Render("  "+opt) + "\n")
			}
		}
	}

	if m.state == stateReady && m.showShortcuts {
		b.WriteString("\n" + shortcutsGrid(inlineShortcuts, m.lineW()))
	} else {
		// Permission indicator — below the message box.
		if m.state == stateReady || m.state == stateStreaming || m.state == stateToolExec {
			b.WriteString(m.renderPermissionLine() + "\n")
		}
		b.WriteString(m.renderStatusBar())
	}

	// Truncate live-region lines to just under the terminal width; overflow wraps and miscounts rows, leaving ghost frames on resize.
	w := m.lineW()
	lines := strings.Split(b.String(), "\n")
	for i, ln := range lines {
		lines[i] = ansi.Truncate(ln, w, "")
	}
	return tea.NewView(strings.Join(lines, "\n"))
}

// lineW is the maximum width a live-region line may occupy without wrapping.
func (m Model) lineW() int {
	if m.width < 2 {
		return 1
	}
	return m.width - 1
}

// clearHint is shown right-aligned above the input while a clear is armed.
const clearHint = "Esc again to clear"

// escAgainHintView right-aligns the clear confirmation hint to the input width,
// shared by both renderers.
func escAgainHintView(width int) string {
	pad := max(width-lipgloss.Width(clearHint), 0)
	return strings.Repeat(" ", pad) + dimStyle.Render(clearHint)
}

func (m Model) queuedView() string {
	if len(m.queued) == 0 {
		return ""
	}
	var b strings.Builder
	for _, q := range m.queued {
		preview := strings.ReplaceAll(q, "\n", " ")
		b.WriteString(dimStyle.Render("  ↳ "+preview) + "\n")
	}
	return b.String()
}

func (m Model) inputView() string {
	return m.inputBoxView(m.lineW())
}

func (m Model) renderPermissionLine() string {
	perm := m.agent.PermissionModeString()
	var indicator string
	var style lipgloss.Style

	switch perm {
	case "read-only":
		indicator = "⏵ read-only"
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("4")) // blue
	case "accept-edits":
		indicator = "⏵⏵ accept edits on"
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("2")) // green
	case "bypass-permissions":
		indicator = "⏵⏵⏵ bypass permissions"
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("1")) // red
	case "plan":
		indicator = "⏸ plan mode"
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("3")) // yellow
	default:
		indicator = perm
		style = dimStyle
	}

	return "  " + style.Render(indicator) + dimStyle.Render(" (shift+tab to cycle)")
}

func (m Model) renderStatusBar() string {
	model := m.agent.Model()
	allocation := m.agent.Allocation()
	usage := m.agent.UsageStatusLine()

	rightParts := []string{}
	if usage != "0 tokens" {
		rightParts = append(rightParts, usage)
	}
	if allocation != "" {
		rightParts = append(rightParts, "alloc: "+allocation)
	}
	if model != "" {
		rightParts = append(rightParts, model)
	}
	right := strings.Join(rightParts, "  ")

	var left string
	switch m.state {
	case stateReady:
		if m.exitArmed {
			left = "press ctrl+c again to exit"
		} else if strings.TrimSpace(m.textarea.Value()) == "" {
			left = shortcutHint
		}
	case stateStreaming, stateToolExec:
		if n := len(m.queued); n > 0 {
			left = fmt.Sprintf("ctrl+c: stop · %d queued · ↑: edit", n)
		} else {
			left = "ctrl+c: stop · enter: queue a message"
		}
	case stateModelSelect:
		left = "type to filter · ↑/↓ pgup/pgdn · enter · esc"
	case stateAllocationSelect:
		left = "↑/↓ navigate · enter select · esc cancel"
	case stateSessionSelect:
		left = "↑/↓ navigate · enter resume · esc cancel"
	case stateLoadingAllocations:
		left = "fetching allocations..."
	case stateLoadingModels:
		left = "fetching models..."
	case stateAskUser:
		switch {
		case m.askFeedback:
			left = "enter: submit · esc: deny without feedback"
		case m.askOther && len(m.askOptions) > 0:
			left = "enter: submit · esc: back"
		case m.askOther:
			left = "enter: submit · esc: interrupt"
		case m.askMultiSelect:
			left = "↑/↓ move · space toggle · enter confirm · esc interrupt"
		default:
			left = "↑/↓ move · enter select · esc interrupt"
		}
	case stateConfirm:
		left = "↑/↓: navigate · enter: select · esc: deny"
	}

	gap := max(m.lineW()-lipgloss.Width(left)-lipgloss.Width(right), 2)
	return statusBarStyle.Render(left + strings.Repeat(" ", gap) + right)
}

// activityView is the animated "it's working" line shown during a turn.
func (m Model) activityView() string {
	in, out := m.agent.UsageTokens()
	return renderActivity(m.spinner.View(), m.turnStart, m.turnWord, in, out, len(m.queued))
}

func (m Model) contentWidth() int {
	if m.width <= 0 {
		return 76 // width not yet known (before the first WindowSizeMsg)
	}
	w := max(m.width-4, 20)
	return w
}
