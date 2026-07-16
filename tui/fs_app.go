package tui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/ai/chats"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// FSModel is the full-screen (alt-screen) renderer for pw code. It owns a
// scrollable transcript rather than committing to native terminal scrollback.
type FSModel struct {
	composer
	client *parallelworks.Client

	ctx        context.Context
	cancelTurn context.CancelFunc
	banner     string
	workspace  string

	shellCancel  context.CancelFunc // cancels the in-flight `!` shell command, if any
	shellCommand string             // the `!` command currently running, for the activity line
	shellGen     int                // increments per `!` command so a late result from an interrupted one is ignored

	state agentState

	// Transcript items are pointers so streamed text, tool results, and collapse
	// state can be mutated in place and re-rendered.
	items     []transcriptItem
	streaming *assistantItem
	lastTool  *toolItem
	follow    bool
	mdDirty   bool
	tickArmed bool

	turnStart         time.Time // when the current turn began, for the activity indicator
	turnWord          string    // status word for the current turn, picked once at turn start
	turnProducedText  bool      // any assistant text committed this turn (else show an empty-response notice)
	repaintedThisTurn bool      // whether this turn already forced a stray-write repaint

	vp      viewport.Model
	spinner spinner.Model

	width  int
	height int

	agentEvents <-chan any

	allocationListAll []parallelworks.Allocation
	allocationList    []parallelworks.Allocation
	allocationPicker  picker
	allocationFilter  string

	sessionListAll []SessionInfo
	sessionList    []SessionInfo
	sessionPicker  picker
	sessionFilter  string

	mcp mcpBrowser
	// mcpPromptGen invalidates a cancelled prompt fetch's late result
	mcpPromptGen int

	pendingPrompt string
	pendingImages []ImageAttachment
	queued        []string

	askQuestion    string
	askHeader      string
	askOptions     []AskOption
	askMultiSelect bool
	askPicker      picker
	askSelected    map[int]bool
	askOther       bool
	askChat        bool
	askFeedback    bool
	askResponseCh  chan<- AskAnswer
	confirmCh      chan<- ConfirmResult
	confirmPicker  picker
	confirmCommand string
	confirmReason  string

	searching     bool
	searchQuery   string
	searchMatches []int      // content line indices containing the query (for jump nav)
	searchRanges  [][][2]int // per-line display-column match ranges (for highlighting)
	searchIdx     int

	// mouse text selection
	mouseOn   bool
	selecting bool
	selShown  bool // a selection is rendered (during a drag, or until the next click)
	selInput  bool // the active selection is in the input box, not the transcript
	selAnchor cell
	selCursor cell
	selText   string // text captured at selection time; a mismatch means the rows shifted
	copyNote  string
	// input box screen bounds (refreshed by relayout) that map a footer drag onto the
	// typed text: inputBoxTop is its top rule's screen row (-1 when not drawn),
	// inputBoxLines the visible textarea row count.
	inputBoxTop   int
	inputBoxLines int
	baseLines     []string     // rendered transcript lines before search/selection overlays
	plainLines    []string     // ANSI-stripped visible (truncated) lines, for search/link mapping
	plainFull     []string     // ANSI-stripped untruncated lines, for selection copy
	lineLinks     [][]linkSpan // per-line OSC 8 hyperlink column spans
	lineOwner     []int        // per content line → items index (-1 for blank separators)

	footerCache string // footer rendered once by relayout, reused by View
	reflowGen   int    // guards debounced resize reflows against stale timers

	quitting    bool
	exitArmed   bool
	exitArmGen  int
	clearArmed  bool
	clearArmGen int
}

// NewFullscreenModel creates the full-screen agent TUI model.
func NewFullscreenModel(cfg Config) FSModel {
	DetectColorScheme()

	ta := newInputTextarea()

	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("12"))

	vp := viewport.New()

	baseCtx := cfg.Ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}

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

	history := cfg.Agent.LoadInputHistory()
	if cfg.ResumeHistory {
		history = seedFromConversation(history, cfg.Agent.ConversationHistory())
	}

	m := FSModel{
		composer: composer{
			agent:        cfg.Agent,
			textarea:     ta,
			commands:     cfg.Commands,
			inputHistory: history,
			historyIdx:   len(history),
			reduceMotion: cfg.Agent.ReduceMotionEnabled(),
		},
		client:    cfg.Client,
		ctx:       baseCtx,
		banner:    cfg.Banner,
		workspace: cfg.Workspace,
		state:     initialState,
		spinner:   sp,
		vp:        vp,
		follow:    cfg.Agent.AutoScrollEnabled(),
		mouseOn:   !mouseDisabled(),
	}
	m.setSessions(sessions)
	if cfg.Banner != "" {
		m.items = append(m.items, &bannerItem{text: cfg.Banner})
	}
	if cfg.ResumeHistory {
		m.seedHistory(cfg.Agent.ConversationHistory())
		m.seedImageCounter(cfg.Agent.ConversationHistory())
	}
	return m
}

func (m FSModel) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink}
	if m.agent.Model() == "" && !m.startingInPicker() {
		cmds = append(cmds, m.spinner.Tick, fetchModelsCmd(m.ctx, m.client))
	} else if m.agent.Model() != "" {
		cmds = append(cmds, fetchModelMetadataCmd(m.ctx, m.client))
	}
	return tea.Batch(cmds...)
}

func (m FSModel) startingInPicker() bool {
	return m.state == stateSessionSelect
}

// Update dispatches to update and then relayouts so the viewport height tracks
// the current footer (input box, pickers, status line).
func (m FSModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	fm, ok := next.(FSModel)
	if !ok {
		return next, cmd
	}
	// A picker or a non-AllMotion state never delivers the button-release that ends
	// a transcript drag, so drop an in-progress one on entry — otherwise the next
	// hover after returning to ready extends a phantom selection.
	if isPickerState(fm.state) || fm.mouseMode() != tea.MouseModeAllMotion {
		fm.selecting = false
		fm.selShown = false
	}
	// Pure hover motion (no drag in progress) can't change the transcript layout
	// and fires continuously under MouseModeAllMotion, so skip the relayout for
	// it — except in a picker, where hover moves the highlighted row and the
	// footer must re-render to show it.
	if _, isMotion := msg.(tea.MouseMotionMsg); isMotion && !fm.selecting && !isPickerState(fm.state) {
		return fm, cmd
	}
	fm.relayout()
	return fm, cmd
}

func (m FSModel) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return m.handleKey(msg)

	case tea.PasteMsg:
		if path, ok := imagePasteMarkerPath(msg.Content); ok {
			switch m.state {
			case stateReady, stateStreaming, stateToolExec:
				if err := m.attachImageFile(path); err != nil {
					m.addNotice("Could not attach image: "+err.Error(), errorStyle)
					m.rebuild()
					return m, nil
				}
				_ = os.Remove(path)
				if m.state == stateReady {
					m.refreshFileMatches()
				}
			}
			return m, nil
		}
		if m.state != stateReady && (m.state != stateAskUser || !m.askOther) {
			return m, nil
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		if m.state == stateReady {
			m.refreshFileMatches()
			if nm, c := m.maybeStartAuthPromptFromInput(); c != nil {
				return nm, c
			}
		}
		return m, cmd

	case clipboardImageMsg:
		if m.state != stateReady && m.state != stateStreaming && m.state != stateToolExec {
			return m, nil
		}
		if notice := clipboardNotice(msg); notice != "" {
			m.addNotice(notice, dimStyle)
			m.rebuild()
			return m, nil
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
			m.addNotice("Could not attach image: "+err.Error(), errorStyle)
			m.rebuild()
			return m, nil
		}
		if m.state == stateReady {
			m.refreshFileMatches()
		}
		return m, nil

	case tea.WindowSizeMsg:
		first := m.width == 0
		m.width = msg.Width
		m.height = msg.Height
		m.textarea.SetWidth(max(m.width, 12))
		// Rewrapping at a new width shifts every line, invalidating a selection's
		// stored rows.
		m.clearSelection()
		// Reflow immediately on the first size (so resumed content wraps right
		// away), but debounce subsequent resizes so a drag doesn't re-run glamour
		// on every intermediate width.
		if first {
			m.reflowMarkdown()
		}
		m.rebuild()
		m.reflowGen++
		gen := m.reflowGen
		return m, tea.Tick(reflowDebounce, func(time.Time) tea.Msg { return fsReflowMsg{gen: gen} })

	case fsReflowMsg:
		if msg.gen == m.reflowGen {
			m.reflowMarkdown()
			m.rebuild()
		}
		return m, nil

	case tea.MouseWheelMsg, tea.MouseClickMsg, tea.MouseMotionMsg, tea.MouseReleaseMsg:
		return m.handleMouse(msg)

	case spinner.TickMsg:
		if m.agentEvents != nil || m.state == stateShellExec || m.state == stateLoadingAllocations || m.state == stateLoadingModels || m.state == stateLoadingPrompt {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			return m, cmd
		}
		return m, nil

	case fsBatchTickMsg:
		m.tickArmed = false
		if m.mdDirty {
			m.mdDirty = false
			m.refreshStreaming()
			m.rebuild()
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
		// If the turn was interrupted before this late start arrived, cancelTurn
		// is already cleared; ignore it so the UI doesn't re-enter streaming.
		if m.cancelTurn == nil {
			return m, nil
		}
		m.agentEvents = msg.events
		m.state = stateStreaming
		m.turnStart = time.Now()
		m.turnWord = randomActivityWord()
		m.turnProducedText = false
		m.repaintedThisTurn = false
		return m, tea.Batch(m.spinner.Tick, readNextAgentEvent(m.agentEvents))

	case agentStreamChunkMsg:
		if m.agentEvents == nil {
			return m, nil
		}
		m.appendStream(msg.Content)
		if m.state != stateConfirm && m.state != stateAskUser {
			m.state = stateStreaming
		}
		return m, tea.Batch(m.armTick(), readNextAgentEvent(m.agentEvents))

	case agentToolStartMsg:
		if m.agentEvents == nil {
			return m, nil
		}
		m.finalizeStreaming()
		if hiddenTranscriptTool(msg.Name) {
			// Clear lastTool so the matching tool_end can't finalize a prior tool's item.
			m.lastTool = nil
			m.rebuild()
			return m, readNextAgentEvent(m.agentEvents)
		}
		t := &toolItem{name: msg.Name, args: msg.Args}
		t.collapsed = t.collapsible(m.contentWidth())
		m.items = append(m.items, t)
		m.lastTool = t
		if m.state != stateConfirm && m.state != stateAskUser {
			m.state = stateToolExec
		}
		m.rebuild()
		return m, readNextAgentEvent(m.agentEvents)

	case agentToolEndMsg:
		if m.agentEvents == nil {
			return m, nil
		}
		if m.lastTool != nil {
			m.lastTool.result = msg.Result
			m.lastTool.isError = msg.IsError
			m.lastTool.done = true
			m.lastTool.startLine = diffStartLine(m.workspace, m.lastTool.name, m.lastTool.args)
			m.lastTool.collapsed = m.lastTool.collapsible(m.contentWidth())
		}
		m.rebuild()
		return m, tea.Batch(m.repaintStrayWrites(), readNextAgentEvent(m.agentEvents))

	case agentTurnDoneMsg:
		if m.agentEvents == nil {
			return m, nil
		}
		if m.streaming != nil && strings.TrimSpace(m.streaming.raw) == "" && msg.Content != "" {
			m.streaming.raw = msg.Content
		}
		m.finalizeStreaming()
		m.currentToolReset()
		m.agentEvents = nil
		m.turnStart = time.Time{}
		m.releaseTurn()
		m.state = stateReady
		m.textarea.Focus()
		if !m.turnProducedText {
			m.addNotice("  (empty response from model)", dimStyle)
		}
		m.addNotice(fmt.Sprintf("  [%s · %d iterations]", m.agent.UsageStatusLine(), msg.Iterations), dimStyle)
		m.rebuild()
		return m.drainQueue(nil)

	case shellResultMsg:
		// Drop a result from an interrupted command: state has left stateShellExec,
		// or a newer command (higher gen) has since started.
		if m.state != stateShellExec || msg.gen != m.shellGen {
			return m, nil
		}
		m.releaseShell()
		m.state = stateReady
		m.textarea.Focus()
		if out := strings.TrimRight(msg.output, "\n"); out != "" {
			m.items = append(m.items, &shellOutputItem{output: out})
		}
		m.follow = true
		m.rebuild()
		model, cmd := m.drainQueue(nil)
		return model, tea.Batch(clearStrayWrites(), cmd)

	case authResultMsg:
		m.state = stateReady
		m.textarea.Focus()
		if msg.err != nil {
			m.addNotice("Re-authentication failed: "+msg.err.Error(), errorStyle)
		} else if msg.result == "Re-authentication cancelled." {
			m.addNotice(msg.result, dimStyle)
		} else {
			m.addNotice(msg.result, successStyle)
			m.client = m.agent.CurrentClient()
			m.modelsCache = nil
		}
		m.follow = true
		m.rebuild()
		return m, nil

	case agentErrorMsg:
		if m.agentEvents == nil {
			return m, nil
		}
		m.finalizeStreaming()
		m.agentEvents = nil
		m.turnStart = time.Time{}
		m.releaseTurn()
		m.state = stateReady
		m.textarea.Focus()
		m.addNotice("Agent error: "+msg.Err.Error(), errorStyle)
		if len(m.queued) > 0 {
			m.queued = nil
			m.addNotice("  (discarded queued messages)", dimStyle)
		}
		m.rebuild()
		return m, nil

	case modelsLoadedMsg:
		m.agent.SetModelCatalog(msg.Models)
		m.modelListAll = sortModelsByProvider(msg.Models)
		m.modelsCache = msg.Models
		m.modelPicker = picker{}
		m.filterModels()
		// Cancel any in-progress transcript drag so it doesn't linger behind the picker.
		if m.selecting {
			m.selecting = false
			m.selShown = false
			m.applyOverlays()
		}
		m.searchFocused = false
		m.state = stateModelSelect
		return m, nil

	case modelMetadataLoadedMsg:
		m.agent.SetModelCatalog(msg.Models)
		return m, nil

	case modelsErrMsg:
		m.state = stateReady
		m.textarea.Focus()
		m.addNotice("Error fetching models: "+msg.Err.Error(), errorStyle)
		m.rebuild()
		return m, nil

	case allocationsLoadedMsg:
		if len(msg.Allocations) == 0 {
			m.state = stateReady
			m.pendingPrompt = ""
			m.textarea.Focus()
			m.addNotice("No allocations available. Contact your org admin to get access to an allocation.", errorStyle)
			m.rebuild()
			return m, nil
		}
		m.allocationListAll = msg.Allocations
		m.allocationPicker = picker{}
		m.allocationFilter = ""
		m.filterAllocations()
		m.searchFocused = false
		m.state = stateAllocationSelect
		return m, nil

	case allocationsErrMsg:
		m.state = stateReady
		m.pendingPrompt = ""
		m.textarea.Focus()
		m.addNotice("Error fetching allocations: "+msg.Err.Error(), errorStyle)
		m.rebuild()
		return m, nil

	case MCPStatusMsg:
		m.commands = mergeMCPPromptCommands(m.commands, m.agent.MCPPromptCommands())
		m.addNotice(mcpStatusNotice(msg), lipgloss.NewStyle())
		m.rebuild()
		return m, nil

	case mcpRefreshMsg:
		m.commands = mergeMCPPromptCommands(m.commands, m.agent.MCPPromptCommands())
		if m.state == stateMCPSelect {
			m.mcp.refresh(m.agent)
		}
		return m, nil

	case mcpPromptResultMsg:
		if m.state != stateLoadingPrompt || msg.gen != m.mcpPromptGen {
			return m, nil // cancelled or superseded; drop the stale result
		}
		if msg.err != nil {
			m.state = stateReady
			m.textarea.Focus()
			m.addNotice("Error: "+msg.err.Error(), errorStyle)
			m.rebuild()
			return m, nil
		}
		return m.startTurn(msg.echo, msg.prompt, nil)

	case AskUserRequestMsg:
		// A question surfacing after the turn was interrupted has no turn to
		// answer it — dismiss immediately so nothing is left waiting.
		if m.agentEvents == nil {
			msg.Response <- AskAnswer{}
			return m, nil
		}
		// The prompt owns the keyboard now; a transcript search left open during
		// the turn would silently swallow its keys.
		m.closeSearch()
		m.resetAsk()
		m.state = stateAskUser
		m.askQuestion = msg.Question
		m.askHeader = msg.Header
		m.askOptions = msg.Options
		m.askMultiSelect = msg.MultiSelect
		m.askResponseCh = msg.Response
		m.askSelected = map[int]bool{}
		m.askPicker.setRows(len(msg.Options)+2, func(int) string { return "" })
		m.askOther = len(msg.Options) == 0
		if m.askOther {
			m.textarea.SetValue("")
			m.textarea.Placeholder = "Answer the question above..."
			m.textarea.Focus()
		} else {
			m.textarea.Blur()
		}
		return m, nil

	case ConfirmRequestMsg:
		if m.agentEvents == nil {
			msg.Result <- ConfirmResult{Allowed: false}
			return m, nil
		}
		m.closeSearch()
		m.state = stateConfirm
		m.confirmCh = msg.Result
		m.confirmPicker = picker{}
		m.confirmPicker.setRows(len(confirmOptions), func(int) string { return "" })
		m.confirmCommand = msg.Command
		m.confirmReason = msg.Reason
		m.rebuild()
		return m, readNextAgentEvent(m.agentEvents)
	}

	return m, nil
}

// filterAllocations narrows allocationListAll by a case-insensitive substring on
// the allocation name and rebuilds the picker rows.
func (m *FSModel) filterAllocations() {
	if m.allocationFilter == "" {
		m.allocationList = m.allocationListAll
	} else {
		lower := strings.ToLower(m.allocationFilter)
		filtered := make([]parallelworks.Allocation, 0, len(m.allocationListAll))
		for _, a := range m.allocationListAll {
			if strings.Contains(strings.ToLower(a.Name), lower) {
				filtered = append(filtered, a)
			}
		}
		m.allocationList = filtered
	}
	m.allocationPicker.setRows(len(m.allocationList), func(int) string { return "" })
}

// setSessions seeds the resume picker's full list and builds its rows.
func (m *FSModel) setSessions(sessions []SessionInfo) {
	m.sessionListAll = sessions
	m.sessionPicker = picker{}
	m.sessionFilter = ""
	m.filterSessions()
}

// filterSessions narrows sessionListAll by a case-insensitive substring on the
// title or subtitle and rebuilds the picker rows.
func (m *FSModel) filterSessions() {
	if m.sessionFilter == "" {
		m.sessionList = m.sessionListAll
	} else {
		lower := strings.ToLower(m.sessionFilter)
		filtered := make([]SessionInfo, 0, len(m.sessionListAll))
		for _, s := range m.sessionListAll {
			if strings.Contains(strings.ToLower(s.Title), lower) || strings.Contains(strings.ToLower(s.Subtitle), lower) {
				filtered = append(filtered, s)
			}
		}
		m.sessionList = filtered
	}
	m.sessionPicker.setRows(len(m.sessionList), func(int) string { return "" })
}

// clearSelection drops any active mouse selection; the transcript changed, so a
// selection anchored to old line indices would highlight the wrong text.
func (m *FSModel) clearSelection() {
	m.selecting = false
	m.selShown = false
	m.selInput = false
}

func (m *FSModel) appendStream(chunk string) {
	if m.streaming == nil {
		m.streaming = &assistantItem{model: m.agent.Model(), streaming: true}
		m.items = append(m.items, m.streaming)
	}
	m.streaming.raw += chunk
	m.mdDirty = true
}

// renderAssistant (re)renders an assistant message's markdown at width w. While
// streaming, a code fence left open mid-stream is shown as dim preformatted text
// to avoid flicker; the final render does the proper highlight.
func renderAssistant(a *assistantItem, w int) {
	if a.raw == "" {
		a.rendered = ""
		return
	}
	if a.streaming && strings.Count(a.raw, "```")%2 == 1 {
		a.rendered = dimStyle.Render(a.raw)
		return
	}
	a.rendered = RenderMarkdown(a.raw, w)
}

// refreshStreaming re-renders only the in-flight assistant message.
func (m *FSModel) refreshStreaming() {
	if m.streaming != nil {
		renderAssistant(m.streaming, m.contentWidth())
	}
}

func (m *FSModel) finalizeStreaming() {
	if m.streaming == nil {
		return
	}
	if strings.TrimSpace(m.streaming.raw) == "" {
		// Drop an empty streaming placeholder so it leaves no blank block.
		m.items = m.dropItem(m.streaming)
		m.streaming = nil
		return
	}
	m.streaming.streaming = false
	renderAssistant(m.streaming, m.contentWidth())
	m.turnProducedText = true
	m.streaming = nil
}

// reflowMarkdown re-renders every assistant message at the current width, so a
// resize — or the first size after a resumed session was seeded at the fallback
// width — rewraps the transcript to fill the window.
func (m *FSModel) reflowMarkdown() {
	w := m.contentWidth()
	for _, it := range m.items {
		if a, ok := it.(*assistantItem); ok {
			renderAssistant(a, w)
		}
	}
}

func (m *FSModel) dropItem(target transcriptItem) []transcriptItem {
	out := m.items[:0:0]
	for _, it := range m.items {
		if it != target {
			out = append(out, it)
		}
	}
	return out
}

// clearStrayWrites forces a full-screen repaint. A subprocess may write straight
// to the terminal (e.g. macOS malloc diagnostics under MallocStackLogging), and
// Bubble Tea's diff renderer leaves such writes until a repaint (like a resize).
func clearStrayWrites() tea.Cmd { return tea.ClearScreen }

// repaintStrayWrites gates clearStrayWrites to once per turn, so a turn with
// several tool results repaints only once.
func (m *FSModel) repaintStrayWrites() tea.Cmd {
	if m.repaintedThisTurn {
		return nil
	}
	m.repaintedThisTurn = true
	return clearStrayWrites()
}

func (m *FSModel) currentToolReset() { m.lastTool = nil }

func (m *FSModel) addNotice(text string, style lipgloss.Style) {
	m.items = append(m.items, &noticeItem{text: text, style: style})
}

// armTick schedules a markdown batch tick if one isn't already pending.
func (m *FSModel) armTick() tea.Cmd {
	if m.tickArmed {
		return nil
	}
	m.tickArmed = true
	return tea.Tick(30*time.Millisecond, func(time.Time) tea.Msg { return fsBatchTickMsg{} })
}

// rebuild re-renders every transcript item into the viewport content, keeping
// the view pinned to the bottom when following the tail.
func (m *FSModel) rebuild() {
	w := m.contentWidth()
	var lines []string
	var owners []int
	for i, it := range m.items {
		if i > 0 {
			lines = append(lines, "")
			owners = append(owners, -1)
		}
		rendered := it.render(w)
		lines = append(lines, rendered...)
		for range rendered {
			owners = append(owners, i)
		}
	}
	m.lineOwner = owners
	maxW := m.lineW()
	m.baseLines = make([]string, len(lines))
	m.plainLines = make([]string, len(lines))
	m.plainFull = make([]string, len(lines))
	m.lineLinks = make([][]linkSpan, len(lines))
	for i, ln := range lines {
		m.plainFull[i] = ansi.Strip(ln)
		ln = ansi.Truncate(ln, maxW, "…")
		m.baseLines[i] = ln
		m.plainLines[i] = ansi.Strip(ln)
		m.lineLinks[i] = extractLinkSpans(ln)
	}
	m.refreshSearch()
	m.applyOverlays()
}

// applyOverlays paints search matches and the active mouse selection onto the
// base transcript lines and pushes the result to the viewport. It is cheap
// enough to call on every drag motion without re-rendering the items.
func (m *FSModel) applyOverlays() {
	out := make([]string, len(m.baseLines))
	copy(out, m.baseLines)

	if m.searching && m.searchQuery != "" {
		curLine := -1
		if len(m.searchMatches) > 0 && m.searchIdx < len(m.searchMatches) {
			curLine = m.searchMatches[m.searchIdx]
		}
		for i := range out {
			if i < len(m.searchRanges) && len(m.searchRanges[i]) > 0 {
				// The current match stands out (reverse); the rest are underlined.
				on := underlineOn
				if i == curLine {
					on = reverseOn
				}
				out[i] = highlightRanges(out[i], m.searchRanges[i], on)
			}
		}
	}

	// A completed selection whose captured text no longer matches the content at
	// its rows means the transcript re-wrapped (streaming, reflow, item changes);
	// drop it rather than paint the highlight onto the wrong text. Skipped during
	// an active drag, when selText isn't set yet. Input-box selections anchor to
	// footer rows, not transcript rows, so they're painted by inputView instead.
	if m.selShown && !m.selInput && !m.selecting && m.selectionText(m.selAnchor, m.selCursor) != m.selText {
		m.selShown = false
	}

	if m.selShown && !m.selInput {
		paintSelection(out, m.selAnchor, m.selCursor, 0, func(row int) int {
			return ansi.StringWidth(m.plainLines[row])
		})
	}

	m.vp.SetContent(strings.Join(out, "\n"))
	if m.follow {
		m.vp.GotoBottom()
	}
}

// relayout keeps the viewport sized to whatever space the footer leaves.
func (m *FSModel) relayout() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	// Render the footer once here and let View reuse it, rather than building it
	// twice per frame (measure + draw).
	footer, inputTop := m.footerView()
	m.footerCache = footer
	m.vp.SetWidth(m.width)
	m.vp.SetHeight(max(m.height-lipgloss.Height(m.footerCache), 1))
	// The footer paints directly below the viewport, so its line 0 sits at screen
	// row vp.Height(); the input box's screen row follows from its footer offset.
	if inputTop < 0 {
		m.inputBoxTop = -1
		m.inputBoxLines = 0
	} else {
		m.inputBoxTop = m.vp.Height() + inputTop
		m.inputBoxLines = lipgloss.Height(m.textarea.View())
	}
	// While the settings menu (or the slash palette / @ picker) is up the transcript
	// is frozen: skip the bottom-pin so the growing footer covers the bottom rows
	// without scrolling the chat the user was reading. Pinning resumes on close.
	if m.follow && !m.transcriptFrozen() {
		m.vp.GotoBottom()
	}
}

// transcriptFrozen reports whether a user-opened menu owns the screen, so the
// transcript must not auto-scroll while you navigate it. The live conversation
// (including `!` shell exec) and the agent-driven prompts (ask, confirm) keep the
// default bottom-pin so recent output stays in view; the slash palette / @ file
// picker freeze since they grow the footer as you type in stateReady.
func (m FSModel) transcriptFrozen() bool {
	if m.paletteActive() || m.filePickerActive() {
		return true
	}
	switch m.state {
	case stateReady, stateStreaming, stateToolExec, stateShellExec, stateAskUser, stateConfirm:
		return false
	default:
		return true
	}
}

func (m FSModel) contentWidth() int {
	if m.width <= 0 {
		return 76
	}
	return max(m.width-2, 20)
}

func (m FSModel) lineW() int {
	if m.width < 2 {
		return 1
	}
	return m.width - 1
}

func (m *FSModel) releaseTurn() {
	if m.cancelTurn != nil {
		m.cancelTurn()
		m.cancelTurn = nil
	}
}

func (m FSModel) interruptTurn() (tea.Model, tea.Cmd) {
	m.releaseTurn()
	m.finalizeStreaming()
	m.agentEvents = nil
	m.turnStart = time.Time{}
	m.state = stateReady
	m.textarea.Focus()
	// With nothing queued, restore the interrupted message for editing;
	// restoring it over discarded queued text would revive a stale prompt in
	// place of the user's newest intent.
	if len(m.queued) > 0 {
		m.queued = nil
		m.addNotice("  (interrupted — discarded queued messages)", dimStyle)
	} else {
		m.restoreLastSent()
		m.addNotice("  (interrupted)", dimStyle)
	}
	m.rebuild()
	return m, nil
}

// interruptShell cancels the in-flight `!` shell command and returns to the prompt.
func (m FSModel) interruptShell() (tea.Model, tea.Cmd) {
	m.releaseShell()
	m.state = stateReady
	m.textarea.Focus()
	m.addNotice("  (interrupted)", dimStyle)
	m.rebuild()
	return m, nil
}

func (m FSModel) startTurn(echoUser, prompt string, images []ImageAttachment) (tea.Model, tea.Cmd) {
	if echoUser != "" {
		m.items = append(m.items, &userItem{text: echoUser})
	}
	m.follow = true
	if chats.IsOrgModel(m.agent.Model()) && m.agent.Allocation() == "" {
		m.pendingPrompt = prompt
		m.pendingImages = images
		m.textarea.Blur()
		m.state = stateLoadingAllocations
		m.rebuild()
		return m, tea.Batch(m.spinner.Tick, fetchAllocationsCmd(m.ctx, m.client))
	}
	m.state = stateStreaming
	turnCtx, cancel := context.WithCancel(m.ctx)
	m.cancelTurn = cancel
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runAgentTurn(m.agent, turnCtx, prompt, images))
}

// startShell echoes and runs a `!` shell command locally; RunShellCommand records
// it and its output into the conversation for the agent's next turn.
func (m FSModel) startShell(command string) (tea.Model, tea.Cmd) {
	m.items = append(m.items, &shellEchoItem{command: command})
	m.follow = true
	m.state = stateShellExec
	m.shellCommand = command
	m.shellGen++
	m.turnStart = time.Now()
	shellCtx, cancel := context.WithCancel(m.ctx)
	m.shellCancel = cancel
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runShellCmd(m.agent, shellCtx, m.shellGen, command))
}

// releaseShell cancels and clears the in-flight shell command's context.
func (m *FSModel) releaseShell() {
	if m.shellCancel != nil {
		m.shellCancel()
		m.shellCancel = nil
	}
	m.shellCommand = ""
	m.turnStart = time.Time{}
}

func (m FSModel) submitMessage(text string) (tea.Model, tea.Cmd) {
	// A leading `!` is always shell mode, never a message to the model; a bare `!`
	// (empty command) is a no-op, matching the shell-mode hint shown while typing.
	if strings.HasPrefix(text, "!") {
		command, ok := parseShellCmd(text)
		if !ok {
			return m, nil
		}
		return m.startShell(command)
	}
	m.lastSent = text
	if strings.HasPrefix(text, "/") {
		parts := strings.SplitN(text[1:], " ", 2)
		cmdName := parts[0]
		cmdArgs := ""
		if len(parts) > 1 {
			cmdArgs = strings.TrimSpace(parts[1])
		}
		switch {
		case cmdName == "model" && cmdArgs == "":
			return m.openModelPicker(false)
		case cmdName == "allocation" && cmdArgs == "":
			return m.openAllocationPicker()
		case cmdName == "resume":
			m.setSessions(m.agent.ResumableSessions())
			m.textarea.Blur()
			m.searchFocused = false
			m.state = stateSessionSelect
			return m, nil
		case cmdName == "mcp" && cmdArgs == "":
			m.mcp.open(m.agent.MCPServers())
			m.textarea.Blur()
			m.state = stateMCPSelect
			return m, nil
		case cmdName == "settings":
			m.enterSettings()
			return m, nil
		case cmdName == "auth":
			return m.handleAuthCommand(cmdArgs)
		}

		// Checked before MCP prompts so an mcp__-named user command stays reachable.
		if prompt, ok := m.agent.ResolveCustomCommand(cmdName, cmdArgs); ok {
			echo := "/" + cmdName + " " + cmdArgs
			return m.startTurn(echo, prompt, nil)
		}

		// MCP prompt command: render it server-side, then run it as a turn.
		if strings.HasPrefix(cmdName, "mcp__") {
			m.textarea.Blur()
			m.state = stateLoadingPrompt
			m.mcpPromptGen++
			return m, tea.Batch(m.spinner.Tick, fetchMCPPromptCmd(m.ctx, m.agent, cmdName, cmdArgs, m.mcpPromptGen))
		}

		result, err := m.agent.HandleSlashCommand(m.ctx, cmdName, cmdArgs)
		if err != nil {
			m.addNotice("Error: "+err.Error(), errorStyle)
			m.rebuild()
			return m, nil
		}
		if cmdName == "clear" {
			m.resetImages()
			m.clearSelection()
			m.items = nil
			m.streaming = nil
			m.lastTool = nil
			if m.banner != "" {
				m.items = append(m.items, &bannerItem{text: m.banner})
			}
			m.addNotice(result, dimStyle)
			m.follow = true
			m.rebuild()
			return m, clearStrayWrites()
		}
		m.agent.RecordCommandOutput(cmdName, cmdArgs, result)
		m.addNotice(result, lipgloss.NewStyle())
		m.rebuild()
		return m, clearStrayWrites()
	}

	images := m.takeImages(text)
	m.pruneImages(append(m.queued, m.textarea.Value())...)
	return m.startTurn(linkifyImagePlaceholders(text, images), text, images)
}

func (m FSModel) drainQueue(cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	var model tea.Model = m
	for {
		cur, ok := model.(FSModel)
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
	return model, tea.Batch(cmds...)
}

// seedHistory converts a resumed conversation into transcript items.
func (m *FSModel) seedHistory(items []HistoryItem) {
	// A hidden tool call's answer arrives in the following tool_result; hold its
	// question until then to render the pair as one answered-question block.
	pendingQuestion := ""
	answerPending := false
	for _, it := range items {
		switch it.Kind {
		case "user":
			answerPending = false
			if isRecordedBlock(it.Text) {
				continue
			}
			m.items = append(m.items, &userItem{text: it.Text})
		case "assistant":
			answerPending = false
			a := &assistantItem{model: m.agent.Model(), raw: it.Text}
			a.rendered = RenderMarkdown(it.Text, m.contentWidth())
			m.items = append(m.items, a)
		case "tool_call":
			if hiddenTranscriptTool(it.ToolName) {
				pendingQuestion = askQuestionFromArgs(it.ToolArgs)
				answerPending = true
				m.lastTool = nil
				continue
			}
			answerPending = false
			t := &toolItem{name: it.ToolName, args: it.ToolArgs}
			t.collapsed = t.collapsible(m.contentWidth())
			m.items = append(m.items, t)
			m.lastTool = t
		case "tool_result":
			if answerPending {
				answerPending = false
				m.items = append(m.items, &askAnswerItem{question: pendingQuestion, answer: it.Text})
				continue
			}
			if m.lastTool != nil {
				m.lastTool.result = it.Text
				m.lastTool.done = true
				m.lastTool.collapsed = m.lastTool.collapsible(m.contentWidth())
			}
		}
	}
	m.lastTool = nil
}
