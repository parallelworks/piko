package tui

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/ai/chats"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// FSModel is pw code's alt-screen UI, owning a scrollable transcript instead of scrollback.
type FSModel struct {
	composer
	client *parallelworks.Client
	// catalog is the last fetched model list, which the model pickers open on; emptied on re-auth.
	catalog *modelCatalog

	ctx        context.Context
	banner     string
	workspace  string
	isPlanFile func(string) bool

	state agentState
	host  surfaceHost

	// Transcript and turn state live on agentSession, viewed or not; cur() is the viewed one.
	sessions       []*agentSession // the root first, then subagents
	sessionByID    map[string]*agentSession
	active         int                      // index into sessions of the viewed session
	switcherCursor int                      // caret row in the agent list
	inAgentList    bool                     // cursor is in the agent list (↑/↓ move the caret, not the input)
	subBlocks      map[string]*subagentItem // per-subagent Done block appended to the root transcript
	follow         bool
	verbose        bool // ctrl+o: every tool block and rollup renders expanded
	reduceMotion   bool // cached, so the spinner line reads no preference per frame
	mdDirty        bool
	mdCost         time.Duration // how long the last streaming repaint took, which paces the next tick
	tickArmed      bool
	reseedPending  bool // a viewed child acted; reseed its transcript on the next spinner tick

	hookStatus        string // "Running <event> hook…" while a sync hook dispatch is in flight
	idleGen           int    // invalidates armed idle_prompt notifications once anything happens
	repaintedThisTurn bool   // whether this turn already forced a stray-write repaint
	todosHidden       bool   // ctrl+t collapsed the pinned todo panel
	// hiddenSessions are the sessions h took out of the agents list; opening
	// one puts it back, and nothing saves the set.
	hiddenSessions map[string]bool
	// detach is an archive or delete of the session this window was in, run
	// once the switch to a blank session lands.
	detach *agentCenterDetachMsg
	// worktree is the checkout a pick of a new worktree's session is opening,
	// named to the user if the switch fails, as Codex does.
	worktree string
	// openAgents is the agentsKeymap open_agents binding, unbound by default.
	openAgents key.Binding
	// sessionWorkspace is where the root session runs, which a resume can move
	// away from the launch workspace.
	sessionWorkspace string

	vp      viewport.Model
	spinner spinner.Model

	width  int
	height int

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
	// confirmQueue shows requests FIFO, so an answer never resolves one the user didn't see.
	confirmQueue []ConfirmRequestMsg
	// pendingAsk waits for the dialog on screen; taking its footer would orphan it.
	pendingAsk *AskUserRequestMsg

	plan planReview
	// pendingPlan holds an approval that arrived while a dialog owned the footer.
	pendingPlan *PlanRequestMsg
	// planOpening is the file /plan open sent to an editor, telling its edit from the pane's.
	planOpening string

	searching     bool
	searchQuery   string
	searchMatches []int      // content line indices containing the query (for jump nav)
	searchRanges  [][][2]int // per-line display-column match ranges (for highlighting)
	searchIdx     int

	mouseOn     bool
	mouseClicks bool // clicks/hover/drag act on the UI; off = wheel-only
	selecting   bool
	selShown    bool // a selection is rendered (during a drag, or until the next click)
	selInput    bool // the active selection is in the input box, not the transcript
	selAnchor   cell
	selCursor   cell
	selText     string // text captured at selection time; a mismatch means the rows shifted
	copyNote    string
	// Set by relayout for footer drags: inputBoxTop is the input's top-rule screen row, or -1.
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
	rewindArmed bool
	clearArmGen int

	// autoWakeGen coalesces wake-ups: each result re-arms the debounce and only the newest fires.
	autoWakeGen int

	// idleEvictGen voids an eviction once work resumes; idleEvictArmed stops a re-arm per message.
	idleEvictGen     int
	idleEvictArmed   bool
	idleEvictRows    int  // evictable rows when the countdown armed; growth restarts it
	idleRowsExpanded bool // the summary row is open, unfolding the idle rows behind it
	// switcherAnchor is the session id under the caret, since a fold reorders rows under an index.
	switcherAnchor string

	// Every window shares the composer's text: onDraft sends local edits, lastDraft is the last
	// sent, and peerDraft holds a peer's text until the composer can take it (peerDraftPending).
	onDraft          func(string)
	lastDraft        string
	peerDraft        string
	peerDraftPending bool

	// initialPrompt (--agent initialPrompt) is the first turn, queued if startup lands in a picker.
	initialPrompt string
	// startup is what Init runs for a surface opened before the first frame: the model picker's fetch.
	startup tea.Cmd

	splash *splashState
}

type initialPromptMsg struct{}

// autoWakeMsg fires after the debounce window following queued subagent work.
type autoWakeMsg struct{ gen int }

// autoWakeDebounce folds completions landing close together into one continuation turn.
const autoWakeDebounce = 600 * time.Millisecond

// idleEvictMsg fires after the whole panel has sat idle for idleEvictDelay.
type idleEvictMsg struct{ gen int }

// idleEvictDelay leaves a finished row up to read its Done summary, which the transcript lacks.
const idleEvictDelay = 20 * time.Second

func newSpinner() spinner.Model {
	return spinner.New(spinner.WithSpinner(spinner.Dot), spinner.WithStyle(lipgloss.NewStyle().Foreground(lipgloss.Color("12"))))
}

func NewFullscreenModel(cfg Config) FSModel {
	DetectColorScheme()

	ta := newInputTextarea()

	vp := viewport.New()

	if cfg.ResumePicker || cfg.Agent.Model() == "" {
		ta.Blur()
	}

	history := cfg.Agent.LoadInputHistory()
	var resumeHist []HistoryItem
	if cfg.ResumeHistory {
		resumeHist = cfg.Agent.ConversationHistory()
		history = seedFromConversation(history, resumeHist)
	}

	m := FSModel{
		agent:            cfg.Agent,
		textarea:         ta,
		commands:         cfg.Commands,
		inputHistory:     history,
		historyIdx:       len(history),
		reduceMotion:     cfg.Agent.ReduceMotionEnabled(),
		catalog:          &modelCatalog{},
		client:           cfg.Client,
		ctx:              cfg.Ctx,
		banner:           cfg.Banner,
		workspace:        cfg.Workspace,
		isPlanFile:       cfg.IsPlanFile,
		spinner:          newSpinner(),
		vp:               vp,
		follow:           cfg.Agent.AutoScrollEnabled(),
		mouseOn:          !mouseDisabled(),
		mouseClicks:      cfg.Agent.MouseClicksEnabled(),
		subBlocks:        map[string]*subagentItem{},
		initialPrompt:    cfg.InitialPrompt,
		onDraft:          cfg.OnDraft,
		splash:           &splashState{},
		hiddenSessions:   map[string]bool{},
		openAgents:       openAgentsBinding(cfg.Agent.AgentsKeymap()),
		sessionWorkspace: cfg.Workspace,
	}
	root := &agentSession{id: rootSessionID, name: "main", agent: cfg.Agent}
	m.sessions = []*agentSession{root}
	m.sessionByID = map[string]*agentSession{rootSessionID: root}
	if cfg.AgentCenter {
		c := newAgentCenterSurface(cfg.Agent, cfg.Workspace, cfg.Banner, cfg.Agent.Model(), m.hiddenSessions)
		m.openSurface(c)
		m.startup = c.init()
	} else if cfg.ResumePicker {
		m.openSurface(newSessionPickerSurface(cfg.Agent, cfg.Workspace, cfg.Banner, cfg.Agent.Model(), scopeCwd))
	} else if cfg.Agent.Model() == "" {
		p := newModelPickerSurface(m.ctx, m.client, cfg.Agent, sessionModel, m.mouseOn && m.mouseClicks)
		m.openSurface(p)
		m.startup = p.refresh()
	}
	if cfg.Banner != "" {
		m.cur().items = append(m.cur().items, &bannerItem{text: cfg.Banner})
	}
	if cfg.ResumeHistory {
		m.seedHistory(resumeHist)
		m.seedImageCounter(resumeHist)
		m.seedPasteCounter(resumeHist)
		m.populateSubagentRows()
	}
	return m
}

func (m FSModel) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink, fetchUsernameCmd(m.ctx, m.agent), m.startup, tea.RequestBackgroundColor}
	if m.agent.Model() != "" {
		cmds = append(cmds, fetchModelMetadataCmd(m.ctx, m.client))
	}
	if m.initialPrompt != "" {
		cmds = append(cmds, func() tea.Msg { return initialPromptMsg{} })
	}
	return tea.Batch(cmds...)
}

func fetchUsernameCmd(ctx context.Context, agent AgentRunner) tea.Cmd {
	return func() tea.Msg { return usernameLoadedMsg{name: agent.FetchUsername(ctx)} }
}

// Update relayouts after every message so the viewport height tracks the footer.
func (m FSModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	hostCmd := m.broadcastToSurfaces(msg)
	next, cmd := m.update(msg)
	cmd = tea.Batch(hostCmd, cmd)
	fm, ok := next.(FSModel)
	if !ok {
		return next, cmd
	}
	// A surface or modal eats a drag's release; left set, the next hover grows a phantom selection.
	if fm.host.owner() != nil || !fm.footerFree() {
		fm.selecting = false
		fm.selShown = false
	}
	// Hover fires constantly and can't change the layout, bar a picker's or surface's highlight.
	if _, isMotion := msg.(tea.MouseMotionMsg); isMotion && !fm.selecting && fm.host.owner() == nil && !isPickerState(fm.state) {
		return fm, cmd
	}
	// Turn-ending paths that can't return a command rely on this refresh; it sits below the
	// motion return to keep the agent's subagent lock off the hover path.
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
	// Mirrors keystrokes to other windows; the sender debounces, so this is one compare per Update.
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
	switch msg := msg.(type) {
	case tea.KeyPressMsg, tea.PasteMsg, clipboardImageMsg, pasteSavedMsg, tea.WindowSizeMsg,
		tea.MouseWheelMsg, tea.MouseClickMsg, tea.MouseMotionMsg, tea.MouseReleaseMsg:
		return nil
	case agentStartedMsg, TurnStartedMsg, HistoryChangedMsg, SessionClearedMsg, ForeignMessageMsg, PeerDraftMsg,
		StateRefreshMsg, AmbientNoticeMsg, GoalProgressMsg, HookStatusMsg,
		agentStreamChunkMsg, agentReasoningMsg, agentRetractMsg, agentNoticeMsg,
		agentToolStartMsg, agentToolUpdateMsg, agentToolEndMsg, agentTurnDoneMsg, agentErrorMsg,
		SubagentEventMsg, SubagentWorkQueuedMsg:
		return nil
	case ConfirmRequestMsg, AskUserRequestMsg, PlanRequestMsg, approvalResolvedMsg:
		return nil
	case fsReflowMsg:
		// Only the tick settling a resize reflows; a drag's stale ones would re-render every width.
		if msg.gen != m.reflowGen {
			return nil
		}
	}
	return m.host.broadcast(msg)
}

func (m FSModel) composerActive() bool {
	return m.host.owner() == nil && m.footerFree() && m.cur().phase() != phaseShell
}

func (m FSModel) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return m.handleKey(msg)

	case clipboardCopyMsg:
		if msg.err == nil {
			m.copyNote = fmt.Sprintf("copied %d chars", len([]rune(msg.text)))
			return m, nil
		}
		m.copyNote = fmt.Sprintf("copy requested for %d chars (terminal fallback)", len([]rune(msg.text)))
		return m, setClipboard(msg.text)

	case rewindIntentMsg:
		return m, func() tea.Msg {
			result, err := m.agent.Rewind(m.ctx, msg.checkpoint.ID, msg.mode)
			return rewindResultMsg{result: result, err: err}
		}

	case rewindResultMsg:
		m.textarea.Focus()
		if msg.err != nil {
			m.addNotice("Could not rewind: "+msg.err.Error(), errorStyle)
			m.rebuild()
			return m, nil
		}
		if msg.result.Mode == RewindConversation || msg.result.Mode == RewindCodeAndConversation {
			m.cur().items = nil
			m.seedHistory(m.agent.ConversationHistory())
			m.textarea.SetValue(msg.result.Prompt)
			m.textarea.MoveToEnd()
		}
		notice := "Conversation restored"
		switch msg.result.Mode {
		case RewindCode:
			notice = fmt.Sprintf("Restored code (%d file(s))", msg.result.FilesRestored)
		case RewindCodeAndConversation:
			notice = fmt.Sprintf("Conversation and %d file(s) restored", msg.result.FilesRestored)
		}
		m.addNotice(notice, dimStyle)
		m.follow = true
		m.rebuild()
		return m, nil

	case tea.PasteMsg:
		// The composer isn't focused under a surface, so a paste has nowhere to go.
		if m.host.owner() != nil {
			return m, nil
		}
		if path, ok := imagePasteMarkerPath(msg.Content); ok {
			if m.composerActive() {
				if err := m.attachImageFile(path); err != nil {
					m.addNotice("Could not attach image: "+err.Error(), errorStyle)
					m.rebuild()
					return m, nil
				}
				_ = os.Remove(path)
				m.refreshCompletions()
			}
			return m, nil
		}
		// A paste on the plan pane belongs to its feedback row, not the composer behind the pane.
		if m.state == statePlanApprove {
			if !m.plan.onFeedbackRow() {
				return m, nil
			}
			var cmd tea.Cmd
			m.plan.feedback, cmd = m.plan.feedback.Update(msg)
			return m, cmd
		}
		// The rule row is a live field too, so a pasted rule goes there, never to the composer behind the dialog.
		if m.state == stateConfirm {
			if !m.onRuleRow() {
				return m, nil
			}
			var cmd tea.Cmd
			m.confirm.rules, cmd = m.confirm.rules.Update(msg)
			m.confirm.ruleErr = ""
			return m, cmd
		}
		if !m.composerActive() && (m.state != stateAskUser || !m.askOther) {
			return m, nil
		}
		if m.composerActive() && shouldCollapsePaste(msg.Content) {
			return m.pasteText(msg.Content)
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		if m.composerActive() {
			m.absorbDroppedImages()
			m.refreshCompletions()
			if nm, c := m.maybeStartAuthPromptFromInput(); c != nil {
				return nm, c
			}
		}
		return m, cmd

	case pasteSavedMsg:
		return m.pasteSaved(msg)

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
			if shouldCollapsePaste(msg.text) {
				return m.pasteText(msg.text)
			}
			m.textarea.InsertString(msg.text)
			m.noteBufferEdited()
			m.refreshCompletions()
			return m, nil
		}
		if err := m.attachImage(msg.data, msg.mime); err != nil {
			m.addNotice("Could not attach image: "+err.Error(), errorStyle)
			m.rebuild()
			return m, nil
		}
		m.refreshCompletions()
		return m, nil

	case tea.WindowSizeMsg:
		first := m.width == 0
		m.width = msg.Width
		m.height = msg.Height
		m.textarea.SetWidth(max(m.width, 12))
		// Rewrapping at a new width shifts every line, invalidating a selection's stored rows.
		m.clearSelection()
		// First size reflows now so resumed content wraps; later ones debounce glamour in a drag.
		if first {
			m.reflowMarkdown()
		}
		m.rebuild()
		m.reflowGen++
		gen := m.reflowGen
		return m, tea.Tick(reflowDebounce, func(time.Time) tea.Msg { return fsReflowMsg{gen: gen} })

	case splashTickMsg:
		return m.handleSplashTick(msg)

	case tea.BackgroundColorMsg:
		m.splash.bg = msg.Color
		return m, nil

	case tea.ColorProfileMsg:
		m.splash.faint = msg.Profile < colorprofile.ANSI256
		return m, nil

	case fsReflowMsg:
		if msg.gen == m.reflowGen {
			m.reflowMarkdown()
			m.rebuild()
			// The plan pane's cache drops on the settled tick too, not on every drag width.
			m.plan.width = 0
		}
		return m, nil

	case tea.MouseWheelMsg, tea.MouseClickMsg, tea.MouseMotionMsg, tea.MouseReleaseMsg:
		return m.handleMouse(msg)

	case spinner.TickMsg:
		// A surface's spinner ticks are its own; this runs on the root's, or on ID 0, which bubbles gives every spinner.
		if (msg.ID == 0 || msg.ID == m.spinner.ID()) && m.busy() {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			// One reseed per tick, or each of a busy child's tool calls rebuilds its transcript.
			if m.reseedPending {
				m.reseedPending = false
				if m.cur().fromHistory {
					m.reseedActiveFromHistory()
				}
			}
			// Task glyphs patch the prerendered lines in place rather than rebuilding per tick.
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
				// A request queued behind a modal replays now; its requester is still blocked.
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
			var target transcriptItem
			if m.cur().streaming != nil {
				target = m.cur().streaming
			} else if m.cur().thinking != nil {
				target = m.cur().thinking
			}
			if target == nil || !m.repaintResizedItem(target) {
				m.rebuild()
			}
			m.mdCost = time.Since(start)
		}
		return m, nil

	case exitDisarmMsg:
		if m.exitArmed && msg.gen == m.exitArmGen {
			m.exitArmed = false
		}
		return m, nil

	case clearDisarmMsg:
		if msg.gen == m.clearArmGen {
			m.clearArmed = false
			m.rewindArmed = false
		}
		return m, nil

	case agentStartedMsg:
		s := m.session(msg.session)
		if s == nil {
			return m, nil
		}
		// A start after an interrupt finds cancelTurn cleared and must not reopen the turn.
		if s.cancelTurn == nil {
			return m, nil
		}
		s.openTurn(msg.events)
		if m.isActive(msg.session) {
			m.repaintedThisTurn = false
		}
		return m, tea.Batch(m.spinner.Tick, readNextAgentEvent(msg.events, msg.session))

	case TurnStartedMsg:
		// Another client's turn on this session streams exactly like one of ours.
		s := m.session(msg.Session)
		if s == nil {
			return m, nil
		}
		if s.events != nil || s.cancelTurn != nil {
			// Ours is already consuming, and the pump blocks on an unread channel, so drain it;
			// the transcript catches up at the next reseed.
			go func() {
				for range msg.Events {
				}
			}()
			return m, nil
		}
		if msg.Cancel != nil {
			s.beginTurn(context.CancelFunc(msg.Cancel))
		}
		s.openTurn(msg.Events)
		// This window typed nothing that started the turn, so an error or interrupt
		// must not hand back its own earlier, already-answered message.
		s.lastSent = ""
		if m.isActive(msg.Session) {
			m.repaintedThisTurn = false
		}
		return m, tea.Batch(m.spinner.Tick, readNextAgentEvent(msg.Events, msg.Session))

	case SessionClearedMsg:
		// The daemon's clear already wound the children down; stopping them from a
		// window that catches up late would stop the fresh turn's instead.
		m.resetToRootSession(false)
		cmd := m.redrawCleared(msg.Text)
		return m, cmd

	case HistoryChangedMsg:
		// History changed out of band; reseed unless a live stream is already authoritative.
		if msg.Session != rootSessionID {
			return m, nil
		}
		root := m.sessions[0]
		if root.events != nil || m.host.holdingSession() {
			// Nothing announces the change twice, so the flag makes the turn's end reseed.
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
		// A peer sent the shared draft; empty ours too, or it sits here ready to send twice.
		m.peerDraft, m.peerDraftPending = "", false
		if strings.TrimSpace(m.textarea.Value()) == msg.Text {
			m.textarea.Reset()
			m.lastDraft = ""
		}
		m.rebuild()
		return m, nil

	case PeerDraftMsg:
		// Update's tail applies it when the composer can take it, never over a modal mid-answer.
		m.peerDraft = msg.Text
		m.peerDraftPending = true
		return m, nil

	case StateRefreshMsg:
		// A peer changed mode, model or effort; the cache is fresh and relayout repaints it.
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
			s.openTurnHeader()
			t := &toolItem{name: msg.Name, args: msg.Args, startLine: msg.StartLine, planFile: planFileEdit(msg.Name, msg.Args, m.isPlanFile)}
			s.items = appendToolBlock(s.items, t)
			s.lastTool = t
		}
		if m.isActive(msg.Session) {
			m.rebuild()
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case idleNotifyMsg:
		if msg.Gen == m.idleGen && m.footerFree() && m.cur().phase() == phaseIdle && m.host.owner() == nil {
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
		s.endTurn()
		s.activity = "idle"
		if s.historyStale {
			m.reseedFromHistory(s)
		}
		if s.id != rootSessionID {
			// A prompted turn makes this the freshest child, or the fold hides the one just used.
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
		modalUp := agentModalOpen(m.footerState())
		if m.footerFree() && m.cur().phase() == phaseIdle {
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
		// Work queued after the last delivery would wait for the user; re-arm the wake before
		// drainQueue copies m, or the returned model keeps the old gen and drops the wake as stale.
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
		if msg.Session == rootSessionID {
			m.idleGen++
			gen := m.idleGen
			return m.drainQueue([]tea.Cmd{tea.Tick(time.Minute, func(time.Time) tea.Msg {
				return idleNotifyMsg{Gen: gen}
			})})
		}
		return m.drainQueue(nil)

	case shellResultMsg:
		s := msg.from
		// A stopped or interrupted run's late result finds no run to land on.
		if s.shell != msg.run {
			return m, nil
		}
		s.endShell()
		if out := strings.TrimRight(msg.output, "\n"); out != "" {
			s.items = append(s.items, &shellOutputItem{output: out})
		}
		if s != m.cur() {
			return m, clearStrayWrites()
		}
		if m.footerFree() {
			m.textarea.Focus()
		}
		m.follow = true
		m.rebuild()
		model, cmd := m.continueOnShellOutput(s)
		return model, tea.Batch(clearStrayWrites(), cmd)

	case authResultMsg:
		if m.footerFree() {
			m.textarea.Focus()
		}
		if msg.err != nil {
			m.addNotice("Re-authentication failed: "+msg.err.Error(), errorStyle)
		} else if msg.result == "Re-authentication cancelled." {
			m.addNotice(msg.result, dimStyle)
		} else {
			m.addNotice(msg.result, successStyle)
			m.client = m.agent.CurrentClient()
			m.catalog.models = nil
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
		s.endTurn()
		if msg.Interrupted {
			// Stopped elsewhere: a window that stops a turn ends it itself.
			s.activity = "idle"
			s.interruptTool()
			m.addNoticeTo(s, "  (interrupted)", dimStyle)
		} else {
			s.activity = "error"
			s.failed = true
			s.items = append(s.items, &noticeItem{text: "Agent error: " + msg.Err.Error(), style: errorStyle, local: true})
		}
		if !m.isActive(msg.Session) {
			return m, nil
		}
		if m.footerFree() && m.cur().phase() == phaseIdle {
			m.textarea.Focus()
		}
		if len(s.queued) > 0 {
			s.queued = nil
			m.addNotice("  (discarded queued messages)", dimStyle)
		} else if failedBeforeReply(s) {
			m.restoreLastSent(s.lastSent)
		}
		m.rebuild()
		return m, nil

	case modelsLoadedMsg:
		m.agent.SetModelCatalog(msg.Models)
		m.catalog.models = msg.Models
		return m, nil

	case modelMetadataLoadedMsg:
		m.agent.SetModelCatalog(msg.Models)
		return m, nil

	case modelsErrMsg:
		m.textarea.Focus()
		m.addNotice("Error fetching models: "+msg.Err.Error(), errorStyle)
		m.rebuild()
		return m, nil

	case allocationsLoadedMsg:
		if len(msg.Allocations) == 0 {
			m.returnPendingPrompt()
			m.textarea.Focus()
			m.addNotice("No allocations available. Contact your org admin to get access to an allocation.", errorStyle)
			m.rebuild()
		}
		return m, nil

	case allocationsErrMsg:
		m.returnPendingPrompt()
		m.textarea.Focus()
		m.addNotice("Error fetching allocations: "+msg.Err.Error(), errorStyle)
		m.rebuild()
		return m, nil

	case HookStatusMsg:
		m.hookStatus = msg.Text
		return m, nil

	case MCPStatusMsg:
		m.commands = mergeMCPPromptCommands(m.commands, m.agent.MCPPromptCommands())
		// Only failures are announced; a healthy connection is the norm, and /mcp lists servers.
		if msg.Err != nil {
			m.addNotice(mcpStatusNotice(msg), plainStyle)
			m.rebuild()
		}
		return m, nil

	case mcpRefreshMsg:
		m.commands = mergeMCPPromptCommands(m.commands, m.agent.MCPPromptCommands())
		return m, nil

	case mcpPromptResultMsg:
		if !m.host.close(msg.from) {
			return m, nil
		}
		if msg.err != nil {
			m.addNotice("Error: "+msg.err.Error(), errorStyle)
			m.rebuild()
			return m.handBack(nil)
		}
		return m.startTurn(msg.echo, promptSpec{text: msg.prompt}, nil)

	case compactCommandResultMsg:
		// A cancelled or superseded compaction's late result no longer matches the session's run.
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
			// Compaction rewrote history behind the transcript, so the next switch-in must reseed.
			compacted.dirty = true
			m.addNoticeTo(compacted, msg.result, lipgloss.NewStyle())
		default:
			// Nothing was compacted; drop the progress block so only the reason remains.
			compacted.items = slices.DeleteFunc(compacted.items, func(it transcriptItem) bool { return it == transcriptItem(item) })
			m.addNoticeTo(compacted, msg.result, dimStyle)
		}
		m.rebuild()
		model, cmd := m.drainQueue(nil)
		return model, tea.Batch(clearStrayWrites(), cmd)

	case skillsCommandResultMsg:
		if !m.host.close(msg.from) {
			return m, nil
		}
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
		if !m.host.close(msg.from) {
			return m, nil
		}
		m.textarea.Focus()
		if msg.err != nil {
			m.addNotice("Error: "+msg.err.Error(), errorStyle)
			m.rebuild()
			model, cmd := m.drainQueue(nil)
			return model, tea.Batch(clearStrayWrites(), cmd)
		}
		m.resetToRootSession(true)
		cmd := m.redrawCleared(msg.result)
		return m, cmd

	case allocationPickedMsg:
		return m.allocationPicked(msg.name)

	case sessionPickedMsg:
		if msg.ok {
			// A pick from the resume picker stacked over the agents list leaves both.
			m.host.remove("agents")
			delete(m.hiddenSessions, msg.sel.Id)
			m.worktree = ""
			if msg.worktree {
				m.worktree = msg.sel.Workspace
			}
			return m.resumeSelected(msg.sel)
		}
		return m.leaveSessionPicker()

	case agentCenterNewMsg:
		root := m.sessions[0].agent
		if msg.workspace == m.sessionWorkspace && len(root.ConversationHistory()) == 0 {
			return m.leaveSessionPicker()
		}
		// Checked before the session exists: a refused switch would orphan it.
		if model, cmd, refused := m.refuseSwitchWithQueuedCommands(); refused {
			return model, cmd
		}
		info, err := root.NewSession(msg.workspace, false)
		if err != nil {
			m.addNotice("Failed to start a session: "+err.Error(), errorStyle)
			m.rebuild()
			return m.leaveSessionPicker()
		}
		return m.resumeSelected(info)

	case followMsg:
		m.follow = msg.on
		if m.follow {
			m.vp.GotoBottom()
		}
		return m, nil

	case mouseClicksMsg:
		m.mouseClicks = msg.on
		return m, nil

	case reduceMotionMsg:
		m.reduceMotion = msg.on
		return m, nil

	case settingMsg:
		text := msg.text
		if m.sessions[0].turnInFlight() {
			text += " (applies to the next turn)"
		}
		return m.update(noticeMsg{text: text, style: dimStyle})

	case noticeMsg:
		m.addNotice(msg.text, msg.style)
		if m.host.owner() != nil {
			m.rebuild()
			return m, nil
		}
		// The surface closed on it, so show it and give input back.
		m.follow = true
		m.rebuild()
		return m.handBack(nil)

	case resumeSessionResultMsg:
		if !m.host.close(msg.from) {
			return m, nil
		}
		m.textarea.Focus()
		detach := m.detach
		m.detach = nil
		if msg.err != nil {
			// A refused resume changes nothing: the outgoing turn was never let go of.
			m.addNotice("Failed to resume session: "+msg.err.Error(), errorStyle)
			m.noteKeptWorktree()
			m.rebuild()
			model, cmd := m.drainQueue(nil)
			return model, tea.Batch(clearStrayWrites(), cmd)
		}
		m.worktree = ""
		m.sessionWorkspace = cmp.Or(msg.sel.Workspace, m.sessionWorkspace)
		// Keep the agent's children: ResumeSession settled the outgoing and rehydrated the resumed.
		m.resetToRootSession(false)
		hist := m.agent.ConversationHistory()
		m.inputHistory = seedFromConversation(m.inputHistory, hist)
		m.historyIdx = len(m.inputHistory)
		// Pending pastes are the previous session's; recalled prompts must not attach them here.
		m.resetImages()
		m.resetPastes()
		m.seedImageCounter(hist)
		m.seedPasteCounter(hist)
		m.clearSelection()
		m.cur().items = nil
		m.appendBanner(m.cur())
		m.addNotice("⏷ Resumed session — "+msg.sel.Title(), dimStyle)
		// Resume restores the recorded mode, which can grant more than this run had; the status
		// line alone is too quiet for authority the user did not just choose.
		if cur := m.agent.PermissionModeString(); cur != msg.prevMode {
			m.addNotice("Permission mode: "+cur+" (was "+msg.prevMode+"), restored from the resumed session", errorStyle)
		}
		m.seedHistory(hist)
		// After seedHistory, so the revived children can claim the task blocks it rebuilt.
		m.populateSubagentRows()
		m.follow = true
		if detach != nil {
			return m.finishDetach(*detach)
		}
		m.rebuild()
		return m.drainQueue(nil)

	case agentCenterDetachMsg:
		if model, cmd, refused := m.refuseSwitchWithQueuedCommands(); refused {
			return model, cmd
		}
		root := m.sessions[0].agent
		info, err := root.NewSession(cmp.Or(msg.sel.Workspace, m.workspace), false)
		if err != nil {
			m.addNotice("Could not "+msg.action+" task: "+err.Error(), errorStyle)
			m.rebuild()
			return m.handBack(nil)
		}
		m.detach = &msg
		return m.resumeSelected(info)

	case AskUserRequestMsg:
		// Taking a modal's footer would orphan a confirm's channel (wedging prompts) or let its
		// async result clobber the question, so defer; the spinner tick replays it like a confirm.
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
		if m.footerFree() && m.cur().phase() == phaseIdle && m.host.owner() == nil {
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
			// The list emptied under the caret; staying blurs the composer and eats every key.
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
		// A GUI editor can leave /plan open awaiting this edit; left set, later pane edits misfile.
		m.planOpening = ""
		// Notices go to the root: the pane can cover a child's window, which lacks the plan block.
		root := m.session(rootSessionID)
		if msg.err != nil {
			m.addNoticeTo(root, "Error: "+msg.err.Error(), errorStyle)
		} else if body := strings.TrimSpace(msg.plan); body == "" {
			// An emptied file is not a plan; say so, or the pane silently shows one the file lacks.
			m.addNoticeTo(root, "  The plan file is empty; keeping the plan as it was", dimStyle)
		} else if body != strings.TrimSpace(m.plan.body) {
			m.plan.body = body
			// The rewrite invalidates the pane's rendered lines and its scroll offset into them.
			m.plan.width, m.plan.scroll = 0, 0
			m.replacePlanItem(body)
			m.addNoticeTo(root, "  Plan updated from "+m.plan.path, dimStyle)
		}
		m.rebuild()
		return m, nil

	case ConfirmRequestMsg:
		if m.confirm.ch != nil || !m.confirmTakeoverSafe() {
			// A takeover would destroy the request or modal on screen, so wait FIFO and replay from
			// the spinner tick, which the blocked requester keeps firing.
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

// approvalResolvedMsg reports an approval a peer answered, or whose turn was cancelled.
type approvalResolvedMsg struct{ done <-chan struct{} }

// watchApproval reports a resolution whenever it lands; arm it on arrival, not show, to watch once.
func watchApproval(done <-chan struct{}) tea.Cmd {
	if done == nil {
		return nil
	}
	return func() tea.Msg {
		<-done
		return approvalResolvedMsg{done: done}
	}
}

// approvalResolvedElsewhere closes a prompt that stopped being this window's to answer.
func (m FSModel) approvalResolvedElsewhere(done <-chan struct{}) (tea.Model, tea.Cmd) {
	// Questions and plans note in the root's transcript; confirms and deny-feedback, where shown.
	owner := m.cur()
	switch {
	case m.state == stateConfirm && m.confirm.done == done:
		m.confirm = activeConfirm{}
	case m.state == stateAskUser && m.askDone == done:
		if s := m.session(m.askSession); s != nil {
			owner = s
		}
		// The daemon's channel needs no reply, but deny-feedback parks a goroutine on this one.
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
	// A peer's answer and a cancelled turn look the same here, so the notice claims neither.
	m.addNoticeTo(owner, "  Resolved somewhere else.", dimStyle)
	m.rebuild()
	return m.nextConfirm()
}

// alreadyResolved reports a request resolved before it was shown, whose prompt would be a phantom.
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

func (m FSModel) showConfirm(msg ConfirmRequestMsg) (tea.Model, tea.Cmd) {
	s := m.session(msg.Session)
	if alreadyResolved(msg.Done) {
		msg.Result <- ConfirmResult{Allowed: false}
		model, cmd := m.nextConfirm()
		// A request dropped unshown still continues its pump, or the turn's rest never arrives.
		return model, tea.Batch(cmd, m.rearmConfirmPump(msg))
	}
	m.closeSearch()
	// Leave the agent list so ↑/↓/enter drive the dialog, not the switcher.
	m.inAgentList = false
	m.state = stateConfirm
	m.confirm.ch = msg.Result
	m.confirm.done = msg.Done
	m.confirm.shownAt = graceNow()
	m.confirmPicker = picker{}
	m.confirm.command = sanitizePanelText(msg.Command)
	m.confirm.reason = sanitizePanelText(msg.Reason)
	seed := confirmRuleSeed(msg.Command, msg.Reason)
	m.confirm.ruleRow = seed != ""
	m.confirm.rules = newRuleInput(seed)
	m.confirmPicker.setRows(len(m.confirmRows()), func(int) string { return "" })
	// The dialog names the requesting agent where the user is instead of yanking the view there.
	m.confirm.agent = msg.Agent
	m.confirm.session = msg.Session
	m.confirm.mode = msg.Mode
	if m.confirm.agent == "" && s != nil && !m.isActive(msg.Session) {
		m.confirm.agent = s.name
	}
	m.rebuild()
	return m, m.rearmConfirmPump(msg)
}

// rearmConfirmPump continues the session pump a confirm rode in on.
func (m FSModel) rearmConfirmPump(msg ConfirmRequestMsg) tea.Cmd {
	// Out-of-band and replayed requests ride no chain; re-arming would add a second reader here.
	if msg.Agent != "" || msg.Session == "" {
		return nil
	}
	s := m.session(msg.Session)
	if s == nil {
		return nil
	}
	return readNextAgentEvent(s.events, msg.Session)
}

// startQueuedTurn alone drains a background session's queue; the composer drains the viewed one.
func (m *FSModel) startQueuedTurn(s *agentSession) tea.Cmd {
	if s == m.cur() || s.turnInFlight() || len(s.queued) == 0 {
		return nil
	}
	for len(s.queued) > 0 {
		text := s.queued[0]
		s.queued = s.queued[1:]
		prompt := promptSpec{text: m.expandPastes(text)}
		if resolved, problem, ok := slashPromptSpec(s.agent, prompt.text); ok {
			if problem != "" {
				s.items = append(s.items, &noticeItem{text: problem, style: errorStyle, local: true})
				continue
			}
			prompt = resolved
		}
		s.items = append(s.items, &userItem{text: text, who: s.agent.Username()})
		s.lastSent = text
		turnCtx, cancel := context.WithCancel(m.ctx)
		s.beginTurn(cancel)
		return tea.Batch(m.spinner.Tick, runAgentTurn(s.agent, turnCtx, prompt, nil, s.id))
	}
	return nil
}

// drainChildQueue starts a background child's queued input once its task ends.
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

// refreshIdleEvict arms on idleness, not a busy→idle edge: a resume adds rows without going busy.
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
	// A row turning evictable mid-countdown restarts the clock, or it vanishes before it's read.
	if m.idleEvictArmed && n <= m.idleEvictRows {
		return nil
	}
	m.idleEvictArmed = true
	m.idleEvictRows = n
	m.idleEvictGen++
	gen := m.idleEvictGen
	// The spinner tick stops while idle, so the countdown needs a timer of its own.
	return tea.Tick(idleEvictDelay, func(time.Time) tea.Msg { return idleEvictMsg{gen: gen} })
}

// scheduleAutoWake re-arms the debounced continuation, voiding pending fires so bursts coalesce.
func (m *FSModel) scheduleAutoWake() tea.Cmd {
	m.autoWakeGen++
	gen := m.autoWakeGen
	return tea.Tick(autoWakeDebounce, func(time.Time) tea.Msg { return autoWakeMsg{gen: gen} })
}

// startRootContinuation runs a promptless root turn delivering queued subagent completions.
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
	// A surface blocks from any window: a session switch mutates the root's session id off the
	// loop, and a continuation here would race it onto the abandoned transcript.
	blocked := root.events != nil || root.cancelTurn != nil || strings.TrimSpace(draft) != "" ||
		m.host.owner() != nil || (rootActive && (!m.footerFree() || m.cur().phase() != phaseIdle))
	// Re-arm rather than drop, so a completion never strands behind a transient blocker.
	if blocked {
		return m, m.scheduleAutoWake()
	}
	m.follow = true
	turnCtx, cancel := context.WithCancel(m.ctx)
	root.beginTurn(cancel)
	// No notice: the soon-arriving "↳ … reported back" line is the one marker for results.
	if !rootActive {
		root.activity = "continuing on subagent results"
	}
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runAgentTurn(root.agent, turnCtx, promptSpec{}, nil, rootSessionID))
}

// resetToRootSession stops all turns and collapses to the root; clearAgentChildren drops children.
func (m *FSModel) resetToRootSession(clearAgentChildren bool) {
	// Every session, not just the root: a child prompted from the switcher runs on its own context.
	m.stopAllSessions(clearAgentChildren)
	if clearAgentChildren {
		m.sessions[0].agent.ClearSubagents(m.ctx)
	}
	m.cur().items = nil
	m.cur().streaming = nil
	m.cur().lastTool = nil
	root := m.sessions[0]
	root.items, root.streaming, root.lastTool = nil, nil, nil
	// Choices key on tool-call ordinal, so kept ones would hit the next conversation's calls.
	root.collapse.clear()
	root.activity = ""
	root.draft = ""
	// An abandoned conversation's plan must not stay pinned over the next one.
	root.todos = nil
	root.historyStale = false
	m.sessions = []*agentSession{root}
	m.sessionByID = map[string]*agentSession{rootSessionID: root}
	m.active = 0
	m.agent = root.agent
	m.switcherCursor = 0
	m.inAgentList = false
	m.idleRowsExpanded = false
	m.subBlocks = map[string]*subagentItem{}
}

// redrawCleared repaints the window onto the fresh conversation a clear left.
func (m *FSModel) redrawCleared(notice string) tea.Cmd {
	m.resetImages()
	m.resetPastes()
	m.clearSelection()
	m.appendBanner(m.cur())
	m.addNotice(notice, dimStyle)
	m.follow = true
	m.rebuild()
	return clearStrayWrites()
}

// confirmTakeoverSafe reports whether a prompt can take the footer without wrecking an open modal.
func (m FSModel) confirmTakeoverSafe() bool {
	if m.host.owner() != nil {
		return false
	}
	return m.footerFree() && m.cur().phase() != phaseShell
}

// nextConfirm shows the oldest queued request, then a deferred question or plan once none remain.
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
		// No modal left, so drain the viewed session's queue a just-closed dialog had blocked.
		return m.drainQueue(nil)
	}
	next := m.confirmQueue[0]
	m.confirmQueue = m.confirmQueue[1:]
	return m.showConfirm(next)
}

// showAsk takes the footer for a question from the root turn.
func (m FSModel) showAsk(msg AskUserRequestMsg) (tea.Model, tea.Cmd) {
	// Answer preempted deny-feedback (buffered), or its goroutine and the confirm it feeds strand.
	if m.askResponseCh != nil {
		m.askResponseCh <- AskAnswer{}
	}
	m.resetAsk()
	if alreadyResolved(msg.Done) {
		msg.Response <- AskAnswer{}
		return m.nextConfirm()
	}
	// A transcript search left open would silently swallow the prompt's keys.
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

// denyQueuedConfirms fails closed one session's queued requests, or all when session is empty.
func (m *FSModel) denyQueuedConfirms(session string) {
	kept := m.confirmQueue[:0]
	for _, q := range m.confirmQueue {
		if session == "" || q.Session == session {
			// Buffered, so a requester that already gave up never blocks this.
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

// clearSelection drops the mouse selection, whose stored rows go wrong once the transcript changes.
func (m *FSModel) clearSelection() {
	m.selecting = false
	m.selShown = false
	m.selInput = false
}

// appendStreamTo grows the in-flight message; background text renders on finalize or switch-in.
func (m *FSModel) appendStreamTo(s *agentSession, chunk string) {
	m.finalizeThinkingFor(s)
	if s.streaming == nil {
		s.streaming = &assistantItem{model: s.agent.Model(), streaming: true}
		s.items = append(s.items, s.streaming)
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
		// A thought under a finished one continues it across a hidden TodoWrite, as replay merges.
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

func renderAssistant(a *assistantItem, w int) {
	if a.raw == "" {
		a.rendered = ""
		return
	}
	if a.streaming {
		// Each tick's longer prefix is never reused, and caching it would evict finalized messages.
		a.rendered = renderMarkdownUncached(a.raw, w)
		return
	}
	a.rendered = RenderMarkdown(a.raw, w)
}

func (m *FSModel) refreshStreaming() {
	s := m.cur()
	if s.streaming != nil {
		renderAssistant(s.streaming, m.contentWidth())
	}
	if s.thinking != nil && s.thinking.streaming {
		renderThinking(s.thinking, m.contentWidth())
	}
}

// discardStreamingFor drops a cut-short reply unfinalized, so its retry has nothing to duplicate.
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
	if s == m.cur() {
		m.mdDirty = true
	}
}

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

// reflowMarkdown re-renders at the current width, fixing resumed items seeded at the fallback.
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

// clearStrayWrites wipes subprocess terminal writes (e.g. malloc logs) the diff renderer keeps.
func clearStrayWrites() tea.Cmd { return tea.ClearScreen }

// repaintStrayWrites limits clearStrayWrites to once per turn.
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

// mdTickInterval backs off when glamour can't re-render within a tick, or renders would pile up.
func (m *FSModel) mdTickInterval() time.Duration {
	return min(max(mdTickFloor, 3*m.mdCost), mdTickCeiling)
}

// setVerbose drops every session's per-block expansions: ctrl+o is a mode, not a per-block toggle.
func (m *FSModel) setVerbose(v bool) {
	m.verbose = v
	for _, s := range m.sessions {
		s.collapse.clear()
	}
}

// renderItemLines separates items with a blank unless one attaches up; owners holds -1 for blanks.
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

// repaintItem re-renders an item in place; false (rebuild) if its height changed or search is up.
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

func (m *FSModel) repaintResizedItem(target transcriptItem) bool {
	if m.searching {
		return false
	}
	idx := slices.Index(m.cur().items, target)
	if idx < 0 {
		return false
	}
	start, end := -1, -1
	for i, owner := range m.lineOwner {
		if owner == idx {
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
	if len(rendered) == end-start {
		return m.repaintItem(target)
	}
	m.clearSelection()
	n := len(rendered)
	m.baseLines = slices.Replace(m.baseLines, start, end, make([]string, n)...)
	m.plainLines = slices.Replace(m.plainLines, start, end, make([]string, n)...)
	m.plainFull = slices.Replace(m.plainFull, start, end, make([]string, n)...)
	m.lineLinks = slices.Replace(m.lineLinks, start, end, make([][]linkSpan, n)...)
	m.lineOwner = slices.Replace(m.lineOwner, start, end, slices.Repeat([]int{idx}, n)...)
	m.tailStart += n - (end - start)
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

// repaintTail re-renders the live tail in place; false (caller rebuilds) when its height changed.
func (m *FSModel) repaintTail() bool {
	tail := m.tailLines(m.contentWidth(), m.tailStart)
	if len(tail) != len(m.tailRendered) || m.tailStart+len(tail) > len(m.baseLines) {
		return false
	}
	// Under an open search a stale tail is cheaper than a rebuild.
	if len(tail) == 0 || m.searching || slices.Equal(tail, m.tailRendered) {
		return true
	}
	m.tailRendered = tail
	m.writeContentLines(m.tailStart, tail)
	m.applyOverlays()
	return true
}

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

// rebuildAnchored keeps a scrolled-up reader's top item in place when every block changes height.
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

// applyOverlays paints search and selection over baseLines, cheap enough for every drag motion.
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
				on := underlineOn
				if i == curLine {
					on = reverseOn
				}
				out[i] = highlightRanges(out[i], m.searchRanges[i], on, false)
			}
		}
	}

	// A finished selection whose text no longer matches its rows was rewrapped, so drop it.
	// selText is unset mid-drag, and inputView paints input-box selections.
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

// busy reports a turn, `!` command or blocking fetch running, driving the spinner and progress bar.
func (m FSModel) busy() bool {
	return m.host.loading() || m.anyAgentRunning() || slices.ContainsFunc(m.sessions, func(s *agentSession) bool { return s.shell != nil })
}

// relayout keeps the viewport sized to whatever space the footer leaves.
func (m *FSModel) relayout() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	// A finishing child folds the list between keys, so re-anchor here, not at every mutation site.
	m.reanchorSwitcherCursor()
	// Settle the pane here, not on footerView's copy, or it re-renders and the scroll never sticks.
	if m.state == statePlanApprove {
		m.plan.render(m.width)
		m.plan.clampScroll(m.plan.budget(m.width, m.height))
		m.plan.setFeedbackWidth(m.width)
	}
	if m.state == stateConfirm && m.confirm.ruleRow {
		m.setRuleFieldWidth(m.width)
	}
	// View reuses this render, so the footer builds once per frame, not for measure and draw.
	footer, inputTop := m.footerView()
	m.footerCache = footer
	m.vp.SetWidth(m.width)
	m.vp.SetHeight(max(m.height-lipgloss.Height(m.footerCache), 1))
	// The footer's line 0 sits at screen row vp.Height(), directly below the viewport.
	if inputTop < 0 {
		m.inputBoxTop = -1
		m.inputBoxLines = 0
	} else {
		m.inputBoxTop = m.vp.Height() + inputTop
		m.inputBoxLines = lipgloss.Height(m.textarea.View())
	}
	// After the height the tail hangs from; here so queue and spinner mutators needn't refresh it.
	frozen := m.transcriptFrozen()
	off := m.vp.YOffset()
	if !m.repaintTail() {
		m.rebuild()
	}
	// Frozen, it skips the bottom-pin: a growing footer covers rows instead of scrolling the chat.
	switch {
	case frozen:
		// applyOverlays pins the bottom itself; restore the offset so a tick can't unfreeze it.
		m.vp.SetYOffset(off)
	case m.follow:
		m.vp.GotoBottom()
	}
}

// overlayOpen reports a surface or typeahead over the composer, which takes esc first.
func (m FSModel) overlayOpen() bool {
	return m.host.owner() != nil || m.paletteActive() || m.atPickerActive() || m.emojiPickerActive()
}

// transcriptFrozen reports whether an overlay owns the screen and the transcript must hold still.
func (m FSModel) transcriptFrozen() bool {
	if m.overlayOpen() {
		// A turn under the overlay keeps the pin, so its output stays in view above it.
		return m.cur().phase() == phaseIdle
	}
	switch m.footerState() {
	// The live turn and the agent's prompts keep the pin so recent output stays in view.
	case stateReady, stateAskUser, stateConfirm:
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

func (m FSModel) interruptTurn() (tea.Model, tea.Cmd) {
	// Only the root owns a goal; read before endTurn settles the status this reports on.
	goalPausing := m.activeID() == rootSessionID && m.sessions[0].agent.GoalStatus().Active
	rearm := m.denyInterruptedConfirms()
	s := m.cur()
	s.endTurn()
	m.finalizeStreamingFor(s)
	s.activity = ""
	s.interruptTool()
	if s.id == rootSessionID {
		m.markSubagentsInterrupted(false)
		// Deferred prompts died with the root turn's context; nextConfirm must not revive them.
		m.pendingAsk = nil
		m.pendingPlan = nil
	}
	m.state = stateReady
	m.textarea.Focus()
	// Only with nothing queued: restoring over queued text would revive a stale prompt. The queue
	// survives, since Esc stops the turn in flight, not what waits behind it.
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
	// Explicit, not inferred from the cancel, as clients cancel on normal turn ends too. Not the
	// typed-command path, whose echo would record an invocation nobody typed.
	return model, tea.Batch(rearm, cmd, m.pauseGoalCmd(goalPausing))
}

// pauseGoalCmd reports only a failure; the interrupt notice already said what happened.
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

// denyInterruptedConfirms fails only requests this interrupt stops, never others' unseen ones.
func (m *FSModel) denyInterruptedConfirms() tea.Cmd {
	kept := m.confirmQueue[:0]
	var cmds []tea.Cmd
	for _, q := range m.confirmQueue {
		if !m.stoppedByInterrupt(q.Session) {
			kept = append(kept, q)
			continue
		}
		q.Result <- ConfirmResult{Allowed: false}
		// Only showConfirm re-arms a parked request's pump, so one dropped unshown re-arms it here.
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

// stoppedByInterrupt reports if session stops too; a root interrupt stops only inline children.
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

func (m FSModel) interruptShell() (tea.Model, tea.Cmd) {
	m.cur().endShell()
	m.textarea.Focus()
	m.addNotice("  (interrupted)", dimStyle)
	m.rebuild()
	return m, nil
}

func (m FSModel) startTurn(echoUser string, prompt promptSpec, images []ImageAttachment) (tea.Model, tea.Cmd) {
	if echoUser != "" {
		m.cur().items = append(m.cur().items, &userItem{text: echoUser, who: m.agent.Username()})
	}
	m.follow = true
	if chats.IsOrgModel(m.agent.Model()) && m.agent.Allocation() == "" {
		m.pendingPrompt = prompt
		m.pendingImages = images
		m.rebuild()
		return m.openAllocationPicker()
	}
	turnCtx, cancel := context.WithCancel(m.ctx)
	s := m.cur()
	s.beginTurn(cancel)
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runAgentTurn(m.agent, turnCtx, prompt, images, s.id))
}

// steerCurrent delivers text into the running turn, or queues it if the turn just ended.
func (m FSModel) steerCurrent(text string) (tea.Model, tea.Cmd) {
	m.idleGen++
	s := m.cur()
	delivered, err := m.agent.Steer(m.ctx, m.expandPastes(text))
	if err != nil {
		// Queue it anyway: a failed delivery must not lose what was typed during a turn.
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
	m.follow = true
	m.rebuild()
	return m, nil
}

// startShell runs a `!` command; RunShellCommand records it and its output, and the result starts the turn that reacts to them.
func (m FSModel) startShell(command string) (tea.Model, tea.Cmd) {
	s := m.cur()
	s.items = append(s.items, &shellEchoItem{command: command})
	m.follow = true
	shellCtx, cancel := context.WithCancel(m.ctx)
	run := s.beginShell(command, cancel)
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runShellCmd(s, shellCtx, run))
}

// continueOnShellOutput runs the turn a finished `!` command's output is the
// content of, so the model reacts to it now rather than at the user's next
// message. Input queued while the command ran drains first and composes with
// the output instead of waiting behind the turn: a queued message becomes the
// prompt with the output just before it, a queued /model applies to this turn,
// and a queued `!` chains so one turn covers both outputs. The promptless turn
// runs only for main's own `!`, once the queue leaves main idle on screen; a
// child's `!` lands in main's conversation without a turn.
func (m FSModel) continueOnShellOutput(s *agentSession) (tea.Model, tea.Cmd) {
	model, cmd := m.drainQueue(nil)
	next, ok := model.(FSModel)
	if !ok || s != next.sessions[0] || next.cur() != s || !next.footerFree() || next.host.loading() || s.phase() != phaseIdle || s.turnInFlight() {
		return model, cmd
	}
	// Nothing typed started this turn, so an interrupt has nothing to hand back
	// to the composer; the prompt before the `!` line is not what was stopped.
	s.lastSent = ""
	model, turn := next.startTurn("", promptSpec{}, nil)
	return model, tea.Batch(cmd, turn)
}

// readOnlySlashCommands never mutate session state, so they run mid-turn instead of queueing.
var readOnlySlashCommands = map[string]bool{
	"cost":    true,
	"status":  true,
	"help":    true,
	"diff":    true,
	"version": true,
}

type skillsCommandResultMsg struct {
	from   *spinnerSurface
	args   string
	result string
	err    error
}

// runSkillsCommandCmd runs off the loop: /skills may scan or hash bundles.
func runSkillsCommandCmd(ctx context.Context, agent AgentRunner, args string, from *spinnerSurface) tea.Cmd {
	return func() tea.Msg {
		result, err := agent.HandleSlashCommand(ctx, "skills", args)
		return skillsCommandResultMsg{from: from, args: args, result: result, err: err}
	}
}

type clearCommandResultMsg struct {
	from   *switchSpinner
	result string
	err    error
}

// runClearCommandCmd runs off the loop: /clear's lease fsync and child wait would freeze the UI.
func runClearCommandCmd(ctx context.Context, agent AgentRunner, args string, from *switchSpinner) tea.Cmd {
	return func() tea.Msg {
		result, err := agent.HandleSlashCommand(ctx, "clear", args)
		return clearCommandResultMsg{from: from, result: result, err: err}
	}
}

type resumeSessionResultMsg struct {
	from     *switchSpinner
	sel      SessionInfo
	prevMode string
	err      error
}

// runResumeSessionCmd runs off the update loop: the switch waits out the old turn and children.
func runResumeSessionCmd(ctx context.Context, agent AgentRunner, sel SessionInfo, prevMode string, from *switchSpinner) tea.Cmd {
	return func() tea.Msg {
		return resumeSessionResultMsg{from: from, sel: sel, prevMode: prevMode, err: agent.ResumeSession(ctx, sel.Id)}
	}
}

func (s *agentSession) releaseCompact() {
	if s.compactCancel != nil {
		s.compactCancel()
		s.compactCancel = nil
	}
}

// abortCompaction stops compaction on teardown or interrupt, before it lands on settled history.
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

// runReadOnlyCommand runs inline during a turn, so it must never get a command that mutates state.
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
	// A leading `!` is always shell mode, never a message to the model; a bare `!` is a no-op.
	if strings.HasPrefix(text, "!") {
		command, ok := parseShellCmd(text)
		if !ok {
			return m, nil
		}
		return m.startShell(command)
	}
	m.cur().lastSent = text
	if cmdName, cmdArgs, isSlash := SplitSlashInvocation(text); isSlash {
		if model, cmd, ok := m.openOverlay(cmdName, cmdArgs); ok {
			return model, cmd
		}
		switch cmdName {
		case "resume":
			// Sessions are the root's; a child adopting one would append its transcript to it.
			root := m.sessions[0].agent
			m.openSurface(newSessionPickerSurface(root, m.workspace, m.banner, root.Model(), scopeCwd))
			return m, nil
		case "rewind":
			if m.activeID() != rootSessionID {
				m.addNotice("Rewind is only available from the main session.", errorStyle)
				m.rebuild()
				return m, nil
			}
			m.host.open(newRewindSurface(m.agent.RewindCheckpoints()))
			m.textarea.Blur()
			return m, nil
		case "auth":
			return m.handleAuthCommand(cmdArgs)
		case "remote-control", "rc":
			return m.handleRemoteCommand(cmdArgs)
		case "goal":
			return m.handleGoalCommand(cmdArgs)
		case "plan":
			return m.runPlanCommand(cmdArgs)
		}

		// Checked before MCP prompts so an mcp__-named user command stays reachable.
		if prompt, problem, ok := slashPromptSpec(m.agent, m.expandPastes(text)); ok {
			if problem != "" {
				m.addNotice(problem, errorStyle)
				m.rebuild()
				return m, nil
			}
			return m.startTurn(slashInvocationText(cmdName, cmdArgs), prompt, nil)
		}

		if strings.HasPrefix(cmdName, "mcp__") {
			s := newMCPPromptSpinner()
			m.openSurface(s)
			return m, s.start(fetchMCPPromptCmd(m.ctx, m.agent, cmdName, cmdArgs, s))
		}

		target := m.cur()
		if cmdName == "clear" {
			// /clear resets to the root window, so it acts on the root agent even from a child's.
			target = m.session(rootSessionID)
		}
		if target.turnInFlight() {
			// Mutating commands block on the agent's turn; waiting would freeze the UI, even the
			// permission prompt that turn may be about to raise.
			m.addNotice(stillWorking(target), dimStyle)
			m.rebuild()
			return m, nil
		}
		if cmdName == "skills" {
			s := newSpinnerSurface("Updating skills...")
			m.openSurface(s)
			return m, s.start(runSkillsCommandCmd(m.ctx, target.agent, cmdArgs, s))
		}
		if cmdName == "compact" {
			// A model round trip, so off the loop; the composer stays live to queue behind it.
			ctx, cancel := context.WithCancel(m.ctx)
			target.compactCancel = cancel
			target.compaction = &compactItem{start: time.Now(), spinnerFrame: m.blockSpinnerFrame()}
			// Echoed like a prompt: once closed, the progress block leaves no record of the ask.
			target.items = append(target.items,
				&userItem{text: slashInvocationText(cmdName, cmdArgs), who: m.agent.Username()},
				target.compaction)
			m.follow = true
			m.rebuild()
			return m, tea.Batch(m.spinner.Tick, runCompactCommandCmd(ctx, target.agent, cmdArgs, target.id, target.compaction))
		}
		if cmdName == "clear" {
			s := newSwitchSpinner()
			m.openSurface(s)
			return m, s.start(runClearCommandCmd(m.ctx, target.agent, cmdArgs, s))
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
	// Prune against every session's draft and queue, or a paste in another window's draft is lost.
	keep := []string{m.textarea.Value()}
	for _, s := range m.sessions {
		keep = append(keep, s.draft)
		keep = append(keep, s.queued...)
	}
	m.pruneImages(keep...)
	// The sent text and input history stay live too, so a rejected send can be
	// restored and ↑ can recall a message with its paste.
	m.prunePastes(append(append(keep, text), m.inputHistory...)...)
	return m.startTurn(linkifyImagePlaceholders(text, images), promptSpec{text: m.expandPastes(text)}, images)
}

// openOverlay opens the surface a bare overlay command names, if that overlay may open mid-turn.
func (m FSModel) openOverlay(name, args string) (tea.Model, tea.Cmd, bool) {
	switch {
	case name == "model" && args == "":
		model, cmd := m.openModelPicker(sessionModel)
		return model, cmd, true
	case name == "allocation" && args == "":
		model, cmd := m.openAllocationPicker()
		return model, cmd, true
	case name == "mcp" && args == "":
		m.openSurface(newMCPSurface(m.ctx, m.agent))
		return m, nil, true
	case name == "hooks" && args == "":
		// Only bare /hooks browses; trust|reload mutate config and take the slash path.
		m.openSurface(newHooksSurface(m.agent))
		return m, nil, true
	case name == "agents" && args == "":
		model, cmd := m.openAgentCenter()
		return model, cmd, true
	case name == "settings":
		m.openSettings()
		return m, nil, true
	case name == "effort" && args == "":
		e := newEffortSurface(m.agent, m.reduceMotion)
		m.openSurface(e)
		return m, e.armWave(), true
	}
	return m, nil, false
}

func stillWorking(s *agentSession) string {
	return s.name + " is still working; wait for its turn to finish."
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
		if !ok || !step.footerFree() || step.cur().phase() != phaseIdle || step.host.owner() != nil || step.cur().turnInFlight() || len(step.cur().queued) == 0 {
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

func (m *FSModel) seedHistory(items []HistoryItem) {
	m.seedHistoryInto(m.cur(), items)
}

// seedHistoryInto seeds s, not the viewed session: a peer can rewrite main under a child's window.
func (m *FSModel) seedHistoryInto(s *agentSession, items []HistoryItem) {
	seeded := buildTranscriptItems(items, s.agent.Model(), s.agent.Username(), m.contentWidth(), m.workspace, m.isPlanFile)
	s.items = append(s.items, seeded...)
	s.lastTool = nil
	if todos, ok := todosFromHistory(items); ok {
		s.todos = todos
	}
}

// assistantOpenAfter reports whether a header has rendered since the last user message or goal step.
func assistantOpenAfter(items []transcriptItem) bool {
	for _, it := range slices.Backward(items) {
		switch it.(type) {
		case *userItem, *goalProgressItem:
			return false
		case *assistantItem, *turnHeaderItem:
			return true
		}
	}
	return false
}

// buildTranscriptItems is shared by live resume and the read-only preview so the two can't diverge.
func buildTranscriptItems(items []HistoryItem, model, who string, width int, workspace string, isPlanFile func(string) bool) []transcriptItem {
	var out []transcriptItem
	open := false
	// A batch emits N tool_calls then N tool_results in order, so results pair FIFO. Every call,
	// hidden ones too, takes a slot, or a result lands on the wrong block.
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
			// The record names the file, so this shows the plan as it is now, or its path if gone.
			open = false
			out = append(out, &userItem{text: it.ToolName, who: who},
				&commandAnswerItem{text: planAnswerLine(it.ToolName, it.Text, width), style: dimStyle})
			if it.PlanBody != "" {
				out = append(out, &planItem{plan: it.PlanBody})
			}
		case "goal_progress":
			if it.Goal != nil {
				open = false
				out = append(out, &goalProgressItem{msg: *it.Goal})
			}
		case "goal_view":
			// The answer is the record: what /goal said when it ran, not a re-read like plan_view.
			open = false
			out = append(out, &userItem{text: it.ToolName, who: who},
				&commandAnswerItem{text: it.Text, style: lipgloss.NewStyle()})
		case "notice":
			// The notice's full report is for the model; the child's Task block is our record.
			if n := parseSubagentNotice(it.Text); n != nil {
				if !n.silent {
					out = append(out, &noticeItem{text: subagentDeliveryLine(n.description, n.id, "", n.preview, n.interim), detail: n.body, style: plainStyle, delivery: n})
				}
				continue
			}
			out = append(out, &noticeItem{text: "  " + strings.ReplaceAll(it.Text, "\n", "\n  "), style: dimStyle})
		case "thinking":
			out = appendThinking(out, &thinkingItem{raw: it.Text}, width)
		case "assistant":
			if strings.TrimSpace(it.Text) == interruptedMarker {
				// Filed as the assistant's, but a status written on interrupt, not an answer.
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
				// The plan is the whole argument, so it rebuilds as the live block, not a Q&A pair.
				pending = append(pending, &toolItem{})
				out = append(out, &planItem{plan: planFromArgs(it.ToolArgs)})
				continue
			}
			if hiddenTranscriptTool(it.ToolName) {
				// The answer is in a later tool_result; its slot keeps a mixed batch paired.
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
				// Rebuild the live Task widget, not the raw call whose args carry the whole prompt.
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
					// A detached call's record is its launch and completion notices.
					out = replaceWithBackgroundLaunch(out, b)
					break
				}
				b.summary = sanitizeLabel(firstNonEmptyLine(it.Text, 60))
			case *toolItem:
				b.result = it.Text
				b.done = true
				// History has no error flag, so check the text as live does, by the block's name.
				b.isError = resultFailed(b.name, it.Text)
			}
			pending = pending[1:]
		}
	}
	return out
}

// backgroundStartedPrefix must match the detachment notice subagent.go writes.
const backgroundStartedPrefix = "Started background subagent"

// interruptedMarker must match the message agent.go files when the user stops a turn.
const interruptedMarker = "[Request interrupted by the user.]"

// replaceWithBackgroundLaunch turns a replayed Task block into a row of the live launch tree.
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
