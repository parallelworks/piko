package tui

import (
	"context"
	"fmt"
	"os"
	"slices"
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
	banner     string
	workspace  string
	isPlanFile func(string) bool

	shellCancel  context.CancelFunc // cancels the in-flight `!` shell command, if any
	shellCommand string             // the `!` command currently running, for the activity line
	shellGen     int                // increments per `!` command so a late result from an interrupted one is ignored

	state agentState
	host  surfaceHost

	// Per-session transcript and turn state (items, streaming, events, queued
	// prompts, ...) lives on agentSession — one source of truth for active and
	// background sessions alike; cur() is the viewed session.
	sessions       []*agentSession          // root + subagents, switchable
	sessionByID    map[string]*agentSession // id → session
	active         int                      // index into sessions of the viewed session
	switcherCursor int                      // caret row in the agent list
	inAgentList    bool                     // cursor is in the agent list (↑/↓ move the caret, not the input)
	subBlocks      map[string]*subagentItem // per-subagent Done block appended to the root transcript
	follow         bool
	verbose        bool // ctrl+o: every tool block and rollup renders expanded
	mdDirty        bool
	mdCost         time.Duration // how long the last streaming repaint took, which paces the next tick
	tickArmed      bool
	reseedPending  bool // a viewed child acted; reseed its transcript on the next spinner tick

	hookStatus        string // "Running <event> hook…" while a sync hook dispatch is in flight
	idleGen           int    // invalidates armed idle_prompt notifications once anything happens
	repaintedThisTurn bool   // whether this turn already forced a stray-write repaint
	todosHidden       bool   // ctrl+t collapsed the pinned todo panel

	vp      viewport.Model
	spinner spinner.Model

	width  int
	height int

	allocationListAll []parallelworks.Allocation
	allocationList    []parallelworks.Allocation
	allocationPicker  picker

	sessionPicker *sessionPicker

	// mcpPromptGen invalidates a cancelled prompt fetch's late result
	mcpPromptGen int

	pendingPrompt promptSpec
	pendingImages []ImageAttachment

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
	askDone        <-chan struct{}
	askSession     string // session that asked; the viewed window may be another agent's
	confirm        activeConfirm
	confirmPicker  picker
	// confirmQueue holds permission requests that arrived while another was on
	// screen (concurrent subagents), shown FIFO so an answer can never resolve a
	// request the user wasn't looking at.
	confirmQueue []ConfirmRequestMsg
	// pendingAsk holds a question that arrived while a permission dialog was up;
	// it is shown once the dialog resolves rather than stealing (and orphaning)
	// the dialog's footer.
	pendingAsk *AskUserRequestMsg

	plan planReview
	// pendingPlan holds an approval that arrived while a dialog owned the footer.
	pendingPlan *PlanRequestMsg
	// planRestarting marks an approved plan whose /clear is still draining, so an
	// interrupt in that window cancels the restart instead of being swallowed by it.
	planRestarting bool
	// planOpening is the file /plan open handed to an editor, which tells the edit
	// coming back from one the approval pane asked for.
	planOpening string

	searching     bool
	searchQuery   string
	searchMatches []int      // content line indices containing the query (for jump nav)
	searchRanges  [][][2]int // per-line display-column match ranges (for highlighting)
	searchIdx     int

	// mouse text selection
	mouseOn     bool
	mouseClicks bool // clicks/hover/drag act on the UI; off = wheel-only
	selecting   bool
	selShown    bool // a selection is rendered (during a drag, or until the next click)
	selInput    bool // the active selection is in the input box, not the transcript
	selAnchor   cell
	selCursor   cell
	selText     string // text captured at selection time; a mismatch means the rows shifted
	copyNote    string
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
	tailStart     int          // first content line of the live tail, which follows the items
	tailRendered  []string     // its last render, to skip the repaint when nothing changed

	footerCache string // footer rendered once by relayout, reused by View
	reflowGen   int    // guards debounced resize reflows against stale timers

	quitting    bool
	exitArmed   bool
	exitArmGen  int
	clearArmed  bool
	clearArmGen int

	// autoWakeGen coalesces background-completion wake-ups: each queued result
	// re-arms the debounce timer, and only the newest generation fires.
	autoWakeGen int

	// idleEvictGen invalidates a pending row eviction once an agent works again;
	// idleEvictArmed keeps the condition from arming a second timer each message.
	idleEvictGen     int
	idleEvictArmed   bool
	idleEvictRows    int  // evictable rows when the countdown armed; growth restarts it
	idleRowsExpanded bool // the summary row is open, unfolding the idle rows behind it
	// switcherAnchor is the session id under the browse caret (summaryAnchor for
	// the summary row); a fold reorders rows, so position alone would silently
	// repoint the caret at a different agent.
	switcherAnchor string

	// The composer is one shared text state across every window on the session:
	// onDraft mirrors local keystrokes out (see Config.OnDraft), lastDraft is
	// the last value handed to it, and peerDraft/peerDraftPending hold a peer's
	// keystrokes until the composer can take them as its real value.
	onDraft          func(string)
	lastDraft        string
	peerDraft        string
	peerDraftPending bool

	// initialPrompt is auto-submitted as the first user turn (--agent
	// initialPrompt); queued instead when startup lands in a picker.
	initialPrompt string
}

// initialPromptMsg triggers the auto-submitted first turn after Init.
type initialPromptMsg struct{}

// autoWakeMsg fires after the debounce window following queued subagent work.
type autoWakeMsg struct{ gen int }

// autoWakeDebounce batches completions that land close together into one
// continuation turn instead of one turn each.
const autoWakeDebounce = 600 * time.Millisecond

// idleEvictMsg fires after the whole panel has sat idle for idleEvictDelay.
type idleEvictMsg struct{ gen int }

// idleEvictDelay leaves a finished row up long enough to read its Done summary,
// which the transcript's completion line does not carry.
const idleEvictDelay = 20 * time.Second

// NewFullscreenModel creates the full-screen agent TUI model.
func NewFullscreenModel(cfg Config) FSModel {
	DetectColorScheme()

	ta := newInputTextarea()

	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("12"))

	vp := viewport.New()

	initialState := stateReady
	var picker *sessionPicker
	if cfg.ResumePicker {
		ta.Blur()
		initialState = stateSessionSelect
		scope := scopeCwd
		if cfg.PickerAllWorkspaces {
			scope = scopeAll
		}
		picker = newSessionPickerScoped(cfg.Agent.ResumableSessions(), cfg.Workspace, scope)
	} else if cfg.Agent.Model() == "" {
		ta.Blur()
		initialState = stateLoadingModels
	}

	history := cfg.Agent.LoadInputHistory()
	var resumeHist []HistoryItem
	if cfg.ResumeHistory {
		resumeHist = cfg.Agent.ConversationHistory()
		history = seedFromConversation(history, resumeHist)
	}

	m := FSModel{
		agent:         cfg.Agent,
		textarea:      ta,
		commands:      cfg.Commands,
		inputHistory:  history,
		historyIdx:    len(history),
		reduceMotion:  cfg.Agent.ReduceMotionEnabled(),
		client:        cfg.Client,
		ctx:           cfg.Ctx,
		banner:        cfg.Banner,
		workspace:     cfg.Workspace,
		isPlanFile:    cfg.IsPlanFile,
		state:         initialState,
		sessionPicker: picker,
		spinner:       sp,
		vp:            vp,
		follow:        cfg.Agent.AutoScrollEnabled(),
		mouseOn:       !mouseDisabled(),
		mouseClicks:   cfg.Agent.MouseClicksEnabled(),
		subBlocks:     map[string]*subagentItem{},
		initialPrompt: cfg.InitialPrompt,
		onDraft:       cfg.OnDraft,
	}
	root := &agentSession{id: rootSessionID, name: "main", agent: cfg.Agent, state: initialState}
	m.sessions = []*agentSession{root}
	m.sessionByID = map[string]*agentSession{rootSessionID: root}
	if cfg.Banner != "" {
		m.cur().items = append(m.cur().items, &bannerItem{text: cfg.Banner})
	}
	if cfg.ResumeHistory {
		m.seedHistory(resumeHist)
		m.seedImageCounter(resumeHist)
		m.populateSubagentRows()
	}
	return m
}

func (m FSModel) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink, fetchUsernameCmd(m.ctx, m.agent)}
	if m.agent.Model() == "" && !m.startingInPicker() {
		cmds = append(cmds, m.spinner.Tick, fetchModelsCmd(m.ctx, m.client))
	} else if m.agent.Model() != "" {
		cmds = append(cmds, fetchModelMetadataCmd(m.ctx, m.client))
	}
	if m.initialPrompt != "" {
		cmds = append(cmds, func() tea.Msg { return initialPromptMsg{} })
	}
	return tea.Batch(cmds...)
}

// fetchUsernameCmd resolves the authenticated username off the UI goroutine.
func fetchUsernameCmd(ctx context.Context, agent AgentRunner) tea.Cmd {
	return func() tea.Msg { return usernameLoadedMsg{name: agent.FetchUsername(ctx)} }
}

func (m FSModel) startingInPicker() bool {
	return m.state == stateSessionSelect
}

// Update dispatches to update and then relayouts so the viewport height tracks
// the current footer (input box, pickers, status line).
func (m FSModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	hostCmd := m.broadcastToSurfaces(msg)
	next, cmd := m.update(msg)
	cmd = tea.Batch(hostCmd, cmd)
	fm, ok := next.(FSModel)
	if !ok {
		return next, cmd
	}
	// A surface, picker or modal state never delivers the button-release that ends
	// a transcript drag, so drop an in-progress one on entry — otherwise the next
	// hover after returning to ready extends a phantom selection.
	live := fm.state == stateReady || fm.state == stateStreaming || fm.state == stateToolExec || fm.state == stateShellExec
	if fm.host.owner() != nil || !live {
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
	// Several turn-ending paths are void mutators that cannot return a command,
	// so the countdown refreshes here instead — below the motion return, to keep
	// the agent's subagent lock off the hover path.
	if evict := fm.refreshIdleEvict(); evict != nil {
		cmd = tea.Batch(cmd, evict)
	}
	// A peer's keystrokes become the box's real value; stamping lastDraft keeps
	// the applied text from echoing back to its author.
	if fm.peerDraftPending && fm.composerActive() {
		fm.peerDraftPending = false
		if fm.textarea.Value() != fm.peerDraft {
			fm.textarea.SetValue(fm.peerDraft)
			fm.textarea.MoveToEnd()
			fm.lastDraft = fm.peerDraft
		}
	}
	// Mirror local keystrokes to the other windows; the sender debounces, so
	// this is one comparison per Update.
	if draft := fm.textarea.Value(); draft != fm.lastDraft {
		fm.lastDraft = draft
		if fm.onDraft != nil {
			fm.onDraft(draft)
		}
	}
	fm.relayout()
	return fm, cmd
}

// broadcastToSurfaces is routing step 7: async results and ticks reach every surface first.
func (m *FSModel) broadcastToSurfaces(msg tea.Msg) tea.Cmd {
	switch msg.(type) {
	case tea.KeyPressMsg, tea.PasteMsg, clipboardImageMsg, tea.WindowSizeMsg,
		tea.MouseWheelMsg, tea.MouseClickMsg, tea.MouseMotionMsg, tea.MouseReleaseMsg:
		return nil
	case agentStartedMsg, TurnStartedMsg, HistoryChangedMsg, ForeignMessageMsg, PeerDraftMsg,
		StateRefreshMsg, AmbientNoticeMsg, GoalProgressMsg, HookStatusMsg,
		agentStreamChunkMsg, agentReasoningMsg, agentRetractMsg, agentNoticeMsg,
		agentToolStartMsg, agentToolUpdateMsg, agentToolEndMsg, agentTurnDoneMsg, agentErrorMsg,
		SubagentEventMsg, SubagentWorkQueuedMsg:
		return nil
	case ConfirmRequestMsg, AskUserRequestMsg, PlanRequestMsg, approvalResolvedMsg:
		return nil
	}
	return m.host.broadcast(msg)
}

func (m FSModel) composerActive() bool {
	return m.host.owner() == nil && (m.state == stateReady || m.state == stateStreaming || m.state == stateToolExec)
}

func (m FSModel) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return m.handleKey(msg)

	case tea.PasteMsg:
		// The composer isn't focused under a surface, so a paste has nowhere to go.
		if m.host.owner() != nil {
			return m, nil
		}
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
					m.refreshCompletions()
				}
			}
			return m, nil
		}
		// The plan pane's last row is a live field like any other, so a pasted
		// note belongs to it rather than to the composer behind the pane.
		if m.state == statePlanApprove {
			if !m.plan.onFeedbackRow() {
				return m, nil
			}
			var cmd tea.Cmd
			m.plan.feedback, cmd = m.plan.feedback.Update(msg)
			return m, cmd
		}
		if m.state != stateReady && m.state != stateStreaming && m.state != stateToolExec && (m.state != stateAskUser || !m.askOther) {
			return m, nil
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		if m.composerActive() {
			m.absorbDroppedImages()
		}
		if m.state == stateReady {
			m.refreshCompletions()
			if nm, c := m.maybeStartAuthPromptFromInput(); c != nil {
				return nm, c
			}
		}
		return m, cmd

	case clipboardImageMsg:
		if !m.composerActive() {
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
				m.refreshCompletions()
			}
			return m, nil
		}
		if err := m.attachImage(msg.data, msg.mime); err != nil {
			m.addNotice("Could not attach image: "+err.Error(), errorStyle)
			m.rebuild()
			return m, nil
		}
		if m.state == stateReady {
			m.refreshCompletions()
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
			if p := m.sessionPicker; p != nil {
				p.previewWidth = 0
			}
			// Same debounce for the plan pane: re-running glamour on every
			// intermediate width during a drag is what the reflow tick avoids.
			m.plan.width = 0
		}
		return m, nil

	case effortWaveMsg:
		if msg.gen != m.effortWaveGen || m.state != stateEffortSelect || !effortMaxSelected(m.effortCursor, m.effortLevels) {
			return m, nil
		}
		m.effortWavePhase++
		return m, m.effortWaveTick()

	case tea.MouseWheelMsg, tea.MouseClickMsg, tea.MouseMotionMsg, tea.MouseReleaseMsg:
		return m.handleMouse(msg)

	case spinner.TickMsg:
		if m.busy() {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			// Child actions coalesce to one reseed per tick: a busy child's
			// tool calls would otherwise each rebuild its whole transcript.
			if m.reseedPending {
				m.reseedPending = false
				if m.cur().fromHistory {
					m.reseedActiveFromHistory()
				}
			}
			// relayout (after update) repaints the switcher with the new frame.
			// Running task blocks live inside the (prerendered) root transcript;
			// their glyph swap patches lines in place — no full rebuild per tick.
			if blocks := m.animateRunningBlocks(); len(blocks) > 0 {
				for _, b := range blocks {
					if !m.repaintItem(b) {
						m.rebuild()
						break
					}
				}
			}
			if g := m.animateRunningRollup(); g != nil && !m.repaintItem(g) {
				m.rebuild()
			}
			if item := m.cur().compaction; item != nil {
				item.spinnerFrame = m.blockSpinnerFrame()
				item.phase++
				if !m.repaintItem(item) {
					m.rebuild()
				}
			}
			if m.confirm.ch == nil && (len(m.confirmQueue) > 0 || m.pendingAsk != nil || m.pendingPlan != nil) && m.confirmTakeoverSafe() {
				// A confirm or question that queued behind a modal replays once the
				// modal closes; its requester is still blocked on the answer.
				model, show := m.nextConfirm()
				return model, tea.Batch(cmd, show)
			}
			return m, cmd
		}
		return m, nil

	case fsBatchTickMsg:
		m.tickArmed = false
		if m.mdDirty {
			m.mdDirty = false
			start := time.Now()
			m.refreshStreaming()
			m.rebuild()
			m.mdCost = time.Since(start)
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
		s := m.session(msg.session)
		if s == nil {
			return m, nil
		}
		// If the turn was interrupted before this late start arrived, its cancel
		// is already cleared; ignore it so the UI doesn't re-enter streaming.
		if s.cancelTurn == nil {
			return m, nil
		}
		s.events = msg.events
		s.taskRunning = false
		s.failed = false
		s.assistantOpen = false
		s.producedText = false
		s.requestStart = time.Now()
		s.turnWord = randomActivityWord()
		// A permission dialog or question can take the footer during the async gap
		// between startTurn and this late start (a background child prompting).
		// Resetting the state would orphan its channel and wedge every later
		// prompt, so leave a live modal in place — the session state above still
		// updates either way.
		if m.isActive(msg.session) && !stateHoldsFooter(m.footerState()) {
			m.state = stateStreaming
			s.turnStart = time.Now()
			m.repaintedThisTurn = false
		}
		return m, tea.Batch(m.spinner.Tick, readNextAgentEvent(msg.events, msg.session))

	case TurnStartedMsg:
		// A turn another client started on this session; adopt its channel and
		// stream it exactly like a turn of our own.
		s := m.session(msg.Session)
		if s == nil {
			return m, nil
		}
		if s.events != nil || s.cancelTurn != nil {
			// A turn of ours is already consuming (ours may be queued behind this
			// very turn daemon-side). The pump blocks on an unconsumed channel,
			// so drain it; the transcript catches up at the next reseed.
			go func() {
				for range msg.Events {
				}
			}()
			return m, nil
		}
		if msg.Cancel != nil {
			s.cancelTurn = context.CancelFunc(msg.Cancel)
		}
		s.events = msg.Events
		s.taskRunning = false
		s.failed = false
		s.assistantOpen = false
		s.producedText = false
		s.requestStart = time.Now()
		s.turnWord = randomActivityWord()
		if m.isActive(msg.Session) && !stateHoldsFooter(m.footerState()) {
			m.state = stateStreaming
			s.turnStart = time.Now()
			m.repaintedThisTurn = false
		}
		return m, tea.Batch(m.spinner.Tick, readNextAgentEvent(msg.Events, msg.Session))

	case HistoryChangedMsg:
		// The recorded conversation was rewritten out of band (another client
		// compacted, or the event feed truncated); reseed from the store unless
		// a live turn's stream is mid-flight and already authoritative.
		if msg.Session != rootSessionID {
			return m, nil
		}
		root := m.sessions[0]
		if root.events != nil || m.state == stateSwitchingSession {
			// A record held to a turn's boundary announces itself from inside
			// that turn, and nothing announces the change twice.
			root.historyStale = true
			return m, nil
		}
		m.reseedFromHistory(root)
		m.rebuild()
		return m, nil

	case ForeignMessageMsg:
		if msg.Session != rootSessionID {
			return m, nil
		}
		root := m.sessions[0]
		root.items = append(root.items, &userItem{text: msg.Text, who: m.agent.Username()})
		// The shared draft was sent from another window; empty the local box
		// too, or the same message would be sitting here ready to send twice.
		m.peerDraft, m.peerDraftPending = "", false
		if strings.TrimSpace(m.textarea.Value()) == msg.Text {
			m.textarea.Reset()
			m.lastDraft = ""
		}
		m.rebuild()
		return m, nil

	case PeerDraftMsg:
		// Update's tail applies it once the composer can take it, so a modal
		// never has its input overwritten mid-answer.
		m.peerDraft = msg.Text
		m.peerDraftPending = true
		return m, nil

	case StateRefreshMsg:
		// Another client moved the control surface (mode, model, effort); the
		// runner's cache is already fresh, and Update's relayout repaints the
		// status line from it.
		return m, nil

	case AmbientNoticeMsg:
		style := dimStyle
		if msg.Warn {
			style = warnStyle
		}
		m.addNotice(strings.TrimSpace(msg.Text), style)
		m.rebuild()
		return m, nil

	case GoalProgressMsg:
		return m.applyGoalProgress(msg)

	case agentStreamChunkMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		s.activity = "responding"
		m.appendStreamTo(s, msg.Content)
		if m.isActive(msg.Session) {
			if !stateHoldsFooter(m.footerState()) {
				m.state = stateStreaming
			}
			return m, tea.Batch(m.armTick(), readNextAgentEvent(s.events, msg.Session))
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case agentReasoningMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		s.activity = "thinking"
		m.appendReasoningTo(s, msg.Content)
		if m.isActive(msg.Session) {
			if !stateHoldsFooter(m.footerState()) {
				m.state = stateStreaming
			}
			return m, tea.Batch(m.armTick(), readNextAgentEvent(s.events, msg.Session))
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case agentRetractMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		m.discardStreamingFor(s)
		if m.isActive(msg.Session) {
			m.rebuild()
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case agentNoticeMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		style := dimStyle
		if msg.Warn {
			style = warnStyle
		}
		s.items = append(s.items, &noticeItem{text: strings.TrimSpace(msg.Content), style: style, local: true})
		if m.isActive(msg.Session) {
			m.rebuild()
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case agentToolStartMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		s.activity = toolHeaderFor(msg.Name).Label
		m.finalizeStreamingFor(s)
		if msg.Name == "TodoWrite" {
			// The args carry the whole list, so the panel needn't wait for the result.
			if todos, ok := todosFromArgs(msg.Args); ok {
				s.todos = todos
			}
		}
		if hiddenTranscriptTool(msg.Name) {
			s.lastTool = nil
		} else {
			t := &toolItem{name: msg.Name, args: msg.Args, startLine: msg.StartLine, planFile: planFileEdit(msg.Name, msg.Args, m.isPlanFile)}
			s.items = appendToolBlock(s.items, t)
			s.lastTool = t
		}
		if m.isActive(msg.Session) {
			if !hiddenTranscriptTool(msg.Name) && !stateHoldsFooter(m.footerState()) {
				m.state = stateToolExec
			}
			m.rebuild()
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case idleNotifyMsg:
		if msg.Gen == m.idleGen && m.state == stateReady && m.host.owner() == nil {
			m.agent.NotifyIdle()
		}
		return m, nil

	case agentToolUpdateMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		if s.lastTool != nil && s.lastTool.name == msg.Name {
			s.lastTool.args = msg.Args
			// tool_update only ever reports a PreToolUse hook rewriting the args.
			s.lastTool.hookModified = true
			s.lastTool.collapsed = s.lastTool.collapsible(m.contentWidth())
		}
		if m.isActive(msg.Session) {
			m.rebuild()
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case agentToolEndMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		if s.lastTool != nil {
			s.lastTool.result = msg.Result
			s.lastTool.isError = msg.IsError || resultFailed(s.lastTool.name, msg.Result)
			s.lastTool.done = true
		}
		s.requestStart = time.Now()
		if m.isActive(msg.Session) {
			m.rebuild()
			return m, tea.Batch(m.repaintStrayWrites(), readNextAgentEvent(s.events, msg.Session))
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case SubagentEventMsg:
		if !msg.Chain {
			m.applySubagentEvent(msg)
			return m.drainQueue(m.drainChildQueue(msg.ID))
		}
		parent := m.session(msg.Session)
		if parent == nil || parent.events == nil {
			return m, nil
		}
		m.applySubagentEvent(msg)
		cmds := append(m.drainChildQueue(msg.ID), readNextAgentEvent(parent.events, msg.Session))
		return m.drainQueue(cmds)

	case agentTurnDoneMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		active := m.isActive(msg.Session)
		if s.streaming != nil && strings.TrimSpace(s.streaming.raw) == "" && msg.Content != "" {
			s.streaming.raw = msg.Content
		}
		m.finalizeStreamingFor(s)
		s.lastTool = nil
		if s.cancelTurn != nil {
			s.cancelTurn()
			s.cancelTurn = nil
		}
		s.events = nil
		s.state = stateReady
		s.activity = "idle"
		s.turnStart = time.Time{}
		if s.historyStale {
			m.reseedFromHistory(s)
		}
		if s.id != rootSessionID {
			// A turn the user prompted also makes this the freshest child, or the
			// fold would rank it stalest and hide the one just interacted with.
			s.doneAt = time.Now()
		}
		if !active {
			if start := m.startQueuedTurn(s); start != nil {
				cmds := []tea.Cmd{start}
				if msg.Session == rootSessionID && s.agent.PendingSubagentWork() {
					cmds = append(cmds, m.scheduleAutoWake())
				}
				return m, tea.Batch(cmds...)
			}
			if msg.Session == rootSessionID && s.agent.PendingSubagentWork() {
				return m, m.scheduleAutoWake()
			}
			return m, nil
		}
		// Another agent's permission dialog (or a question) can be on screen
		// when this turn ends — its requester is still blocked on the answer.
		// Resetting the view would orphan the dialog: the channel stays armed,
		// every later confirm queues behind it, and no prompt ever shows again.
		modalUp := agentModalOpen(m.footerState())
		if !modalUp && !modalOpen(m.footerState()) {
			m.state = stateReady
			m.textarea.Focus()
		}
		if !s.producedText {
			if n := m.runningBackgroundCount(); n > 0 {
				m.addNotice("  ✻ Waiting for "+plural(n, "background agent")+" to finish", dimStyle)
			} else if s.agent.PendingSubagentWork() || m.anyAgentRunning() {
				m.addNotice("  (waiting on background subagents)", dimStyle)
			} else {
				m.addNotice("  (empty response from model)", dimStyle)
			}
		}
		m.rebuild()
		// Work that queued after the turn's last delivery boundary would
		// otherwise wait for the user; re-arm the idle continuation. Arm
		// BEFORE drainQueue copies m, or the returned model keeps the old
		// generation and drops the wake as stale.
		if msg.Session == rootSessionID && s.agent.PendingSubagentWork() {
			wake := m.scheduleAutoWake()
			if modalUp {
				return m, wake
			}
			model, cmd := m.drainQueue(nil)
			return model, tea.Batch(cmd, wake)
		}
		if modalUp {
			return m, nil
		}
		// Truly idle: arm the idle-prompt notification for the root session.
		if msg.Session == rootSessionID {
			m.idleGen++
			gen := m.idleGen
			return m.drainQueue([]tea.Cmd{tea.Tick(time.Minute, func(time.Time) tea.Msg {
				return idleNotifyMsg{Gen: gen}
			})})
		}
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
			m.cur().items = append(m.cur().items, &shellOutputItem{output: out})
		}
		m.follow = true
		m.rebuild()
		model, cmd := m.drainQueue(nil)
		return model, tea.Batch(clearStrayWrites(), cmd)

	case authResultMsg:
		// A subagent's permission dialog (or a question) can have taken the footer
		// while /auth's subprocess ran; resetting to ready would orphan it and
		// wedge every later prompt, so leave a live modal in place.
		if !agentModalOpen(m.footerState()) {
			m.state = stateReady
			m.textarea.Focus()
		}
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
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		m.finalizeStreamingFor(s)
		if s.cancelTurn != nil {
			s.cancelTurn()
			s.cancelTurn = nil
		}
		s.events = nil
		s.state = stateReady
		s.activity = "error"
		s.failed = true
		s.turnStart = time.Time{}
		s.items = append(s.items, &noticeItem{text: "Agent error: " + msg.Err.Error(), style: errorStyle, local: true})
		if !m.isActive(msg.Session) {
			return m, nil
		}
		if !stateHoldsFooter(m.footerState()) {
			m.state = stateReady
			m.textarea.Focus()
		}
		if len(s.queued) > 0 {
			s.queued = nil
			m.addNotice("  (discarded queued messages)", dimStyle)
		}
		m.rebuild()
		return m, nil

	case modelsLoadedMsg:
		m.agent.SetModelCatalog(msg.Models)
		m.modelListAll = sortModelsByProvider(msg.Models)
		m.modelsCache = msg.Models
		m.modelPicker = newPickerWithSearch(0)
		m.filterModels()
		// Cancel any in-progress transcript drag so it doesn't linger behind the picker.
		if m.selecting {
			m.selecting = false
			m.selShown = false
			m.applyOverlays()
		}
		m.state = stateModelSelect
		return m, nil

	case modelMetadataLoadedMsg:
		m.agent.SetModelCatalog(msg.Models)
		return m, nil

	case modelsErrMsg:
		m.state = stateReady
		m.pickerForSubagent = false
		m.textarea.Focus()
		m.addNotice("Error fetching models: "+msg.Err.Error(), errorStyle)
		m.rebuild()
		return m, nil

	case allocationsLoadedMsg:
		if len(msg.Allocations) == 0 {
			m.state = stateReady
			m.pendingPrompt = promptSpec{}
			m.textarea.Focus()
			m.addNotice("No allocations available. Contact your org admin to get access to an allocation.", errorStyle)
			m.rebuild()
			return m, nil
		}
		m.allocationListAll = msg.Allocations
		m.allocationPicker = newPickerWithSearch(0)
		m.filterAllocations()
		m.state = stateAllocationSelect
		return m, nil

	case allocationsErrMsg:
		m.state = stateReady
		m.pendingPrompt = promptSpec{}
		m.textarea.Focus()
		m.addNotice("Error fetching allocations: "+msg.Err.Error(), errorStyle)
		m.rebuild()
		return m, nil

	case HookStatusMsg:
		m.hookStatus = msg.Text
		return m, nil

	case MCPStatusMsg:
		m.commands = mergeMCPPromptCommands(m.commands, m.agent.MCPPromptCommands())
		// A healthy connection is the expected state and stays silent (/mcp
		// lists servers); only failures are announced.
		if msg.Err != nil {
			m.addNotice(mcpStatusNotice(msg), plainStyle)
			m.rebuild()
		}
		return m, nil

	case mcpRefreshMsg:
		m.commands = mergeMCPPromptCommands(m.commands, m.agent.MCPPromptCommands())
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
		return m.startTurn(msg.echo, promptSpec{text: msg.prompt}, nil)

	case compactCommandResultMsg:
		// The session tracks the run it is waiting on, so a cancelled or
		// superseded compaction's late result finds no match and is dropped.
		compacted := m.session(msg.session)
		if compacted == nil || compacted.compaction != msg.item {
			return m, nil
		}
		compacted.releaseCompact()
		item := compacted.compaction
		compacted.compaction = nil
		switch {
		case msg.err != nil:
			item.finish(msg.err)
		case msg.compacted:
			item.finish(nil)
			// Compaction rewrote that session's history behind the transcript;
			// the next switch-in must reseed.
			compacted.dirty = true
			m.addNoticeTo(compacted, msg.result, lipgloss.NewStyle())
		default:
			// Nothing was compacted (too short a history, or the agent was busy);
			// drop the progress block so only the reason remains.
			compacted.items = slices.DeleteFunc(compacted.items, func(it transcriptItem) bool { return it == transcriptItem(item) })
			m.addNoticeTo(compacted, msg.result, dimStyle)
		}
		m.rebuild()
		model, cmd := m.drainQueue(nil)
		return model, tea.Batch(clearStrayWrites(), cmd)

	case skillsCommandResultMsg:
		if m.state != stateLoadingSkills {
			return m, nil
		}
		m.state = stateReady
		m.textarea.Focus()
		if msg.err != nil {
			m.addNotice("Error: "+msg.err.Error(), errorStyle)
		} else {
			m.commands = mergeMCPPromptCommands(m.agent.PaletteCommands(), m.agent.MCPPromptCommands())
			m.agent.RecordCommandOutput("skills", msg.args, msg.result)
			m.addNotice(msg.result, lipgloss.NewStyle())
		}
		m.rebuild()
		model, cmd := m.drainQueue(nil)
		return model, tea.Batch(clearStrayWrites(), cmd)

	case clearCommandResultMsg:
		if m.state != stateSwitchingSession {
			return m, nil
		}
		m.state = stateReady
		m.textarea.Focus()
		if msg.err != nil {
			m.addNotice("Error: "+msg.err.Error(), errorStyle)
			m.rebuild()
			model, cmd := m.drainQueue(nil)
			return model, tea.Batch(clearStrayWrites(), cmd)
		}
		m.resetImages()
		m.clearSelection()
		m.resetToRootSession(true)
		m.appendBanner(m.cur())
		m.addNotice(msg.result, dimStyle)
		m.follow = true
		m.rebuild()
		return m, clearStrayWrites()

	case resumeSessionResultMsg:
		if m.state != stateSwitchingSession {
			return m, nil
		}
		m.state = stateReady
		m.textarea.Focus()
		if msg.err != nil {
			// The outgoing turn was interrupted before the claim, but the
			// conversation's history and view are left in place for the refused
			// resume — only the notice is added.
			m.addNotice("Failed to resume session: "+msg.err.Error(), errorStyle)
			m.rebuild()
			model, cmd := m.drainQueue(nil)
			return model, tea.Batch(clearStrayWrites(), cmd)
		}
		// The claim held, so the outgoing conversation is now abandoned: reset
		// the view without clearing the agent's children, which ResumeSession
		// already settled (outgoing) and rehydrated (resumed).
		m.resetToRootSession(false)
		hist := m.agent.ConversationHistory()
		m.inputHistory = seedFromConversation(m.inputHistory, hist)
		m.historyIdx = len(m.inputHistory)
		// Pending pastes belong to the previous session; drop them so recalled
		// prompts can't attach them into this one.
		m.resetImages()
		m.seedImageCounter(hist)
		m.clearSelection()
		m.cur().items = nil
		m.appendBanner(m.cur())
		m.addNotice("⏷ Resumed session — "+msg.sel.Title(), dimStyle)
		// The resumed header restores the mode the session recorded, which can
		// be wider than the one this run was at; the status line alone is too
		// quiet a signal for authority the user did not just choose.
		if cur := m.agent.PermissionModeString(); cur != msg.prevMode {
			m.addNotice("Permission mode: "+cur+" (was "+msg.prevMode+"), restored from the resumed session", errorStyle)
		}
		m.seedHistory(hist)
		// After the transcript exists, so the revived children can claim the
		// task blocks it rebuilt from history.
		m.populateSubagentRows()
		m.follow = true
		m.rebuild()
		return m.drainQueue(nil)

	case AskUserRequestMsg:
		// Any modal that owns the footer — a permission dialog, a picker, settings,
		// a `!` shell, an in-flight model/allocation/prompt load — must not be
		// stolen: taking it over orphans a confirm's channel (wedging later
		// prompts) or lets the modal's own async result clobber the question (or be
		// dropped itself). Defer until the footer is free; the spinner-tick replay
		// shows it, exactly like a queued confirm.
		if m.confirm.ch != nil || !m.confirmTakeoverSafe() {
			m.pendingAsk = &msg
			return m, watchApproval(msg.Done)
		}
		model, cmd := m.showAsk(msg)
		return model, tea.Batch(cmd, watchApproval(msg.Done))

	case initialPromptMsg:
		prompt := m.initialPrompt
		m.initialPrompt = ""
		if prompt == "" {
			return m, nil
		}
		if m.state == stateReady {
			return m.submitMessage(prompt)
		}
		// Startup landed in a picker; the queued prompt submits when it closes.
		m.cur().queued = append(m.cur().queued, prompt)
		return m, nil

	case usernameLoadedMsg:
		if msg.name == "" {
			return m, nil
		}
		// Headers rendered before the fetch resolved still say "you"; stamp them.
		stamp := func(items []transcriptItem) {
			for _, it := range items {
				if u, ok := it.(*userItem); ok && u.who == "" && !u.fromMain {
					u.who = msg.name
				}
			}
		}
		stamp(m.cur().items)
		for _, s := range m.sessions {
			stamp(s.items)
		}
		m.rebuild()
		return m, nil

	case SubagentWorkQueuedMsg:
		return m, m.scheduleAutoWake()

	case autoWakeMsg:
		if msg.gen != m.autoWakeGen {
			return m, nil
		}
		return m.startRootContinuation()

	case goalCommandResultMsg:
		return m.applyGoalCommandResult(msg)

	case planCommandResultMsg:
		return m.applyPlanCommandResult(msg)

	case idleEvictMsg:
		if msg.gen != m.idleEvictGen || !m.agentsIdle() {
			return m, nil
		}
		m.idleEvictArmed = false
		for i := range m.sessions {
			if m.evictable(i) {
				m.sessions[i].hidden = true
			}
		}
		m.idleRowsExpanded = false
		if m.inAgentList && !m.switcherVisible() {
			// The list emptied under the caret. Without this the composer stays
			// blurred with no switcher on screen, and every key is swallowed.
			m.leaveAgentList()
		}
		return m, nil

	case PlanRequestMsg:
		if m.confirm.ch != nil || !m.confirmTakeoverSafe() {
			m.pendingPlan = &msg
			return m, watchApproval(msg.Done)
		}
		model, cmd := m.showPlan(msg)
		return model, tea.Batch(cmd, watchApproval(msg.Done))

	case planEditedMsg:
		if m.state != statePlanApprove {
			// `/plan open`, which has no review pane to fold the edit back into.
			return m.planCommandEdited(msg)
		}
		m.plan.editing = false
		// A GUI editor leaves the frame live, so a /plan open can still be waiting on
		// this same edit; left armed, the field misfiles a later pane edit as an open.
		m.planOpening = ""
		// The root's transcript, like every other notice this prompt writes: the
		// pane can be open over a child's window, and the plan block is not there.
		root := m.session(rootSessionID)
		if msg.err != nil {
			m.addNoticeTo(root, "Error: "+msg.err.Error(), errorStyle)
		} else if body := strings.TrimSpace(msg.plan); body == "" {
			// Emptying the file is not a plan. Say so, or the pane silently keeps
			// showing a plan the file no longer holds.
			m.addNoticeTo(root, "  The plan file is empty; keeping the plan as it was", dimStyle)
		} else if body != strings.TrimSpace(m.plan.body) {
			m.plan.body = body
			// Invalidate the pane's line cache and start it at the top: the
			// document was rewritten outside pw code, so both the rendered lines
			// and the offset into them describe a plan that no longer exists.
			m.plan.width, m.plan.scroll = 0, 0
			m.replacePlanItem(body)
			m.addNoticeTo(root, "  Plan updated from "+m.plan.path, dimStyle)
		}
		m.rebuild()
		return m, nil

	case planClearedMsg:
		return m.startPlanImplementation(msg)

	case ConfirmRequestMsg:
		if m.confirm.ch != nil || !m.confirmTakeoverSafe() {
			// Another request is on screen, or a modal (picker, settings,
			// question, shell exec) is open whose state a takeover would
			// destroy; later arrivals wait in FIFO order and replay from the
			// spinner tick — the blocked requester keeps ticks firing.
			m.confirmQueue = append(m.confirmQueue, msg)
			m.rebuild()
			return m, watchApproval(msg.Done)
		}
		model, cmd := m.showConfirm(msg)
		return model, tea.Batch(cmd, watchApproval(msg.Done))

	case approvalResolvedMsg:
		return m.approvalResolvedElsewhere(msg.done)
	}

	return m, nil
}

// approvalResolvedMsg reports an approval resolved without this window answering
// it: a peer answered first, or the turn that raised it was cancelled. The two
// are indistinguishable here, so the notice must claim neither.
type approvalResolvedMsg struct{ done <-chan struct{} }

// watchApproval reports a resolution whenever it lands: a prompt stays up as long
// as the user reads it, so an arrival-time check would miss one answered meanwhile.
// Armed where the request arrives, so a queued prompt is watched once.
func watchApproval(done <-chan struct{}) tea.Cmd {
	if done == nil {
		return nil
	}
	return func() tea.Msg {
		<-done
		return approvalResolvedMsg{done: done}
	}
}

// approvalResolvedElsewhere closes the prompt for a request that stopped being
// this window's to answer. The daemon's answer channel needs no reply, but the
// deny-feedback prompt parks a goroutine on one of this window's own.
func (m FSModel) approvalResolvedElsewhere(done <-chan struct{}) (tea.Model, tea.Cmd) {
	// A question or plan belongs to the root turn wherever it is shown; a confirm
	// and the deny-feedback prompt keep the asker their own code files to.
	owner := m.cur()
	switch {
	case m.state == stateConfirm && m.confirm.done == done:
		m.confirm = activeConfirm{}
	case m.state == stateAskUser && m.askDone == done:
		if s := m.session(m.askSession); s != nil {
			owner = s
		}
		if m.askResponseCh != nil {
			m.askResponseCh <- AskAnswer{}
		}
		m.textarea.Reset()
		m.resetAsk()
	case m.state == statePlanApprove && m.plan.done == done:
		m.plan = planReview{}
		owner = m.session(rootSessionID)
	default:
		return m, nil
	}
	m.restoreTurnView()
	m.addNoticeTo(owner, "  Resolved somewhere else.", dimStyle)
	m.rebuild()
	return m.nextConfirm()
}

// alreadyResolved reports whether a request was resolved before this window got
// to show it, which makes the prompt a phantom on a channel nobody reads.
func alreadyResolved(done <-chan struct{}) bool {
	if done == nil {
		return false
	}
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// showConfirm displays a permission request in its session's context.
func (m FSModel) showConfirm(msg ConfirmRequestMsg) (tea.Model, tea.Cmd) {
	s := m.session(msg.Session)
	if alreadyResolved(msg.Done) {
		msg.Result <- ConfirmResult{Allowed: false}
		model, cmd := m.nextConfirm()
		// Dropping a request without showing it still has to continue its pump,
		// or the rest of the turn never reaches this window.
		return model, tea.Batch(cmd, m.rearmConfirmPump(msg))
	}
	m.closeSearch()
	// Leave the agent list so ↑/↓/enter drive the dialog, not the switcher.
	m.inAgentList = false
	m.state = stateConfirm
	m.confirm.ch = msg.Result
	m.confirm.done = msg.Done
	m.confirm.shownAt = time.Now()
	m.confirmPicker = picker{}
	m.confirm.command = sanitizePanelText(msg.Command)
	m.confirm.reason = sanitizePanelText(msg.Reason)
	m.confirmPicker.setRows(len(m.confirmRows()), func(int) string { return "" })
	// The dialog shows where the user is, naming the requesting agent, instead
	// of yanking the view into that agent's session.
	m.confirm.agent = msg.Agent
	m.confirm.session = msg.Session
	m.confirm.mode = msg.Mode
	if m.confirm.agent == "" && s != nil && !m.isActive(msg.Session) {
		m.confirm.agent = s.name
	}
	m.rebuild()
	return m, m.rearmConfirmPump(msg)
}

// rearmConfirmPump continues the session pump a confirm rode in on. Out-of-band
// and replayed requests have no chain, and the replayed ones carry no session,
// so they would arm a second reader on whichever window is viewed.
func (m FSModel) rearmConfirmPump(msg ConfirmRequestMsg) tea.Cmd {
	if msg.Agent != "" || msg.Session == "" {
		return nil
	}
	s := m.session(msg.Session)
	if s == nil {
		return nil
	}
	return readNextAgentEvent(s.events, msg.Session)
}

// startQueuedTurn runs what the user queued on a session that finished its
// work while another window was viewed; nothing else drains a background
// session's queue. It reports nil when the session is viewed (the composer
// drains that one) or is still working.
func (m *FSModel) startQueuedTurn(s *agentSession) tea.Cmd {
	if s == m.cur() || s.turnInFlight() || len(s.queued) == 0 {
		return nil
	}
	for len(s.queued) > 0 {
		text := s.queued[0]
		s.queued = s.queued[1:]
		prompt := promptSpec{text: text}
		if resolved, problem, ok := slashPromptSpec(s.agent, text); ok {
			if problem != "" {
				s.items = append(s.items, &noticeItem{text: problem, style: errorStyle, local: true})
				continue
			}
			prompt = resolved
		}
		s.items = append(s.items, &userItem{text: text, who: s.agent.Username()})
		s.assistantOpen = false
		s.lastSent = text
		turnCtx, cancel := context.WithCancel(m.ctx)
		s.cancelTurn = cancel
		s.state = stateStreaming
		s.turnStart = time.Now()
		return tea.Batch(m.spinner.Tick, runAgentTurn(s.agent, turnCtx, prompt, nil, s.id))
	}
	return nil
}

// drainChildQueue delivers a background child's queued input once its task
// ends, as a command list ready to batch.
func (m *FSModel) drainChildQueue(id string) []tea.Cmd {
	if id == "" {
		return nil
	}
	child := m.sessionByID[id]
	if child == nil {
		return nil
	}
	if cmd := m.startQueuedTurn(child); cmd != nil {
		return []tea.Cmd{cmd}
	}
	return nil
}

// refreshIdleEvict arms on the panel's condition rather than a busy→idle edge,
// since a resume can populate evictable rows without the panel ever having been
// busy. The spinner tick stops while idle, so this needs a timer of its own.
func (m *FSModel) refreshIdleEvict() tea.Cmd {
	if !m.agentsIdle() {
		if m.idleEvictArmed {
			m.idleEvictGen++
			m.idleEvictArmed = false
		}
		return nil
	}
	n := len(m.idleRowIndexes())
	if n == 0 {
		return nil
	}
	// A row that becomes evictable mid-countdown (the user leaves the child they
	// were viewing, say) restarts the clock rather than inheriting the remainder
	// and vanishing before it can be read.
	if m.idleEvictArmed && n <= m.idleEvictRows {
		return nil
	}
	m.idleEvictArmed = true
	m.idleEvictRows = n
	m.idleEvictGen++
	gen := m.idleEvictGen
	return tea.Tick(idleEvictDelay, func(time.Time) tea.Msg { return idleEvictMsg{gen: gen} })
}

// scheduleAutoWake (re)arms the debounced continuation timer; each call
// invalidates earlier pending fires so bursts of completions coalesce.
func (m *FSModel) scheduleAutoWake() tea.Cmd {
	m.autoWakeGen++
	gen := m.autoWakeGen
	return tea.Tick(autoWakeDebounce, func(time.Time) tea.Msg { return autoWakeMsg{gen: gen} })
}

// startRootContinuation runs a promptless root turn that delivers queued
// subagent completions to the model. It needs the root idle with no draft
// pending; while something blocks it — the root mid-turn, a half-typed root
// draft, a modal or menu open over the root's window, a session switch draining
// the old conversation off the update loop — the wake re-arms and keeps
// checking, so a completion can never strand behind a transient blocker.
func (m FSModel) startRootContinuation() (tea.Model, tea.Cmd) {
	root := m.sessions[0]
	if !root.agent.PendingSubagentWork() {
		return m, nil
	}
	rootActive := m.activeID() == rootSessionID
	draft := root.draft
	if rootActive {
		draft = m.textarea.Value()
	}
	// stateSwitchingSession blocks regardless of which window is active: a switch
	// runs on a background goroutine mutating the root agent's session id, and a
	// continuation turn started here would race it onto an abandoned transcript.
	blocked := root.events != nil || root.cancelTurn != nil ||
		strings.TrimSpace(draft) != "" || m.state == stateSwitchingSession ||
		m.host.owner() != nil || (rootActive && m.state != stateReady)
	if blocked {
		return m, m.scheduleAutoWake()
	}
	m.follow = true
	turnCtx, cancel := context.WithCancel(m.ctx)
	root.cancelTurn = cancel
	if rootActive {
		// No notice here: the "↳ … reported back" delivery line lands moments
		// later and is the single marker for arriving results.
		m.state = stateStreaming
		m.cur().cancelTurn = cancel
		m.cur().turnStart = time.Now()
	} else {
		root.state = stateStreaming
		root.turnStart = time.Now()
		root.activity = "continuing on subagent results"
	}
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runAgentTurn(root.agent, turnCtx, promptSpec{}, nil, rootSessionID))
}

// resetToRootSession stops every session's turn (a child prompted via the
// switcher runs on its own context, not the root turn's), collapses the
// switcher back to the root session, and — when clearAgentChildren — drops the
// agent-side child registry so retained histories are released. /clear passes
// true; the resume path passes false, because ResumeSession has already settled
// the outgoing children and rehydrated the resumed session's own, which a clear
// here would tear back down.
func (m *FSModel) resetToRootSession(clearAgentChildren bool) {
	m.stopAllSessions(clearAgentChildren)
	if clearAgentChildren {
		m.sessions[0].agent.ClearSubagents(m.ctx)
	}
	m.cur().items = nil
	m.cur().streaming = nil
	m.cur().lastTool = nil
	root := m.sessions[0]
	root.items, root.streaming, root.lastTool = nil, nil, nil
	// Choices are keyed by tool-call ordinal, so keeping them would re-apply this
	// conversation's expansions to unrelated calls in the next one.
	root.collapse.clear()
	root.events, root.cancelTurn, root.activity = nil, nil, ""
	root.draft = ""
	// An abandoned conversation's plan must not stay pinned over the next one.
	root.todos = nil
	root.historyStale = false
	m.planRestarting = false
	m.sessions = []*agentSession{root}
	m.sessionByID = map[string]*agentSession{rootSessionID: root}
	m.active = 0
	m.agent = root.agent
	m.switcherCursor = 0
	m.inAgentList = false
	m.idleRowsExpanded = false
	m.subBlocks = map[string]*subagentItem{}
	m.cur().events = nil
}

// confirmTakeoverSafe reports whether a permission prompt may take the footer
// right now without destroying an open modal's state.
func (m FSModel) confirmTakeoverSafe() bool {
	if m.host.owner() != nil {
		return false
	}
	switch m.footerState() {
	case stateReady, stateStreaming, stateToolExec:
		return true
	}
	return false
}

// nextConfirm shows the oldest queued permission request, or a question deferred
// behind the dialogs once none remain.
func (m FSModel) nextConfirm() (tea.Model, tea.Cmd) {
	if len(m.confirmQueue) == 0 {
		if m.pendingAsk != nil {
			ask := *m.pendingAsk
			m.pendingAsk = nil
			return m.showAsk(ask)
		}
		if m.pendingPlan != nil {
			plan := *m.pendingPlan
			m.pendingPlan = nil
			return m.showPlan(plan)
		}
		// No modal left: the footer is free, so drain a viewed session's queue
		// that a just-closed dialog had blocked (drainQueue no-ops unless the
		// viewed session is idle and ready).
		return m.drainQueue(nil)
	}
	next := m.confirmQueue[0]
	m.confirmQueue = m.confirmQueue[1:]
	return m.showConfirm(next)
}

// showAsk takes the footer for a question from the root turn.
func (m FSModel) showAsk(msg AskUserRequestMsg) (tea.Model, tea.Cmd) {
	// A prior channel still waiting (a deny-feedback prompt this question
	// preempts) gets a default answer, whatever happens below: dropping it would
	// strand its goroutine and the confirm it feeds. Buffered, never blocks.
	if m.askResponseCh != nil {
		m.askResponseCh <- AskAnswer{}
	}
	m.resetAsk()
	if alreadyResolved(msg.Done) {
		msg.Response <- AskAnswer{}
		return m.nextConfirm()
	}
	// The prompt owns the keyboard now; a transcript search left open during the
	// turn would silently swallow its keys.
	m.closeSearch()
	// Leave the agent list so ↑/↓/enter drive the question, not the switcher.
	m.inAgentList = false
	m.state = stateAskUser
	m.askSession = rootSessionID
	m.askQuestion = msg.Question
	m.askHeader = msg.Header
	m.askOptions = msg.Options
	m.askMultiSelect = msg.MultiSelect
	m.askResponseCh = msg.Response
	m.askDone = msg.Done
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
}

// denyQueuedConfirms fails queued requests closed — all of them, or only one
// session's — when their turns are being interrupted. Result channels are
// buffered, so replying to a requester that already gave up on its context
// never blocks.
func (m *FSModel) denyQueuedConfirms(session string) {
	kept := m.confirmQueue[:0]
	for _, q := range m.confirmQueue {
		if session == "" || q.Session == session {
			q.Result <- ConfirmResult{Allowed: false}
			continue
		}
		kept = append(kept, q)
	}
	m.confirmQueue = slices.Clip(kept)
	if len(m.confirmQueue) == 0 {
		m.confirmQueue = nil
	}
}

// filterAllocations narrows allocationListAll by a case-insensitive substring on
// the allocation name and rebuilds the picker rows.
func (m *FSModel) filterAllocations() {
	if m.allocationPicker.query() == "" {
		m.allocationList = m.allocationListAll
	} else {
		lower := strings.ToLower(m.allocationPicker.query())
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

// clearSelection drops any active mouse selection; the transcript changed, so a
// selection anchored to old line indices would highlight the wrong text.
func (m *FSModel) clearSelection() {
	m.selecting = false
	m.selShown = false
	m.selInput = false
}

// appendStreamTo grows a session's in-flight assistant message; only the
// viewed session marks the markdown dirty (background text renders on
// finalize or switch-in).
func (m *FSModel) appendStreamTo(s *agentSession, chunk string) {
	m.finalizeThinkingFor(s)
	if s.streaming == nil {
		s.streaming = &assistantItem{model: s.agent.Model(), streaming: true}
		s.items = append(s.items, s.streaming)
		s.assistantOpen = true
	}
	s.streaming.raw += chunk
	if s == m.cur() {
		m.mdDirty = true
	}
}

func (m *FSModel) appendReasoningTo(s *agentSession, chunk string) {
	if s.thinking == nil || !s.thinking.streaming {
		started := s.requestStart
		if started.IsZero() {
			started = time.Now()
		}
		// A thought directly under a finished one continues it (a hidden
		// TodoWrite is all that sat between them), the way a replay merges them.
		if n := len(s.items); n > 0 {
			if prev, ok := s.items[n-1].(*thinkingItem); ok && !prev.streaming {
				prev.streaming = true
				prev.started = started
				prev.raw += "\n\n"
				s.thinking = prev
			}
		}
		if s.thinking == nil || !s.thinking.streaming {
			s.thinking = &thinkingItem{streaming: true, started: started}
			s.items = append(s.items, s.thinking)
		}
	}
	s.thinking.raw += chunk
	if s == m.cur() {
		m.mdDirty = true
	}
}

func (m *FSModel) finalizeThinkingFor(s *agentSession) {
	if s.thinking == nil || !s.thinking.streaming {
		return
	}
	s.thinking.streaming = false
	s.thinking.duration += time.Since(s.thinking.started)
	renderThinking(s.thinking, m.contentWidth())
	s.requestStart = time.Now()
}

func renderThinking(t *thinkingItem, w int) {
	raw := strings.TrimSpace(t.raw)
	if raw == "" {
		t.rendered = ""
		return
	}
	w = max(w-thinkingIndent, 1)
	if t.streaming {
		t.rendered = renderThinkingUncached(raw, w)
		return
	}
	t.rendered = RenderThinking(raw, w)
}

func (m *FSModel) closeThinkingFor(s *agentSession) {
	m.finalizeThinkingFor(s)
	s.thinking = nil
}

// renderAssistant (re)renders an assistant message's markdown at width w.
func renderAssistant(a *assistantItem, w int) {
	if a.raw == "" {
		a.rendered = ""
		return
	}
	if a.streaming {
		// Uncached: every 30ms tick renders a strictly-longer prefix that is
		// never asked for again, and caching them would evict the finalized
		// messages the cache exists for.
		a.rendered = renderMarkdownUncached(a.raw, w)
		return
	}
	a.rendered = RenderMarkdown(a.raw, w)
}

// refreshStreaming re-renders only the in-flight assistant message.
func (m *FSModel) refreshStreaming() {
	s := m.cur()
	if s.streaming != nil {
		renderAssistant(s.streaming, m.contentWidth())
	}
	if s.thinking != nil && s.thinking.streaming {
		renderThinking(s.thinking, m.contentWidth())
	}
}

// discardStreamingFor drops the in-flight assistant message without finalizing
// it, so a response the connection cut short leaves nothing behind for the
// replacement to duplicate.
func (m *FSModel) discardStreamingFor(s *agentSession) {
	if s.thinking != nil {
		s.items = dropItemFrom(s.items, s.thinking)
		s.thinking = nil
		if s == m.cur() {
			m.mdDirty = true
		}
	}
	if s.streaming == nil {
		return
	}
	s.items = dropItemFrom(s.items, s.streaming)
	s.streaming = nil
	s.assistantOpen = false
	if s == m.cur() {
		m.mdDirty = true
	}
}

func (m *FSModel) finalizeStreaming() { m.finalizeStreamingFor(m.cur()) }

func (m *FSModel) finalizeStreamingFor(s *agentSession) {
	m.closeThinkingFor(s)
	if s.streaming == nil {
		return
	}
	if strings.TrimSpace(s.streaming.raw) == "" {
		// Drop an empty streaming placeholder so it leaves no blank block.
		s.items = dropItemFrom(s.items, s.streaming)
		s.streaming = nil
		return
	}
	s.streaming.streaming = false
	renderAssistant(s.streaming, m.contentWidth())
	s.producedText = true
	s.streaming = nil
}

// reflowMarkdown re-renders every assistant message at the current width, so a
// resize — or the first size after a resumed session was seeded at the fallback
// width — rewraps the transcript to fill the window.
func (m *FSModel) reflowMarkdown() {
	w := m.contentWidth()
	for _, it := range m.cur().items {
		switch v := it.(type) {
		case *assistantItem:
			renderAssistant(v, w)
		case *thinkingItem:
			renderThinking(v, w)
		case *toolGroupItem:
			for _, mem := range v.members {
				if th, ok := mem.(*thinkingItem); ok {
					renderThinking(th, w)
				}
			}
		}
	}
}

func dropItemFrom(items []transcriptItem, target transcriptItem) []transcriptItem {
	out := items[:0:0]
	for _, it := range items {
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

func (m *FSModel) addNotice(text string, style lipgloss.Style) {
	m.addNoticeTo(m.cur(), text, style)
}

func (m *FSModel) addNoticeTo(s *agentSession, text string, style lipgloss.Style) {
	s.items = append(s.items, &noticeItem{text: text, style: style, local: true})
}

// armTick schedules a markdown batch tick if one isn't already pending.
func (m *FSModel) armTick() tea.Cmd {
	if m.tickArmed {
		return nil
	}
	m.tickArmed = true
	return tea.Tick(m.mdTickInterval(), func(time.Time) tea.Msg { return fsBatchTickMsg{} })
}

const (
	mdTickFloor   = 30 * time.Millisecond
	mdTickCeiling = 250 * time.Millisecond
)

// mdTickInterval slows the repaint cadence for a message glamour cannot
// re-render within one tick. Every repaint re-renders the whole in-flight
// message, so a fixed floor would queue renders faster than they complete.
func (m *FSModel) mdTickInterval() time.Duration {
	return min(max(mdTickFloor, 3*m.mdCost), mdTickCeiling)
}

// setVerbose applies one detail level to every session. ctrl+o is a mode, not a
// per-block toggle, so it drops whatever blocks were clicked open.
func (m *FSModel) setVerbose(v bool) {
	m.verbose = v
	for _, s := range m.sessions {
		s.collapse.clear()
	}
}

// renderItemLines renders items to content lines with a blank separator between
// items, except before one that attaches to the item above it; owners maps each
// line to its item index (-1 for separators).
func renderItemLines(items []transcriptItem, width int) (lines []string, owners []int) {
	for i, it := range items {
		rendered := it.render(width)
		if len(rendered) == 0 {
			continue
		}
		if len(lines) > 0 && !attachesUp(it) {
			lines = append(lines, "")
			owners = append(owners, -1)
		}
		lines = append(lines, rendered...)
		for range rendered {
			owners = append(owners, i)
		}
	}
	return lines, owners
}

// repaintItem re-renders one item's lines in place — for the spinner-frame and
// action updates that arrive many times a second — instead of rebuilding the
// whole transcript. Reports false (caller rebuilds) when the item's line count
// changed or search highlighting needs a full pass.
func (m *FSModel) repaintItem(target transcriptItem) bool {
	if m.searching {
		return false
	}
	idx := slices.Index(m.cur().items, target)
	if idx < 0 {
		return false
	}
	start, end := -1, -1
	for i, o := range m.lineOwner {
		if o == idx {
			if start < 0 {
				start = i
			}
			end = i + 1
		} else if start >= 0 {
			break
		}
	}
	if start < 0 {
		return false
	}
	rendered := target.render(m.contentWidth())
	if len(rendered) != end-start {
		return false
	}
	m.writeContentLines(start, rendered)
	m.applyOverlays()
	return true
}

func (m *FSModel) writeContentLines(start int, rendered []string) {
	maxW := m.lineW()
	for i, ln := range rendered {
		m.plainFull[start+i] = ansi.Strip(ln)
		ln = ansi.Truncate(ln, maxW, "…")
		m.baseLines[start+i] = ln
		m.plainLines[start+i] = ansi.Strip(ln)
		m.lineLinks[start+i] = extractLinkSpans(ln)
	}
}

// repaintTail re-renders the live tail in place, sparing the transcript a
// rebuild per spinner tick. Reports false (caller rebuilds) when its line count
// changed; a stale tail is cheaper than rebuilding under an open search bar.
func (m *FSModel) repaintTail() bool {
	tail := m.tailLines(m.contentWidth(), m.tailStart)
	if len(tail) != len(m.tailRendered) || m.tailStart+len(tail) > len(m.baseLines) {
		return false
	}
	if len(tail) == 0 || m.searching || slices.Equal(tail, m.tailRendered) {
		return true
	}
	m.tailRendered = tail
	m.writeContentLines(m.tailStart, tail)
	m.applyOverlays()
	return true
}

// rebuild re-renders every transcript item into the viewport content, keeping
// the view pinned to the bottom when following the tail.
func (m *FSModel) rebuild() {
	s := m.cur()
	s.collapse.applyTo(s.items, !m.verbose)
	w := m.contentWidth()
	lines, owners := renderItemLines(m.cur().items, w)
	m.tailStart = len(lines)
	m.tailRendered = m.tailLines(w, m.tailStart)
	for range m.tailRendered {
		owners = append(owners, -1)
	}
	lines = append(lines, m.tailRendered...)
	m.lineOwner = owners
	m.baseLines = make([]string, len(lines))
	m.plainLines = make([]string, len(lines))
	m.plainFull = make([]string, len(lines))
	m.lineLinks = make([][]linkSpan, len(lines))
	m.writeContentLines(0, lines)
	m.refreshSearch()
	m.applyOverlays()
}

// rebuildAnchored rebuilds while holding the item at the top of the viewport in
// place. Every block changing height at once moves an absolute line offset onto
// unrelated content, so a scrolled-up reader keeps their place instead.
func (m *FSModel) rebuildAnchored() {
	anchor := -1
	for r := m.vp.YOffset(); !m.follow && r < len(m.lineOwner); r++ {
		if m.lineOwner[r] >= 0 {
			anchor = m.lineOwner[r]
			break
		}
	}
	m.rebuild()
	if anchor < 0 {
		return
	}
	if row := slices.Index(m.lineOwner, anchor); row >= 0 {
		m.vp.SetYOffset(row)
	}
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
				out[i] = highlightRanges(out[i], m.searchRanges[i], on, false)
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

// busy reports whether anything is running: a turn, a `!` shell command, or a
// blocking fetch. It drives the spinner tick and the terminal's progress bar.
func (m FSModel) busy() bool {
	switch m.footerState() {
	case stateShellExec, stateLoadingAllocations, stateLoadingModels,
		stateLoadingPrompt, stateLoadingSkills, stateSwitchingSession:
		return true
	}
	return m.anyAgentRunning()
}

// relayout keeps the viewport sized to whatever space the footer leaves.
func (m *FSModel) relayout() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	// A finishing child folds the list between keystrokes, so re-anchor where the
	// footer is drawn rather than at every mutation site.
	m.reanchorSwitcherCursor()
	// The pane's line cache and scroll clamp have to settle on the model, not on
	// the copy footerView renders from, or the plan is re-rendered every frame
	// and the scroll never sticks.
	if m.state == statePlanApprove {
		m.plan.render(m.width)
		m.plan.clampScroll(m.plan.budget(m.width, m.height))
		m.plan.setFeedbackWidth(m.width)
	}
	// A resize changes how settings rows wrap; re-measure before windowing.
	if m.state == stateSettings {
		m.refreshSettingsRows(m.width)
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
	// After the height, which the tail hangs from. Refreshed here so the dozens of
	// sites mutating the queue or the spinner need not each remember to.
	frozen := m.transcriptFrozen()
	off := m.vp.YOffset()
	if !m.repaintTail() {
		m.rebuild()
	}
	// While the settings menu (or the slash palette / @ picker) is up the transcript
	// is frozen: skip the bottom-pin so the growing footer covers the bottom rows
	// without scrolling the chat the user was reading. Pinning resumes on close.
	switch {
	case frozen:
		// The refresh above pushes content through applyOverlays, which pins the
		// bottom itself; put the offset back so a spinner tick can't unfreeze it.
		m.vp.SetYOffset(off)
	case m.follow:
		m.vp.GotoBottom()
	}
}

// transcriptFrozen reports whether an overlay owns the screen, so the transcript
// must not auto-scroll while you work in it. The live conversation (including
// `!` shell exec) and the agent-driven prompts (ask, confirm) keep the default
// bottom-pin so recent output stays in view; the slash palette / @ file picker
// freeze since they grow the footer as you type in stateReady, and the plan pane
// freezes because it covers the transcript entirely.
func (m FSModel) transcriptFrozen() bool {
	if m.host.owner() != nil || m.paletteActive() || m.atPickerActive() || m.emojiPickerActive() {
		return true
	}
	switch m.footerState() {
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

func (m FSModel) lineW() int { return lineWidth(m.width) }

func lineWidth(width int) int {
	if width < 2 {
		return 1
	}
	return width - 1
}

func (m *FSModel) releaseTurn() {
	if m.cur().cancelTurn != nil {
		m.cur().cancelTurn()
		m.cur().cancelTurn = nil
	}
}

// cancelOutgoingTurns interrupts every session's in-flight turn so a pending
// session switch's WaitForTurn returns promptly instead of waiting out the whole
// turn. The view is left intact until the switch commits (its result handler
// runs the destructive reset), so a refused switch loses only the turn — the
// same trade the synchronous resume path made before the switch moved off the
// update loop.
func (m *FSModel) cancelOutgoingTurns() {
	for _, s := range m.sessions {
		if s.cancelTurn != nil {
			s.cancelTurn()
			s.cancelTurn = nil
		}
		s.events = nil
	}
}

func (m FSModel) interruptTurn() (tea.Model, tea.Cmd) {
	// Only the root owns a goal: stopping a child leaves it running. Read before
	// releaseTurn, which cancels the turn and settles the status this reports on.
	goalPausing := m.activeID() == rootSessionID && m.sessions[0].agent.GoalStatus().Active
	rearm := m.denyInterruptedConfirms()
	m.releaseTurn()
	m.finalizeStreaming()
	m.cur().events = nil
	m.cur().turnStart = time.Time{}
	// Clear the session snapshot too: the event handlers guard on s.events, so a
	// stale value would let the cancelled turn's late events back in and keep
	// anyAgentRunning (the spinner) armed forever.
	s := m.activeSession()
	s.events = nil
	s.cancelTurn = nil
	s.state = stateReady
	s.activity = ""
	// The end event will never arrive, and an unfinished block renders as
	// permanently running inside its rollup.
	if s.lastTool != nil && !s.lastTool.done {
		s.lastTool.result = "(interrupted)"
		s.lastTool.isError = true
		s.lastTool.done = true
	}
	s.lastTool = nil
	if s.id == rootSessionID {
		m.markSubagentsInterrupted(false)
		// A question deferred behind a dialog belongs to the root turn just
		// stopped; drop it so nextConfirm below doesn't resurrect it (its callback
		// already unblocked via the cancelled turn's context).
		m.pendingAsk = nil
		m.pendingPlan = nil
		m.planRestarting = false
	}
	m.state = stateReady
	m.textarea.Focus()
	// With nothing queued, restore the interrupted message for editing;
	// restoring it over queued text would revive a stale prompt in place of
	// the user's newest intent. Queued messages survive the interrupt and
	// submit as the next turn via nextConfirm's drain — Esc stops the turn in
	// flight, not the messages waiting behind it (↑ recalls those instead).
	if len(m.cur().queued) == 0 {
		m.restoreLastSent(m.cur().lastSent)
	}
	notice := "  (interrupted)"
	if goalPausing {
		notice += " — goal paused; /goal resume or send a prompt to continue"
	}
	m.addNotice(notice, dimStyle)
	m.rebuild()
	// A surviving background child's request may still be queued; show it.
	model, cmd := m.nextConfirm()
	// Said out loud rather than inferred from the cancel above: a client cancels
	// the turn context when a turn ends normally too, and a daemon reading that
	// as intent stops the goal after every turn. Not the typed-command path —
	// the notice is this pause's record, so it must not echo an invocation
	// nobody typed.
	return model, tea.Batch(rearm, cmd, m.pauseGoalCmd(goalPausing))
}

// pauseGoalCmd asks the session to pause its goal, reporting only a failure: the
// interrupt notice has already said what happened.
func (m FSModel) pauseGoalCmd(pausing bool) tea.Cmd {
	if !pausing {
		return nil
	}
	agent := m.sessions[0].agent
	return func() tea.Msg {
		if _, err := agent.GoalCommand("pause"); err != nil {
			return AmbientNoticeMsg{Text: "Could not pause the goal: " + err.Error(), Warn: true}
		}
		return nil
	}
}

// denyInterruptedConfirms fails the queued requests whose owners this
// interrupt actually stops: the active session's turn and the inline children
// riding it. Every other session keeps its request for replay — denying those
// would reject commands the user never saw from agents that were not
// interrupted. A parked request is only ever re-armed by showConfirm, so
// dropping one without showing it must re-arm its session's event pump.
func (m *FSModel) denyInterruptedConfirms() tea.Cmd {
	kept := m.confirmQueue[:0]
	var cmds []tea.Cmd
	for _, q := range m.confirmQueue {
		if !m.stoppedByInterrupt(q.Session) {
			kept = append(kept, q)
			continue
		}
		q.Result <- ConfirmResult{Allowed: false}
		if s := m.sessionByID[q.Session]; q.Agent == "" && q.Session != m.activeID() && s != nil && s.events != nil {
			cmds = append(cmds, readNextAgentEvent(s.events, q.Session))
		}
	}
	m.confirmQueue = slices.Clip(kept)
	if len(m.confirmQueue) == 0 {
		m.confirmQueue = nil
	}
	return tea.Batch(cmds...)
}

// stoppedByInterrupt reports whether interrupting the active session's turn
// also stops the session owning a queued request. Interrupting the root stops
// the inline children riding its turn, but not the detached background ones,
// nor a child running a turn of its own.
func (m *FSModel) stoppedByInterrupt(session string) bool {
	if session == m.activeID() {
		return true
	}
	if m.activeID() != rootSessionID {
		return false
	}
	s := m.sessionByID[session]
	if s == nil {
		return true
	}
	return !s.background && s.events == nil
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

func (m FSModel) startTurn(echoUser string, prompt promptSpec, images []ImageAttachment) (tea.Model, tea.Cmd) {
	if echoUser != "" {
		m.cur().items = append(m.cur().items, &userItem{text: echoUser, who: m.agent.Username()})
		m.cur().assistantOpen = false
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
	s := m.cur()
	s.cancelTurn = cancel
	s.taskRunning = false
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runAgentTurn(m.agent, turnCtx, prompt, images, s.id))
}

// steerCurrent delivers text into the viewed session's running turn. A turn
// that ended between the keypress and the call reports no delivery, so the text
// falls back to the queue rather than being dropped on the race.
func (m FSModel) steerCurrent(text string) (tea.Model, tea.Cmd) {
	m.idleGen++
	s := m.cur()
	delivered, err := m.agent.Steer(m.ctx, text)
	if err != nil {
		// The text still runs after the turn: a failed delivery must not be the
		// one way typing during a turn loses what was typed.
		m.addNotice("Error: "+err.Error(), errorStyle)
		s.queued = append(s.queued, text)
		m.rebuild()
		return m, nil
	}
	if !delivered {
		s.queued = append(s.queued, text)
		return m, nil
	}
	s.lastSent = text
	s.items = append(s.items, &userItem{text: text, who: m.agent.Username()})
	s.assistantOpen = false
	m.follow = true
	m.rebuild()
	return m, nil
}

// startShell echoes and runs a `!` shell command locally; RunShellCommand records
// it and its output into the conversation for the agent's next turn.
func (m FSModel) startShell(command string) (tea.Model, tea.Cmd) {
	m.cur().items = append(m.cur().items, &shellEchoItem{command: command})
	m.follow = true
	m.state = stateShellExec
	m.shellCommand = command
	m.shellGen++
	m.cur().turnStart = time.Now()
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
	m.cur().turnStart = time.Time{}
}

// readOnlySlashCommands lists slash commands that only display information and
// never mutate session state, so they can run immediately during a turn instead
// of being queued. Commands not in this set (e.g. /model, /clear, /compact)
// affect the in-flight turn and must wait for it to finish.
var readOnlySlashCommands = map[string]bool{
	"cost":    true,
	"status":  true,
	"help":    true,
	"diff":    true,
	"version": true,
}

type skillsCommandResultMsg struct {
	args   string
	result string
	err    error
}

func runSkillsCommandCmd(ctx context.Context, agent AgentRunner, args string) tea.Cmd {
	return func() tea.Msg {
		result, err := agent.HandleSlashCommand(ctx, "skills", args)
		return skillsCommandResultMsg{args: args, result: result, err: err}
	}
}

type clearCommandResultMsg struct {
	result string
	err    error
}

// runClearCommandCmd runs /clear off the update loop: it claims a fresh
// session lease (fsync'd file I/O) and waits out detached children, either of
// which would freeze the UI on the last painted frame.
func runClearCommandCmd(ctx context.Context, agent AgentRunner, args string) tea.Cmd {
	return func() tea.Msg {
		result, err := agent.HandleSlashCommand(ctx, "clear", args)
		return clearCommandResultMsg{result: result, err: err}
	}
}

type resumeSessionResultMsg struct {
	sel      SessionInfo
	prevMode string
	err      error
}

// runResumeSessionCmd loads the picked session off the update loop: the switch
// waits out the outgoing conversation's turn and children and moves the lease
// claim. resumeSelected has already cancelled the outgoing turn, so the wait is
// bounded by its unwind rather than the whole in-flight turn.
func runResumeSessionCmd(ctx context.Context, agent AgentRunner, sel SessionInfo, prevMode string) tea.Cmd {
	return func() tea.Msg {
		return resumeSessionResultMsg{sel: sel, prevMode: prevMode, err: agent.ResumeSession(ctx, sel.Id)}
	}
}

func (s *agentSession) releaseCompact() {
	if s.compactCancel != nil {
		s.compactCancel()
		s.compactCancel = nil
	}
}

// abortCompaction stops a session's compaction wherever the session is being
// torn down or interrupted, so the request cannot outlive the UI that started
// it and land on history the user believes is settled.
func (s *agentSession) abortCompaction() {
	s.releaseCompact()
	if s.compaction != nil {
		s.compaction.cancel()
		s.compaction = nil
	}
}

func (m *FSModel) cancelCompaction() {
	m.cur().abortCompaction()
	m.rebuild()
}

type compactCommandResultMsg struct {
	item      *compactItem
	session   string
	result    string
	compacted bool
	err       error
}

func runCompactCommandCmd(ctx context.Context, agent AgentRunner, args, session string, item *compactItem) tea.Cmd {
	return func() tea.Msg {
		result, compacted, err := agent.CompactConversation(ctx, args)
		return compactCommandResultMsg{item: item, session: session, result: result, compacted: compacted, err: err}
	}
}

// runReadOnlyCommand executes a read-only slash command immediately, displaying
// its result as a notice. It must not be called for commands that mutate state.
func (m FSModel) runReadOnlyCommand(cmdName, cmdArgs string) (tea.Model, tea.Cmd) {
	result, err := m.agent.HandleSlashCommand(m.ctx, cmdName, cmdArgs)
	if err != nil {
		m.addNotice("Error: "+err.Error(), errorStyle)
		m.rebuild()
		return m, nil
	}
	m.addNotice(result, lipgloss.NewStyle())
	m.rebuild()
	return m, nil
}

func (m FSModel) submitMessage(text string) (tea.Model, tea.Cmd) {
	m.idleGen++
	// A leading `!` is always shell mode, never a message to the model; a bare `!`
	// (empty command) is a no-op, matching the shell-mode hint shown while typing.
	if strings.HasPrefix(text, "!") {
		command, ok := parseShellCmd(text)
		if !ok {
			return m, nil
		}
		return m.startShell(command)
	}
	m.cur().lastSent = text
	if cmdName, cmdArgs, isSlash := SplitSlashInvocation(text); isSlash {
		switch {
		case cmdName == "model" && cmdArgs == "":
			m.pickerForSubagent = false
			return m.openModelPicker(false)
		case cmdName == "allocation" && cmdArgs == "":
			return m.openAllocationPicker()
		case cmdName == "resume":
			// Saved sessions belong to the root agent; a child viewed in the
			// switcher must never adopt one (it would append its transcript to
			// the saved session's file).
			m.sessionPicker = newSessionPicker(m.sessions[0].agent.ResumableSessions(), m.workspace)
			m.textarea.Blur()
			m.state = stateSessionSelect
			return m, nil
		case cmdName == "mcp" && cmdArgs == "":
			m.host.open(newMCPSurface(m.ctx, m.agent))
			m.textarea.Blur()
			return m, nil
		case cmdName == "hooks" && cmdArgs == "":
			// Bare /hooks opens the read-only browser; trust|reload mutate config
			// and stay on the slash-handler path below.
			m.host.open(newHooksSurface(m.agent))
			m.textarea.Blur()
			return m, nil
		case cmdName == "settings":
			m.enterSettings()
			return m, nil
		case cmdName == "effort" && cmdArgs == "":
			m.enterEffort()
			return m, m.armEffortWave()
		case cmdName == "auth":
			return m.handleAuthCommand(cmdArgs)
		case cmdName == "remote-control" || cmdName == "rc":
			return m.handleRemoteCommand(cmdArgs)
		case cmdName == "goal":
			return m.handleGoalCommand(cmdArgs)
		case cmdName == "plan":
			return m.runPlanCommand(cmdArgs)
		}

		// Checked before MCP prompts so an mcp__-named user command stays reachable.
		if prompt, problem, ok := slashPromptSpec(m.agent, text); ok {
			if problem != "" {
				m.addNotice(problem, errorStyle)
				m.rebuild()
				return m, nil
			}
			return m.startTurn(slashInvocationText(cmdName, cmdArgs), prompt, nil)
		}

		// MCP prompt command: render it server-side, then run it as a turn.
		if strings.HasPrefix(cmdName, "mcp__") {
			m.textarea.Blur()
			m.state = stateLoadingPrompt
			m.mcpPromptGen++
			return m, tea.Batch(m.spinner.Tick, fetchMCPPromptCmd(m.ctx, m.agent, cmdName, cmdArgs, m.mcpPromptGen))
		}

		target := m.cur()
		if cmdName == "clear" {
			// /clear wipes the whole conversation and the UI resets to the root
			// window, so it must act on the root agent even from a child window.
			target = m.session(rootSessionID)
		}
		if target.turnInFlight() {
			// Commands that mutate session state block on the agent's turn, and
			// waiting for it here would freeze the whole UI — including the
			// permission prompt that turn may be about to raise.
			m.addNotice(target.name+" is still working; wait for its turn to finish.", dimStyle)
			m.rebuild()
			return m, nil
		}
		if cmdName == "skills" {
			m.textarea.Blur()
			m.state = stateLoadingSkills
			return m, tea.Batch(m.spinner.Tick, runSkillsCommandCmd(m.ctx, target.agent, cmdArgs))
		}
		if cmdName == "compact" {
			// Summarization is a full model round trip; running it here would
			// freeze the UI on the last painted frame until it returns. The
			// composer stays live so the next prompt can queue behind it.
			ctx, cancel := context.WithCancel(m.ctx)
			target.compactCancel = cancel
			target.compaction = &compactItem{start: time.Now(), spinnerFrame: m.blockSpinnerFrame()}
			// Echoed like a turn's prompt: the progress block alone leaves no
			// record of what was asked for once it closes out.
			target.items = append(target.items,
				&userItem{text: slashInvocationText(cmdName, cmdArgs), who: m.agent.Username()},
				target.compaction)
			target.assistantOpen = false
			m.follow = true
			m.rebuild()
			return m, tea.Batch(m.spinner.Tick, runCompactCommandCmd(ctx, target.agent, cmdArgs, target.id, target.compaction))
		}
		if cmdName == "clear" {
			// Clearing claims a fresh session lease and waits out detached
			// children; run it off the update loop like /compact, or the UI
			// freezes on the last painted frame until they unwind.
			m.textarea.Blur()
			m.state = stateSwitchingSession
			return m, tea.Batch(m.spinner.Tick, runClearCommandCmd(m.ctx, target.agent, cmdArgs))
		}
		result, err := target.agent.HandleSlashCommand(m.ctx, cmdName, cmdArgs)
		if err != nil {
			m.addNotice("Error: "+err.Error(), errorStyle)
			m.rebuild()
			return m, nil
		}
		m.agent.RecordCommandOutput(cmdName, cmdArgs, result)
		m.addNotice(result, lipgloss.NewStyle())
		m.rebuild()
		return m, clearStrayWrites()
	}

	images := m.takeImages(text)
	// Keep any placeholder still referenced by ANY session's live input, stowed
	// draft, or queue — pruning against only this window's would silently drop a
	// pending image paste sitting in another window's draft.
	keep := []string{m.textarea.Value()}
	for _, s := range m.sessions {
		keep = append(keep, s.draft)
		keep = append(keep, s.queued...)
	}
	m.pruneImages(keep...)
	return m.startTurn(linkifyImagePlaceholders(text, images), promptSpec{text: text}, images)
}

func slashPromptSpec(agent AgentRunner, text string) (promptSpec, string, bool) {
	name, args, ok := SplitSlashInvocation(text)
	if !ok || !agent.HasSlashPrompt(name) {
		return promptSpec{}, "", false
	}
	if err := agent.ValidateSlashPrompt(name, args); err != nil {
		return promptSpec{}, err.Error(), true
	}
	if next, _, stacked := SplitSlashInvocation(args); stacked && agent.HasSlashPrompt(next) {
		problem := fmt.Sprintf("Stacking multiple skill or command invocations is not supported: /%s cannot be an argument to /%s; send them as separate messages.", next, name)
		return promptSpec{}, problem, true
	}
	resolve := func(ctx context.Context) string {
		if prompt, resolved := agent.ResolveSkill(ctx, name, args); resolved {
			return prompt
		}
		prompt, _ := agent.ResolveCustomCommand(ctx, name, args)
		return prompt
	}
	return promptSpec{text: text, resolve: resolve}, "", true
}

func slashInvocationText(name, args string) string {
	if args == "" {
		return "/" + name
	}
	return "/" + name + " " + args
}

func (m FSModel) drainQueue(cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	var model tea.Model = m
	for {
		step, ok := model.(FSModel)
		if !ok || step.state != stateReady || step.host.owner() != nil || step.cur().turnInFlight() || len(step.cur().queued) == 0 {
			break
		}
		next := step.cur().queued[0]
		step.cur().queued = step.cur().queued[1:]
		var cmd tea.Cmd
		model, cmd = step.submitMessage(next)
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
	m.seedHistoryInto(m.cur(), items)
}

// seedHistoryInto seeds the session named rather than the one on screen: a peer
// can rewrite the main conversation while a subagent window is open over it.
func (m *FSModel) seedHistoryInto(s *agentSession, items []HistoryItem) {
	seeded := buildTranscriptItems(items, s.agent.Model(), s.agent.Username(), m.contentWidth(), m.workspace, m.isPlanFile)
	s.items = append(s.items, seeded...)
	s.lastTool = nil
	s.assistantOpen = assistantOpenAfter(s.items)
	if todos, ok := todosFromHistory(items); ok {
		s.todos = todos
	}
}

// assistantOpenAfter reports whether the transcript's tail is inside an
// assistant section (a header has rendered since the last user message).
func assistantOpenAfter(items []transcriptItem) bool {
	for _, it := range slices.Backward(items) {
		switch it.(type) {
		case *userItem:
			return false
		case *assistantItem, *turnHeaderItem:
			return true
		}
	}
	return false
}

// buildTranscriptItems converts a conversation into transcript items, shared by
// live resume (seedHistory) and the read-only preview so the two can't diverge.
func buildTranscriptItems(items []HistoryItem, model, who string, width int, workspace string, isPlanFile func(string) bool) []transcriptItem {
	var out []transcriptItem
	open := false
	// Tool blocks awaiting their results, in call order — including a hidden
	// AskUserQuestion's answer block. A batch emits N tool_calls then N
	// tool_results in the same order, so results pair positionally (FIFO); a
	// single cursor (or skipping the hidden call) would bind a result to the wrong
	// block and mis-attribute one subagent's report — or the user's answer — to
	// another.
	var pending []transcriptItem
	for _, it := range items {
		switch it.Kind {
		case "user":
			if isRecordedBlock(it.Text) {
				continue
			}
			open = false
			out = append(out, &userItem{text: it.Text, who: who, fromMain: it.FromMain})
		case "plan_view":
			// The record names the plan file rather than carrying the plan, so the
			// session reads it and this renders what the file says now. A plan the
			// user has since deleted leaves the invocation and its path, which is
			// the truth of it.
			open = false
			out = append(out, &userItem{text: it.ToolName, who: who},
				&commandAnswerItem{text: planAnswerLine(it.ToolName, it.Text, width), style: dimStyle})
			if it.PlanBody != "" {
				out = append(out, &planItem{plan: it.PlanBody})
			}
		case "goal_progress":
			// The loop's own step, filed by the session; live it arrived on the
			// event feed and rendered the same way.
			if it.Goal != nil {
				open = false
				out = append(out, &goalProgressItem{msg: *it.Goal})
			}
		case "goal_view":
			// The answer is the record: what /goal said when it was run, under the
			// invocation that ran it.
			open = false
			out = append(out, &userItem{text: it.ToolName, who: who},
				&commandAnswerItem{text: it.Text, style: lipgloss.NewStyle()})
		case "notice":
			// The recorded notice carries the whole report because the model reads
			// it; the child's own Task block is the transcript's record of it.
			if n := parseSubagentNotice(it.Text); n != nil {
				if !n.silent {
					out = append(out, &noticeItem{text: subagentDeliveryLine(n.description, n.id, "", n.preview, n.interim), detail: n.body, style: plainStyle})
				}
				continue
			}
			out = append(out, &noticeItem{text: "  " + strings.ReplaceAll(it.Text, "\n", "\n  "), style: dimStyle})
		case "thinking":
			out = appendThinking(out, &thinkingItem{raw: it.Text}, width)
		case "assistant":
			if strings.TrimSpace(it.Text) == interruptedMarker {
				// Filed as the assistant's, but a status the harness wrote when the
				// turn was cut short, so it reads as one rather than as an answer.
				out = append(out, &noticeItem{text: "  " + strings.Trim(it.Text, "[]"), style: dimStyle})
				continue
			}
			open = true
			a := &assistantItem{model: model, raw: it.Text}
			a.rendered = RenderMarkdown(it.Text, width)
			out = append(out, a)
		case "tool_call":
			if it.ToolName == "TodoWrite" {
				// No block, but the result still needs a slot so later ones pair correctly.
				pending = append(pending, &toolItem{})
				continue
			}
			if it.ToolName == "ExitPlanMode" {
				// The plan is the whole argument, so it rebuilds as the block the
				// live prompt showed rather than as a question-and-answer pair.
				pending = append(pending, &toolItem{})
				out = append(out, &planItem{plan: planFromArgs(it.ToolArgs)})
				continue
			}
			if hiddenTranscriptTool(it.ToolName) {
				// The answer arrives in the following tool_result; reserve a queue
				// slot so a mixed batch's later results still pair correctly.
				blk := &askAnswerItem{question: askQuestionFromArgs(it.ToolArgs)}
				out = append(out, blk)
				pending = append(pending, blk)
				continue
			}
			if !open {
				out = append(out, &turnHeaderItem{model: model})
				open = true
			}
			if it.ToolName == "Task" {
				// Rebuild the live Task widget rather than dumping the raw
				// call (whose args carry the whole prompt).
				desc, agentType := taskCallFromArgs(it.ToolArgs)
				blk := &subagentItem{description: sanitizeLabel(desc), agentType: agentTypeLabel(agentType), done: true}
				out = append(out, blk)
				pending = append(pending, blk)
				continue
			}
			t := &toolItem{name: it.ToolName, args: it.ToolArgs, startLine: DiffStartLine(workspace, it.ToolName, it.ToolArgs), planFile: planFileEdit(it.ToolName, it.ToolArgs, isPlanFile)}
			out = appendToolBlock(out, t)
			pending = append(pending, t)
		case "tool_result":
			if len(pending) == 0 {
				continue
			}
			switch b := pending[0].(type) {
			case *askAnswerItem:
				b.answer = it.Text
			case *subagentItem:
				if strings.HasPrefix(it.Text, backgroundStartedPrefix) {
					// The call detached: the child's record is its launch notice
					// (plus the completion notice further down the history), not
					// a Task block frozen on the detachment text.
					out = replaceWithBackgroundLaunch(out, b)
					break
				}
				b.summary = sanitizeLabel(firstNonEmptyLine(it.Text, 60))
			case *toolItem:
				b.result = it.Text
				b.done = true
				// History records no error flag, so the same text the live path
				// reads is the only record a rebuild has. The name comes off the
				// block: a tool_result item carries none.
				b.isError = resultFailed(b.name, it.Text)
			}
			pending = pending[1:]
		}
	}
	return out
}

// backgroundStartedPrefix opens the tool result a backgrounded Task call
// returns; it must match the detachment notice subagent.go writes.
const backgroundStartedPrefix = "Started background subagent"

// interruptedMarker is the assistant message the agent files when the user
// stops a turn; it must match the text agent.go writes.
const interruptedMarker = "[Request interrupted by the user.]"

// replaceWithBackgroundLaunch swaps a replayed Task block for a launch row,
// folding it into the preceding group so a batch of detached spawns rebuilds as
// the one tree the live path drew.
func replaceWithBackgroundLaunch(out []transcriptItem, blk *subagentItem) []transcriptItem {
	for i, item := range slices.Backward(out) {
		if item != transcriptItem(blk) {
			continue
		}
		row := subagentLaunchRow{description: blk.description}
		if i > 0 {
			if group, ok := out[i-1].(*subagentLaunchItem); ok {
				group.rows = append(group.rows, row)
				return append(out[:i], out[i+1:]...)
			}
		}
		out[i] = &subagentLaunchItem{rows: []subagentLaunchRow{row}}
		return out
	}
	return out
}
