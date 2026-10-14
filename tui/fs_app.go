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
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/ai/chats"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// FSModel is pw code's alt-screen UI, owning a scrollable transcript instead of scrollback.
type FSModel struct {
	composer composer
	// agent is the viewed session's runner, kept in step with cur().
	agent  AgentRunner
	client *parallelworks.Client
	// catalog is the last fetched model list, which the model pickers open on; emptied on re-auth.
	catalog *modelCatalog

	ctx           context.Context
	banner        string
	workspace     string
	isPlanFile    func(string) bool
	resumeCommand func(id string) string

	host surfaceHost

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
	// ctrlEnterDistinct: the terminal reports ctrl+enter apart from enter, so the send-now line can name it.
	ctrlEnterDistinct bool

	hookStatus        string // "Running <event> hook…" while a sync hook dispatch is in flight
	idleGen           int    // invalidates armed idle_prompt notifications once anything happens
	repaintedThisTurn bool   // whether this turn already forced a stray-write repaint
	todosHidden       bool   // ctrl+t collapsed the pinned todo panel
	// hiddenSessions are the sessions h hid from the agents list until opened again; nothing saves the set.
	hiddenSessions map[string]bool
	// detach is an archive or delete of the session this window was in, run once the switch to a blank session lands.
	detach *agentCenterDetachMsg
	// worktree is the checkout a pick of a new worktree's session is opening, named to the user if the switch fails.
	worktree string
	// openAgents is the agentsKeymap open_agents binding, unbound by default.
	openAgents key.Binding
	// sessionWorkspace is where the root session runs, which a resume can move away from the launch workspace.
	sessionWorkspace string

	vp      viewport.Model
	spinner spinner.Model

	width  int
	height int

	pendingPrompt promptSpec
	pendingImages []ImageAttachment
	// pendingEcho becomes the turn's unread prompt only once a pick starts the turn.
	pendingEcho *unreadPrompt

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
	// sendNowArmed: ctrl+x came first, so ctrl+s sends now.
	sendNowArmed bool

	// exitStoppedTurn records that the user left by stopping main's turn, which the exit message says.
	exitStoppedTurn bool
	// exitMovedShell is the `!` command the user left running in the background, which the exit message names.
	exitMovedShell string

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

	history := cfg.Agent.LoadInputHistory()
	var resumeHist []HistoryItem
	if cfg.ResumeHistory {
		resumeHist = cfg.Agent.ConversationHistory()
		history = seedFromConversation(history, resumeHist)
	}

	m := FSModel{
		agent:            cfg.Agent,
		composer:         composer{textarea: ta, commands: cfg.Commands, inputHistory: history, historyIdx: len(history)},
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
		sessionWorkspace: cfg.SessionWorkspace,
		resumeCommand:    cfg.ResumeCommand,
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
		m.composer.seedImageCounter(resumeHist)
		m.composer.seedPasteCounter(resumeHist)
		m.populateSubagentRows()
	}
	return m
}

// ExitStoppedTurn reports whether the user left by stopping main's turn.
func (m FSModel) ExitStoppedTurn() bool { return m.exitStoppedTurn }

// ExitMovedShell is the `!` command the user left running in the background, if any.
func (m FSModel) ExitMovedShell() string { return m.exitMovedShell }

func (m FSModel) Init() tea.Cmd {
	cmds := []tea.Cmd{fetchUsernameCmd(m.ctx, m.agent), m.startup, tea.RequestBackgroundColor}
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
	cmd = tea.Batch(cmd, fm.showPrompt())
	fm.composer.setFocus(fm.composerFocused())
	// A surface eats a drag's release; left set, the next hover grows a phantom selection.
	if fm.host.owner() != nil {
		fm.selecting = false
		fm.selShown = false
	}
	// Hover fires constantly and can't change the layout, bar a surface's highlight.
	if _, isMotion := msg.(tea.MouseMotionMsg); isMotion && !fm.selecting && fm.host.owner() == nil {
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
		if fm.composer.value() != fm.peerDraft {
			fm.composer.setValue(fm.peerDraft)
			fm.lastDraft = fm.peerDraft
		}
	}
	// Mirrors keystrokes to other windows; the sender debounces, so this is one compare per Update.
	if draft := fm.composer.value(); draft != fm.lastDraft {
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
		agentStreamChunkMsg, agentReasoningMsg, agentRetractMsg, agentNoticeMsg, agentUserNoteMsg,
		agentToolStartMsg, agentToolUpdateMsg, agentToolEndMsg, agentTurnDoneMsg, agentErrorMsg,
		SubagentEventMsg:
		return nil
	case ConfirmRequestMsg, AskUserRequestMsg, PlanRequestMsg, approvalResolvedMsg, planEditedMsg:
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
	return m.host.owner() == nil
}

// composerFocused hides the composer's cursor while the agent list has the keys, to show where they land.
func (m FSModel) composerFocused() bool {
	return m.composerActive() && !m.inAgentList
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
		// A turn sent before the rewind lands would race it truncating the conversation.
		s := newSpinnerSurface("Rewinding...")
		m.openSurface(s)
		return m, s.start(func() tea.Msg {
			result, err := m.agent.Rewind(m.ctx, msg.checkpoint.ID, msg.mode)
			return rewindResultMsg{from: s, result: result, err: err}
		})

	case approveIntentMsg:
		return m, func() tea.Msg {
			return approveResultMsg{err: m.agent.ApproveReviewDenial(m.ctx, msg.denial.Id)}
		}

	case approveResultMsg:
		if msg.err != nil {
			m.addNotice("Could not approve: "+msg.err.Error(), errorStyle)
		} else {
			m.addNotice("Approved one retry of the selected denied action.\nThe model is told it was approved, and auto-review still checks the retry.", dimStyle)
		}
		m.rebuild()
		return m, nil

	case rewindResultMsg:
		if !m.host.close(msg.from) {
			return m, nil
		}
		if msg.err != nil {
			m.addNotice("Could not rewind: "+msg.err.Error(), errorStyle)
			m.rebuild()
			return m.drainQueue(nil)
		}
		if msg.result.Mode == RewindConversation || msg.result.Mode == RewindCodeAndConversation {
			m.cur().items = nil
			m.seedHistory(m.agent.ConversationHistory())
			m.composer.setValue(msg.result.Prompt)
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
		return m.drainQueue(nil)

	case tea.PasteMsg:
		path, image := imagePasteMarkerPath(msg.Content)
		// The composer isn't focused under a surface, so only a surface that takes text gets a paste.
		if m.host.owner() != nil {
			if image {
				return m, nil
			}
			if res, cmd, took := m.host.paste(msg.Content); took {
				return m.applySurfaceResult(res, cmd)
			}
			return m, nil
		}
		if !m.composerActive() {
			return m, nil
		}
		// A paste lands in the composer, so like a typed key it takes the caret from the agent list.
		if m.inAgentList {
			m.leaveAgentList()
		}
		if image {
			if err := m.composer.attachImageFile(m.agent, path); err != nil {
				m.addNotice("Could not attach image: "+err.Error(), errorStyle)
				m.rebuild()
				return m, nil
			}
			_ = os.Remove(path)
			m.refreshCompletions()
			return m, nil
		}
		if shouldCollapsePaste(msg.Content) {
			return m.pasteText(msg.Content)
		}
		cmd := m.typeIntoComposer(msg)
		m.composer.absorbDroppedImages(m.agent)
		m.refreshCompletions()
		if nm, c := m.maybeStartAuthPromptFromInput(); c != nil {
			return nm, c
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
			m.composer.textarea.InsertString(msg.text)
			m.composer.enterShellMode()
			m.composer.noteBufferEdited()
			m.refreshCompletions()
			return m, nil
		}
		if err := m.composer.attachImage(m.agent, msg.data, msg.mime); err != nil {
			m.addNotice("Could not attach image: "+err.Error(), errorStyle)
			m.rebuild()
			return m, nil
		}
		m.refreshCompletions()
		return m, nil

	case tea.KeyboardEnhancementsMsg:
		m.ctrlEnterDistinct = msg.SupportsKeyDisambiguation()
		return m, nil

	case tea.WindowSizeMsg:
		first := m.width == 0
		m.width = msg.Width
		m.height = msg.Height
		m.composer.textarea.SetWidth(max(m.width, 12))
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
			if echo := m.stampRunningShell(); echo != nil && !m.repaintItem(echo) {
				m.rebuild()
			}
			if m.offerBackgroundForRunningCall() {
				m.rebuild()
			}
			if item := m.cur().compaction; item != nil {
				item.spinnerFrame = m.blockSpinnerFrame()
				item.phase++
				if !m.repaintItem(item) {
					m.rebuild()
				}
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
			// Ours is already consuming, and the pump blocks on an unread channel, so drain it
			// and reseed when ours ends.
			s.historyStale = true
			go func() {
				for range msg.Events {
				}
			}()
			return m, nil
		}
		if msg.Cancel != nil {
			s.beginTurn(context.CancelFunc(msg.Cancel))
			s.takeBack = msg.TakeBack
		}
		s.openTurn(msg.Events)
		if !msg.StartedAt.IsZero() {
			s.turnStart = msg.StartedAt
		}
		// This window typed nothing that started the turn, so an error must not hand
		// back its own earlier, already-answered message.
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
		prompt := &userItem{text: msg.Text, who: m.agent.Username()}
		root.items = append(root.items, prompt)
		// While this window holds its own turn it won't adopt the peer's, so this isn't its turn's prompt.
		if root.events == nil && root.cancelTurn == nil {
			root.unread = &unreadPrompt{item: prompt}
		}
		// A peer sent the shared draft; empty ours too, or it sits here ready to send twice.
		m.peerDraft, m.peerDraftPending = "", false
		if strings.TrimSpace(m.composer.value()) == msg.Text {
			m.composer.clearDraft()
			m.lastDraft = ""
		}
		m.rebuild()
		return m, nil

	case PeerDraftMsg:
		// Update's tail applies it once the composer can take it.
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

	case agentPromptReadMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		s.unread = nil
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

	case agentUserNoteMsg:
		// Every window draws a steered message where the model read it; the one that sent it stops showing it pending.
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		m.finalizeStreamingFor(s)
		text := msg.Content
		if i := slices.IndexFunc(s.steered, func(n steeredNote) bool { return n.readAs(msg.NoteID, msg.Content) }); i >= 0 {
			text = s.steered[i].text
			s.steered = slices.Delete(s.steered, i, i+1)
		}
		s.items = append(s.items, &userItem{text: text, who: s.agent.Username()})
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
			t := &toolItem{name: msg.Name, args: msg.Args, startLine: msg.StartLine, planFile: planFileEdit(msg.Name, msg.Args, m.isPlanFile), started: time.Now()}
			s.items = appendToolBlock(s.items, t)
			s.lastTool = t
		}
		if m.isActive(msg.Session) {
			m.rebuild()
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case idleNotifyMsg:
		if msg.Gen == m.idleGen && m.cur().phase() == phaseIdle && m.host.owner() == nil {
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
		// A note the turn ended without reading, past its step limit or behind a hook, runs next instead of waiting dimmed.
		if len(s.steered) > 0 {
			s.queued = m.takeBackPending(s)
		}
		if s.historyStale {
			m.reseedFromHistory(s)
		}
		if s.id != rootSessionID {
			// A prompted turn makes this the freshest child, or the fold hides the one just used.
			s.doneAt = time.Now()
		}
		if !active {
			if start := m.startQueuedTurn(s); start != nil {
				return m, start
			}
			return m, nil
		}
		promptShown := m.host.shownPrompt() != nil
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
		if promptShown {
			return m, nil
		}
		// Background results still pending mean the daemon's continuation runs next, not a wait for input.
		if msg.Session == rootSessionID && !s.agent.PendingSubagentWork() {
			m.idleGen++
			gen := m.idleGen
			return m.drainQueue([]tea.Cmd{tea.Tick(time.Minute, func(time.Time) tea.Msg {
				return idleNotifyMsg{Gen: gen}
			})})
		}
		return m.drainQueue(nil)

	case shellResultMsg:
		return m.landShellResult(msg)

	case shellProgressMsg:
		// The spinner's tick draws it.
		if echo := msg.run.echo; echo != nil {
			echo.tail, echo.lines = msg.progress.Tail, msg.progress.Lines
		}
		return m, readShellProgress(msg.run, msg.updates)

	case authResultMsg:
		return m.applyAuthResult(msg)

	case signInMsg:
		return m.handleSignIn(msg)

	case agentErrorMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		unread := s.unread
		m.finalizeStreamingFor(s)
		s.endTurn()
		if msg.Interrupted {
			// Stopped elsewhere: a window that stops a turn ends it itself.
			s.activity = "idle"
			s.interruptTool()
			if unread != nil {
				m.takeBackPrompt(s, unread)
			} else {
				m.addNoticeTo(s, "  (interrupted)", dimStyle)
			}
		} else {
			s.activity = "error"
			s.failed = true
			s.items = append(s.items, &noticeItem{text: "Agent error: " + msg.Err.Error(), style: errorStyle, local: true})
		}
		returned := m.returnPending(s)
		if !m.isActive(msg.Session) {
			return m, nil
		}
		if !returned && !msg.Interrupted && failedBeforeReply(s) {
			m.composer.restoreLastSent(s.lastSent)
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
		m.addNotice("Error fetching models: "+msg.Err.Error(), errorStyle)
		m.rebuild()
		return m, nil

	case allocationsLoadedMsg:
		if len(msg.Allocations) == 0 {
			m.returnPendingPrompt()
			m.addNotice("No allocations available. Contact your org admin to get access to an allocation.", errorStyle)
			m.rebuild()
		}
		return m, nil

	case allocationsErrMsg:
		m.returnPendingPrompt()
		m.addNotice("Error fetching allocations: "+msg.Err.Error(), errorStyle)
		m.rebuild()
		return m, nil

	case HookStatusMsg:
		m.hookStatus = msg.Text
		return m, nil

	case MCPStatusMsg:
		m.composer.commands = mergeMCPPromptCommands(m.composer.commands, m.agent.MCPPromptCommands())
		// Only failures are announced; a healthy connection is the norm, and /mcp lists servers.
		if msg.Err != nil {
			m.addNotice(mcpStatusNotice(msg), plainStyle)
			m.rebuild()
		}
		return m, nil

	case mcpRefreshMsg:
		m.composer.commands = mergeMCPPromptCommands(m.composer.commands, m.agent.MCPPromptCommands())
		return m, nil

	case CommandsChangedMsg, skillsChangedMsg:
		m.composer.reloadCommands(m.agent)
		return m, nil

	case mcpPromptResultMsg:
		if !m.host.close(msg.from) {
			return m, nil
		}
		if msg.err != nil {
			m.addNotice("Error: "+msg.err.Error(), errorStyle)
			m.rebuild()
			return m.drainQueue(nil)
		}
		return m.startTurn(msg.echo, promptSpec{text: msg.prompt}, nil)

	case usageCommandResultMsg:
		// The window that asked may have closed; what it held is not the next one's to show.
		s := m.session(msg.session)
		if s == nil {
			return m, nil
		}
		if msg.err != nil {
			m.addNoticeTo(s, "Error: "+msg.err.Error(), errorStyle)
		} else {
			m.addNoticeTo(s, msg.result, lipgloss.NewStyle())
		}
		m.rebuild()
		return m, nil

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

	case runningTaskMsg:
		return m.answerRunningTask(msg.choice)

	case stoppedForExitMsg:
		m.host.close(msg.from)
		if msg.pauseFailed != nil {
			// Staying, the stop stands as Cancel task's does, so what waited behind the turn goes ahead.
			next, noticeCmd := m.update(msg.pauseFailed)
			model, cmd := next.(FSModel).nextConfirm()
			return model, tea.Batch(noticeCmd, cmd)
		}
		m.quitting = true
		m.exitStoppedTurn = msg.main
		return m, tea.Quit

	case forkedMsg:
		if !m.host.close(msg.from) {
			return m, nil
		}
		if msg.err != nil {
			return m.update(noticeMsg{text: "Error: " + msg.err.Error(), style: errorStyle})
		}
		notice := msg.res.Output + "\nOpen it: " + m.resumeCommand(msg.res.Id)
		m.agent.RecordCommandOutput("fork", msg.prompt, notice)
		return m.update(noticeMsg{text: notice, style: lipgloss.NewStyle()})

	case skillsCommandResultMsg:
		if !m.host.close(msg.from) {
			return m, nil
		}
		if msg.err != nil {
			m.addNotice("Error: "+msg.err.Error(), errorStyle)
		} else {
			m.composer.reloadCommands(m.agent)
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
				return m.resumeSelected(msg.sel, false)
			}
			if choice := newWorkspaceChoice(msg.sel, m.workspace, m.sessions[0].agent.Remote()); choice != nil {
				m.openSurface(choice)
				return m, nil
			}
			return m.resumeSelected(msg.sel, false)
		}
		return m.leaveSessionPicker()

	case workspaceChosenMsg:
		return m.resumeSelected(msg.sel, msg.moveHere)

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
		return m.resumeSelected(info, false)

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
		// The surface closed on it, so show it and run what queued behind the surface.
		m.follow = true
		m.rebuild()
		return m.drainQueue(nil)

	case resumeSessionResultMsg:
		if !m.host.close(msg.from) {
			return m, nil
		}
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
		m.sessionWorkspace = msg.resumed.Workspace
		m.banner = msg.resumed.Banner
		// A session from another workspace brings that workspace's skills and custom commands.
		m.composer.reloadCommands(m.agent)
		// Keep the agent's children: it drives the resumed session now, and clearing would end that session's.
		m.resetToRootSession(false)
		hist := m.agent.ConversationHistory()
		m.composer.inputHistory = seedFromConversation(m.agent.LoadInputHistory(), hist)
		m.composer.historyIdx = len(m.composer.inputHistory)
		// Pending pastes are the previous session's; recalled prompts must not attach them here.
		m.composer.resetImages()
		m.composer.resetPastes()
		m.composer.seedImageCounter(hist)
		m.composer.seedPasteCounter(hist)
		m.clearSelection()
		m.cur().items = nil
		m.appendBanner(m.cur())
		m.addNotice("⏷ Resumed session — "+msg.sel.Title(), dimStyle)
		if msg.moved {
			m.addNotice("Now runs in "+homePath(m.workspace)+" instead of "+homePath(msg.sel.Workspace), dimStyle)
		}
		// Resume restores the recorded mode, which can grant more than this run had; the status
		// line alone is too quiet for authority the user did not just choose.
		if cur := m.agent.PermissionModeString(); cur != msg.prevMode {
			m.addNotice("Permission mode: "+cur+" (was "+msg.prevMode+"), restored from the resumed session", errorStyle)
		}
		m.seedHistory(hist)
		// After seedHistory, so the revived children can claim the task blocks it rebuilt.
		m.populateSubagentRows()
		// Only now: the reset above would deny the session's waiting prompts and stop its running turn.
		msg.resumed.StartFeed()
		m.follow = true
		m.reduceMotion = m.agent.ReduceMotionEnabled()
		m.mouseClicks = m.agent.MouseClicksEnabled()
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
			return m.drainQueue(nil)
		}
		m.detach = &msg
		return m.resumeSelected(info, false)

	case AskUserRequestMsg:
		m.host.enqueue(newAskPrompt(msg))
		return m, watchApproval(msg.Done)

	case initialPromptMsg:
		prompt := m.initialPrompt
		m.initialPrompt = ""
		if prompt == "" {
			return m, nil
		}
		if m.cur().phase() == phaseIdle && m.host.owner() == nil {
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

	case goalCommandResultMsg:
		return m.applyGoalCommandResult(msg)
	case goalConditionMsg:
		return m.applyGoalCondition(msg)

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
		if m.browsingAgents() && !m.switcherVisible() {
			// The list emptied under the caret, which would keep the composer's cursor hidden.
			m.leaveAgentList()
		}
		return m, nil

	case PlanRequestMsg:
		// The root's runner: over a child's window, setting the mode would narrow the subagent instead.
		root := m.session(rootSessionID).agent
		m.host.enqueue(newPlanPrompt(m.ctx, msg, root, root.Remote()))
		return m, watchApproval(msg.Done)

	case planEditedMsg:
		// The pane takes /plan open's edit too while it shows: the file is the plan it would approve.
		if p, ok := m.host.owner().(*planPrompt); ok && (msg.pane == nil || msg.pane == p) {
			res, cmd := m.host.update(msg)
			return m.applySurfaceResult(res, cmd)
		}
		return m.planCommandEdited(msg)

	case planShownMsg:
		root := m.session(rootSessionID)
		root.items = append(root.items, &planItem{plan: msg.plan})
		m.follow = true
		m.rebuild()
		return m, nil

	case planDecidedMsg:
		root := m.session(rootSessionID)
		if msg.note != "" {
			root.items = append(root.items, &userItem{text: msg.note, who: m.agent.Username()})
		}
		m.addNoticeTo(root, msg.outcome, msg.style)
		m.rebuild()
		return m.nextConfirm()

	case planRevisedMsg:
		if msg.plan != "" {
			m.replacePlanItem(msg.plan)
		}
		m.addNoticeTo(m.session(rootSessionID), msg.notice, msg.style)
		m.rebuild()
		return m, nil

	case ConfirmRequestMsg:
		// Requests wait first in, first out; showPrompt puts the head on screen once nothing holds it.
		m.host.enqueue(m.newConfirm(msg))
		return m, watchApproval(msg.Done)

	case confirmDecisionMsg:
		// The main session's history records its own calls' answers, so a reseed redraws those under the call.
		m.cur().items = append(m.cur().items, &noticeItem{text: m.confirmDecisionLabel(msg), style: plainStyle, local: msg.agent != "" || m.cur().id != rootSessionID})
		m.rebuild()
		return m.nextConfirm()

	case agentDecisionMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		m.applyDecision(s, msg.Decision)
		return m, readNextAgentEvent(s.events, msg.Session)

	case askAnsweredMsg:
		// On the asker: the root can ask over a child, whose transcript reseeds from history.
		root := m.sessions[0]
		root.items = append(root.items, &askAnswerItem{question: msg.question, answer: msg.answer})
		m.rebuild()
		return m.nextConfirm()

	case stopPromptOwnerMsg:
		return m.stopPromptOwner(msg.session)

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
	// Questions and plans note in the root's transcript; confirms, where shown.
	owner := m.cur()
	p, shown := m.host.dismiss(done)
	switch {
	case p != nil && !shown:
		// It never showed, so the stream it rode in on still waits on it.
		return m, m.rearmPromptPump(p)
	case p != nil:
		if _, ok := p.(notesToRoot); ok {
			owner = m.sessions[0]
		}
	default:
		return m, nil
	}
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

// newConfirm builds a permission prompt; a request that carries no mode reads its session's.
func (m FSModel) newConfirm(msg ConfirmRequestMsg) *confirmPrompt {
	var away string
	if s := m.session(msg.Session); s != nil {
		away = s.name
	}
	modes := modeSource(m.agent)
	if s := m.sessionByID[msg.Session]; s != nil && s.agent != nil {
		modes = s.agent
	}
	return newConfirmPrompt(msg, away, modes)
}

// showPrompt waits out an open surface.
func (m *FSModel) showPrompt() tea.Cmd {
	dropped := m.dropResolvedPrompts()
	p := m.host.waitingPrompt()
	if p == nil || m.host.userSurface() != nil {
		return dropped
	}
	m.closeSearch()
	// Leave the agent list so ↑/↓/enter drive the prompt, not the switcher.
	m.inAgentList = false
	m.host.show(graceNow())
	res, cmd := m.host.update(promptShownMsg{viewed: m.activeID()})
	next, shown := m.applySurfaceResult(res, cmd)
	if fm, ok := next.(FSModel); ok {
		*m = fm
	}
	m.rebuild()
	return tea.Batch(dropped, shown, m.rearmPromptPump(p))
}

// dropResolvedPrompts takes out prompts answered before they showed; their streams still move on.
func (m *FSModel) dropResolvedPrompts() tea.Cmd {
	shown := m.host.shownPrompt()
	gone := m.host.dismissWhere(func(p prompt) bool { return p != shown && alreadyResolved(p.resolved()) })
	cmds := make([]tea.Cmd, 0, len(gone))
	for _, p := range gone {
		cmds = append(cmds, m.rearmPromptPump(p))
	}
	return tea.Batch(cmds...)
}

// rearmPromptPump continues the event stream a prompt rode in on, which waits while the prompt does.
func (m FSModel) rearmPromptPump(p prompt) tea.Cmd {
	if p.chain() == "" {
		return nil
	}
	s := m.session(p.chain())
	if s == nil || s.events == nil {
		return nil
	}
	return readNextAgentEvent(s.events, s.id)
}

// startQueuedTurn alone drains a background session's queue; drainQueue drains the viewed one.
func (m *FSModel) startQueuedTurn(s *agentSession) tea.Cmd {
	if s == m.cur() || s.turnInFlight() || len(s.queued) == 0 {
		return nil
	}
	for len(s.queued) > 0 {
		text := s.queued[0]
		s.queued = s.queued[1:]
		prompt := promptSpec{text: m.composer.expandPastes(text)}
		if resolved, problem, ok := slashPromptSpec(s.agent, prompt.text); ok {
			if problem != "" {
				s.items = append(s.items, &noticeItem{text: problem, style: errorStyle, local: true})
				continue
			}
			prompt = resolved
		}
		item := &userItem{text: text, who: s.agent.Username()}
		s.unread = &unreadPrompt{item: item, typed: text}
		s.items = append(s.items, item)
		s.lastSent = text
		turnCtx := s.beginOwnTurn(m.ctx)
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
	m.composer.resetImages()
	m.composer.resetPastes()
	m.clearSelection()
	m.appendBanner(m.cur())
	m.addNotice(notice, dimStyle)
	m.follow = true
	m.rebuild()
	return clearStrayWrites()
}

// nextConfirm leaves a queued prompt to showPrompt, and with none left drains the viewed session's queue.
func (m FSModel) nextConfirm() (tea.Model, tea.Cmd) {
	dropped := m.dropResolvedPrompts()
	if m.host.prompting() {
		return m, dropped
	}
	next, cmd := m.drainQueue(nil)
	return next, tea.Batch(dropped, cmd)
}

// dropPrompts cancels the prompts drop picks, on screen or waiting, as their requesters are stopped.
func (m *FSModel) dropPrompts(drop func(prompt) bool) {
	gone := m.host.dismissWhere(drop)
	for _, p := range gone {
		p.cancel()
	}
}

// stopPromptOwner stops the session a prompt dismissed with ctrl+c belonged to, not the viewed one.
func (m FSModel) stopPromptOwner(owner string) (tea.Model, tea.Cmd) {
	// interruptTurn fits only the root owning it on screen; stopSession also reaches a child's initial task.
	if (owner == "" || owner == rootSessionID) && m.activeID() == rootSessionID {
		return m.interruptTurn()
	}
	target := owner
	if target == "" {
		target = rootSessionID
	}
	for i, s := range m.sessions {
		if s.id == target {
			m.stopSession(i)
			break
		}
	}
	m.rebuild()
	return m.nextConfirm()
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
		m.inputBoxLines = lipgloss.Height(m.composer.textarea.View())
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

// overlayOpen reports a user surface or typeahead over the composer, which takes esc first.
func (m FSModel) overlayOpen() bool {
	return m.host.userSurface() != nil || m.typeaheadOpen()
}

func (m FSModel) typeaheadOpen() bool {
	return m.paletteActive() || m.atPickerActive() || m.emojiPickerActive()
}

// transcriptFrozen reports whether an overlay owns the screen and the transcript must hold still.
func (m FSModel) transcriptFrozen() bool {
	if s := m.host.owner(); s != nil {
		_, live := s.(liveTranscript)
		// A running turn keeps the pin under a user surface, so its output stays in view; a prompt doesn't.
		_, asked := s.(prompt)
		return !live && (asked || m.cur().phase() == phaseIdle)
	}
	return m.typeaheadOpen() && m.cur().phase() == phaseIdle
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
	goalPausing := m.pausesGoal()
	m.stopTurn(goalPausing)
	// A surviving background child's request may still be queued; show it.
	model, cmd := m.nextConfirm()
	// Explicit, not inferred from the cancel, as clients cancel on normal turn ends too. Not the
	// typed-command path, whose echo would record an invocation nobody typed.
	return model, tea.Batch(cmd, m.pauseGoalCmd(goalPausing))
}

// pausesGoal is read before the stop settles the status it reports; only the root owns a goal.
func (m FSModel) pausesGoal() bool {
	return m.activeID() == rootSessionID && m.sessions[0].agent.GoalStatus().Active
}

// stopTurn stops the viewed window's turn; goalPausing only words the notice.
func (m *FSModel) stopTurn(goalPausing bool) {
	m.dropPrompts(func(p prompt) bool { return m.stoppedByInterrupt(p.session()) })
	s := m.cur()
	// Ahead of the stop, whose batch boundary would otherwise hand the model what goes back to the composer.
	pending := m.takeBackPending(s)
	unread := s.stopTurn()
	m.finalizeStreamingFor(s)
	s.activity = ""
	s.interruptTool()
	if s.id == rootSessionID {
		m.markSubagentsInterrupted(false)
	}
	if unread != nil {
		m.takeBackPrompt(s, unread)
	}
	m.returnToDraft(s, pending)
	if unread == nil || goalPausing {
		notice := "  (interrupted)"
		if goalPausing {
			notice += " — goal paused; /goal resume to pick it back up"
		}
		m.addNotice(notice, dimStyle)
	}
	m.rebuild()
}

// takeBackPrompt removes a prompt the model never read, which the window that sent it gets back to edit.
func (m *FSModel) takeBackPrompt(s *agentSession, prompt *unreadPrompt) {
	s.items = slices.DeleteFunc(s.items, func(it transcriptItem) bool { return it == transcriptItem(prompt.item) })
	if prompt.typed == "" {
		return
	}
	if m.isActive(s.id) {
		m.composer.setValue(withDraft(m.composer.value(), prompt.typed))
		return
	}
	s.draft = withDraft(s.draft, prompt.typed)
}

// withDraft hands a prompt back after what was typed since, so neither is lost.
func withDraft(draft, prompt string) string {
	if strings.TrimSpace(draft) == "" {
		return prompt
	}
	return draft + " " + prompt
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
	s := m.cur()
	s.endShell()
	m.returnPending(s)
	m.addNotice("  (interrupted)", dimStyle)
	m.rebuild()
	return m, nil
}

// handleApproveCommand opens /approve's list of the main session's recent auto-review denials.
func (m FSModel) handleApproveCommand() (tea.Model, tea.Cmd) {
	if m.activeID() != rootSessionID {
		m.addNotice("/approve is only available from the main session.", errorStyle)
		m.rebuild()
		return m, nil
	}
	denials := m.agent.ReviewDenials()
	if len(denials) == 0 {
		m.addNotice("No recent auto-review denials in this session.\nDenials are recorded after auto-review rejects an action.", dimStyle)
		m.rebuild()
		return m, nil
	}
	m.openSurface(newApproveSurface(denials))
	return m, nil
}

func (m FSModel) startTurn(echoUser string, prompt promptSpec, images []ImageAttachment) (tea.Model, tea.Cmd) {
	s := m.cur()
	var echo *unreadPrompt
	if echoUser != "" {
		echo = &unreadPrompt{item: &userItem{text: echoUser, who: m.agent.Username()}, typed: s.lastSent}
		s.items = append(s.items, echo.item)
	}
	m.follow = true
	if chats.IsOrgModel(m.agent.Model()) && m.agent.Allocation() == "" {
		m.pendingPrompt = prompt
		m.pendingImages = images
		m.pendingEcho = echo
		m.rebuild()
		return m.openAllocationPicker()
	}
	s.unread = echo
	turnCtx := s.beginOwnTurn(m.ctx)
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runAgentTurn(m.agent, turnCtx, prompt, images, s.id))
}

// steerCurrent delivers text into the running turn, or queues it if the turn just ended.
func (m FSModel) steerCurrent(text string) (tea.Model, tea.Cmd) {
	m.idleGen++
	s := m.cur()
	sent := m.composer.expandPastes(text)
	id, delivered, err := m.agent.Steer(m.ctx, sent)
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
	m.follow = true
	s.steered = append(s.steered, steeredNote{text: text, sent: sent, id: id})
	m.rebuild()
	return m, nil
}

// sendNow sends what is typed, then has the viewed session's turn take its steered messages at once.
func (m FSModel) sendNow() (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	if strings.TrimSpace(m.composer.value()) != "" {
		var model tea.Model
		model, cmd = m.submitComposer()
		next, ok := model.(FSModel)
		if !ok {
			return model, cmd
		}
		m = next
	}
	s := m.cur()
	if !s.canSendNow() {
		return m, cmd
	}
	if err := s.agent.SendNow(m.ctx); err != nil {
		m.addNotice("Could not send now: "+err.Error(), errorStyle)
		m.rebuild()
	}
	return m, cmd
}

// returnPending hands s's pending messages back to its draft, ahead of what is typed there.
func (m *FSModel) returnPending(s *agentSession) bool {
	return m.returnToDraft(s, m.takeBackPending(s))
}

func (m *FSModel) returnToDraft(s *agentSession, texts []string) bool {
	if len(texts) == 0 {
		return false
	}
	if s != m.cur() {
		s.draft = joinDraft(texts, s.draft)
		return true
	}
	m.composer.setValue(joinDraft(texts, m.composer.value()))
	return true
}

// takeBackPending empties s's pending messages; one the model already has shows as sent instead.
func (m *FSModel) takeBackPending(s *agentSession) []string {
	texts, read := m.withdrawPending(s)
	for _, n := range read {
		s.items = append(s.items, &userItem{text: n.text, who: s.agent.Username()})
	}
	return texts
}

// withdrawPending empties s's pending messages into the texts taken back and the steered notes the model already has.
func (m *FSModel) withdrawPending(s *agentSession) (texts []string, read []steeredNote) {
	var ids []string
	for _, n := range s.steered {
		if n.id != "" {
			ids = append(ids, n.id)
		}
	}
	var withdrawn []string
	if len(ids) > 0 {
		// A failed request takes nothing back; the daemon still holds them for the model.
		withdrawn, _ = s.agent.WithdrawSteers(m.ctx, ids)
	}
	for _, n := range s.steered {
		if n.id != "" && slices.Contains(withdrawn, n.id) {
			texts = append(texts, n.text)
			continue
		}
		read = append(read, n)
	}
	texts = append(texts, s.queued...)
	s.steered, s.queued = nil, nil
	return texts, read
}

func joinDraft(texts []string, draft string) string {
	if strings.TrimSpace(draft) != "" {
		texts = append(texts, draft)
	}
	return strings.Join(texts, "\n")
}

// startShell runs a `!` command; RunShellCommand records it and its output, and the session starts a turn that replies to them.
func (m FSModel) startShell(command string) (tea.Model, tea.Cmd) {
	s := m.cur()
	echo := &shellEchoItem{command: command, local: true, running: true}
	s.items = append(s.items, echo)
	m.follow = true
	shellCtx, cancel := context.WithCancel(m.ctx)
	run := s.beginShell(command, cancel)
	run.echo = echo
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runShellCmd(s, shellCtx, run))
}

// landShellResult draws a `!` run's output where it ran, opens the session's reply, and runs what queued behind the run.
func (m FSModel) landShellResult(msg shellResultMsg) (tea.Model, tea.Cmd) {
	s := msg.from
	// A stopped or interrupted run's late result finds no run to land on, but a reply the session started still streams.
	landed := s.shell == msg.run
	if landed && msg.run.leaving {
		m.quitting, m.exitMovedShell = true, msg.run.command
		return m, tea.Quit
	}
	var cmds []tea.Cmd
	if landed {
		s.endShell()
		// A child's run records into main's history, not the child's, so only main's rebuilds can draw it.
		recorded := msg.recorded && s.id == rootSessionID
		if recorded && msg.run.echo != nil {
			msg.run.echo.local = false
		}
		if out := strings.TrimRight(msg.output, "\n"); out != "" {
			// Under its own command, past whatever the window drew while it ran.
			at := len(s.items)
			if i := slices.Index(s.items, transcriptItem(msg.run.echo)); i >= 0 {
				at = i + 1
			}
			s.items = slices.Insert(s.items, at, transcriptItem(&shellOutputItem{output: out, local: !recorded}))
		}
		cmds = append(cmds, clearStrayWrites())
	}
	var then []tea.Msg
	// No window hears its own history change, so main draws a child's run before replying to it.
	if msg.recorded && s.id != rootSessionID {
		then = append(then, HistoryChangedMsg{Session: rootSessionID})
	}
	if msg.reply != nil {
		then = append(then, *msg.reply)
	}
	for _, next := range then {
		model, cmd := m.update(next)
		if fm, ok := model.(FSModel); ok {
			m = fm
		}
		cmds = append(cmds, cmd)
	}
	if !landed || s != m.cur() {
		return m, tea.Batch(cmds...)
	}
	m.follow = true
	m.rebuild()
	// What queued meanwhile waits for a reply on this session, as for any turn.
	return m.drainQueue(cmds)
}

// readOnlySlashCommands never mutate session state, so they run mid-turn instead of queueing.
var readOnlySlashCommands = map[string]bool{
	"cost":    true,
	"status":  true,
	"help":    true,
	"diff":    true,
	"version": true,
	"usage":   true,
}

// midTurnSlashCommands change state a running turn tolerates: a label, the
// hooks and allow rules it reads afresh at each tool call, and a model, effort
// or allocation the agent holds until the turn ends.
var midTurnSlashCommands = map[string]bool{
	"rename":      true,
	"hooks":       true,
	"permissions": true,
	"model":       true,
	"effort":      true,
	"allocation":  true,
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
	moved    bool
	prevMode string
	resumed  ResumedSession
	err      error
}

// runResumeSessionCmd runs off the update loop: attaching takes several round trips to the daemon.
func runResumeSessionCmd(ctx context.Context, agent AgentRunner, sel SessionInfo, moveHere bool, prevMode string, from *switchSpinner) tea.Cmd {
	return func() tea.Msg {
		resumed, err := agent.ResumeSession(ctx, sel.Id, moveHere)
		return resumeSessionResultMsg{from: from, sel: sel, moved: moveHere, prevMode: prevMode, resumed: resumed, err: err}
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

type usageCommandResultMsg struct {
	session string
	result  string
	err     error
}

// runUsageCommandCmd runs off the loop: /usage is a platform round trip, and a
// slow one would freeze the transcript and any prompt the turn raises.
func runUsageCommandCmd(ctx context.Context, agent AgentRunner, args, session string) tea.Cmd {
	return func() tea.Msg {
		result, err := agent.HandleSlashCommand(ctx, "usage", args)
		return usageCommandResultMsg{session: session, result: result, err: err}
	}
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

// runInlineCommand runs during a turn, so it only gets commands that never wait on the turn.
func (m FSModel) runInlineCommand(cmdName, cmdArgs string) (tea.Model, tea.Cmd) {
	if cmdName == "usage" {
		return m, runUsageCommandCmd(m.ctx, m.agent, cmdArgs, m.cur().id)
	}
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
	if cmdName, cmdArgs, isSlash := serverapi.SplitSlashInvocation(text); isSlash {
		cmdName = m.composer.canonicalCommand(m.agent, cmdName)
		if model, cmd, ok := m.openOverlay(cmdName, cmdArgs); ok {
			return model, cmd
		}
		switch cmdName {
		case "rewind":
			if m.activeID() != rootSessionID {
				m.addNotice("Rewind is only available from the main session.", errorStyle)
				m.rebuild()
				return m, nil
			}
			m.openSurface(newRewindSurface(m.agent.RewindCheckpoints()))
			return m, nil
		case "approve":
			return m.handleApproveCommand()
		case "auth":
			return m.handleAuthCommand(cmdArgs)
		case "remote-control":
			return m.handleRemoteCommand(cmdArgs)
		case "fork":
			return m.fork(cmdArgs)
		case "goal":
			return m.handleGoalCommand(cmdArgs)
		case "plan":
			return m.runPlanCommand(cmdArgs)
		}

		// Checked before MCP prompts so an mcp__-named user command stays reachable.
		if prompt, problem, ok := slashPromptSpec(m.agent, m.composer.expandPastes(text)); ok {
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
		if cmdName == "usage" {
			return m.runInlineCommand(cmdName, cmdArgs)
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

	images := m.composer.takeImages(text)
	// Prune against every session's draft and queue, or a paste in another window's draft is lost.
	keep := []string{m.composer.textarea.Value()}
	for _, s := range m.sessions {
		keep = append(keep, s.draft)
		keep = append(keep, s.queued...)
	}
	m.composer.pruneImages(keep...)
	// The sent text and input history stay live too, so a rejected send can be
	// restored and ↑ can recall a message with its paste.
	m.composer.prunePastes(append(append(keep, text), m.composer.inputHistory...)...)
	return m.startTurn(linkifyImagePlaceholders(text, images), promptSpec{text: m.composer.expandPastes(text)}, images)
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
	case name == "skills" && args == "":
		m.openSurface(newSkillsSurface(m.ctx, m.agent))
		return m, nil, true
	case name == "agents" && args == "":
		model, cmd := m.openAgentCenter()
		return model, cmd, true
	case name == "tasks":
		s := newShellsSurface(m.ctx, m.agent, args)
		m.openSurface(s)
		return m, s.open(), true
	case name == "resume":
		// Sessions are the root's; a child adopting one would append its transcript to it.
		root := m.sessions[0].agent
		m.openSurface(newSessionPickerSurface(root, m.workspace, m.banner, root.Model(), scopeCwd))
		return m, nil, true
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
	name, args, ok := serverapi.SplitSlashInvocation(text)
	if !ok || !agent.HasSlashPrompt(name) {
		return promptSpec{}, "", false
	}
	if err := agent.ValidateSlashPrompt(name, args); err != nil {
		return promptSpec{}, err.Error(), true
	}
	if next, _, stacked := serverapi.SplitSlashInvocation(args); stacked && agent.HasSlashPrompt(next) {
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
		// tea.Quit lands after the messages already in flight, and leaving must start nothing.
		if !ok || step.quitting || step.cur().phase() != phaseIdle || step.host.owner() != nil || step.cur().turnInFlight() || len(step.cur().queued) == 0 {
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
	seeded := buildTranscriptItems(items, s.agent.Model(), s.agent.Username(), m.contentWidth(), m.sessionWorkspace, m.isPlanFile)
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
			if command, output, ok := recordedShellRun(it.Text); ok {
				open = false
				out = append(out, &shellEchoItem{command: command})
				if output = strings.TrimRight(output, "\n"); output != "" {
					out = append(out, &shellOutputItem{output: output})
				}
				continue
			}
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
			if p, ok := serverapi.DecodeGoalProgress(it.Text); ok {
				open = false
				out = append(out, &goalProgressItem{msg: GoalProgressFromWire(p)})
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
			t := &toolItem{name: it.ToolName, args: it.ToolArgs, startLine: serverapi.DiffStartLine(workspace, it.ToolName, it.ToolArgs), planFile: planFileEdit(it.ToolName, it.ToolArgs, isPlanFile)}
			out = appendToolBlock(out, t)
			pending = append(pending, t)
			if it.Decision != nil {
				out = append(out, &noticeItem{text: decisionLabel(*it.Decision, true), style: plainStyle})
			}
		case "tool_result":
			if len(pending) == 0 {
				continue
			}
			switch b := pending[0].(type) {
			case *askAnswerItem:
				b.answer = it.Text
				if strings.HasPrefix(it.Text, serverapi.AskChatResultPrefix) {
					b.answer = askChatLabel
				}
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
