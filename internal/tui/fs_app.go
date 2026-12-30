package tui

import (
	"cmp"
	"context"
	"fmt"
	"image/color"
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
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// FSModel is piko's alt-screen UI, owning a scrollable transcript instead of scrollback.
type FSModel struct {
	composer composer
	// agent is the viewed session's runner, kept in step with cur().
	agent  AgentRunner
	client *parallelworks.Client
	// catalog is the last fetched model list, which the model pickers open on; emptied on re-auth.
	catalog *modelCatalog

	ctx           context.Context
	banner        Banner
	announcement  string
	workspace     string
	isPlanFile    func(string) bool
	resumeCommand func(id string) string

	host surfaceHost

	// Transcript and turn state live on agentSession, viewed or not; cur() is the viewed one.
	sessions      []*agentSession // the root first, then subagents
	sessionByID   map[string]*agentSession
	active        int // index into sessions of the viewed session
	switcher      switcher
	subBlocks     map[string]*subagentItem // per-subagent Done block appended to the root transcript
	reduceMotion  bool                     // cached, so the spinner line reads no preference per frame
	reseedPending bool                     // a viewed child acted; reseed its transcript on the next spinner tick
	dotTicks      int                      // spinner ticks, counted to time the running step's blinking dot
	// ctrlEnterDistinct: the terminal reports ctrl+enter apart from enter, so the send-now line can name it.
	ctrlEnterDistinct bool
	// recap follows terminal focus and the main conversation's turns, which no one session or surface sees whole.
	recap awayRecap

	hookStatus  string // "Running <event> hook…" while a sync hook dispatch is in flight
	idleGen     int    // invalidates armed idle_prompt notifications once anything happens
	todosHidden bool   // ctrl+t collapsed the pinned todo panel
	// hiddenSessions are the sessions h hid from the agents list until opened again; nothing saves the set.
	hiddenSessions map[string]bool
	// detach is an archive or delete of the session this window was in, run once the switch to a blank session lands.
	detach *agentCenterDetachMsg
	// worktreePick is the new worktree session a pick is opening, named to the user if the switch fails.
	worktreePick SessionInfo
	branchPick   *ForkResult
	// openAgents is the agentsKeymap open_agents binding, unbound by default.
	openAgents key.Binding
	// sessionWorkspace is where the root session runs, which a resume can move away from the launch workspace.
	sessionWorkspace string
	// archived: the session was archived from elsewhere, so nothing runs in it until a sent message restores it (restoring).
	archived  bool
	restoring bool

	imageOutput *ImageOutput
	transcript  transcriptView
	spinner     spinner.Model

	width  int
	height int

	pendingPrompt promptSpec
	pendingImages []ImageAttachment
	// pendingEcho becomes the turn's unread prompt only once a pick starts the turn.
	pendingEcho *unreadPrompt

	mouseOn     bool
	mouseClicks bool   // clicks/hover/drag act on the UI; off = wheel-only
	keyNote     string // a copy's or a key's result on the mode line, cleared by the next key or keyNoteFor
	keyNoteGen  int
	// Set by relayout for footer drags: inputBoxTop is the input's top-rule screen row, or -1.
	inputBoxTop          int
	inputBoxLines        int
	draftImagePlacements []imagePlacement
	imageFrame           []imagePlacement
	nextDraftImage       string

	footerCache string // footer rendered once by relayout, reused by View
	reflowGen   int    // guards debounced resize reflows against stale timers

	quitting      bool
	exitArmed     bool
	exitArmGen    int
	clearArmed    bool
	rewindArmed   bool
	rewindUndo    *rewindIntentMsg
	rewindGen     int
	rewindEchoGen int
	clearArmGen   int
	// sendNowArmed: ctrl+x came first, so ctrl+s sends now.
	sendNowArmed bool

	// exitStoppedTurn records that the user left by stopping main's turn, which the exit message says.
	exitStoppedTurn bool
	// exitMovedShell is the `!` command the user left running in the background, which the exit message names.
	exitMovedShell string
	// reopenOn is the pw /upgrade left for this window to reopen on.
	reopenOn        string
	worktreeExit    func(context.Context, string, bool) (serverapi.SessionWorktree, bool, error)
	exitWorktree    *WorktreeExitDecision
	exitWorktreeErr error
	// exitWorktreeShared is the worktree leaving kept without asking, as another session works in it.
	exitWorktreeShared string

	// Every window shares the composer's text: onDraft sends local edits, lastDraft is the last
	// sent, and peerDraft holds a peer's text until the composer can take it (peerDraftPending).
	onDraft          func(InputEntry)
	lastDraft        string
	peerDraft        InputEntry
	peerDraftPending bool

	// initialPrompt (--agent initialPrompt) is the first turn, queued if startup lands in a picker.
	initialPrompt string
	// startup is what Init runs for a surface opened before the first frame: the model picker's fetch.
	startup tea.Cmd

	splash *splashState
	// reportedFg waits for the background reply that follows it, so a theme change applies both together.
	reportedFg color.Color
	themeWait  themeWait
	intro      *pikoIntro
}

// themeWait is a reported light/dark switch whose colors haven't arrived; asks counts the color requests, 0 when none waits.
type themeWait struct {
	dark bool
	asks int
}

// askColorsMsg asks the terminal for its colors again while a reported switch waits for them.
type askColorsMsg struct{}

type initialPromptMsg struct{}

func newSpinner() spinner.Model {
	return spinner.New(spinner.WithSpinner(spinner.Dot), spinner.WithStyle(lipgloss.NewStyle().Foreground(lipgloss.Color("12"))))
}

func NewFullscreenModel(cfg Config) FSModel {
	ta := newInputTextarea()

	vp := viewport.New()

	history := cfg.Agent.LoadInputHistory()
	var resumeHist []HistoryItem
	if cfg.ResumeHistory {
		resumeHist = cfg.Agent.ConversationHistory()
		history = seedFromConversation(history, resumeHist, cfg.Agent.SessionId())
	}

	m := FSModel{
		imageOutput:      cfg.ImageOutput,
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
		transcript:       transcriptView{vp: vp, follow: cfg.Agent.AutoScrollEnabled()},
		mouseOn:          !mouseDisabled(),
		mouseClicks:      cfg.Agent.MouseClicksEnabled(),
		recap:            awayRecap{enabled: cfg.Agent.RecapEnabled()},
		subBlocks:        map[string]*subagentItem{},
		initialPrompt:    cfg.InitialPrompt,
		onDraft:          cfg.OnDraft,
		splash:           &splashState{bg: termBg},
		hiddenSessions:   map[string]bool{},
		openAgents:       openAgentsBinding(cfg.Agent.AgentsKeymap()),
		sessionWorkspace: cfg.SessionWorkspace,
		resumeCommand:    cfg.ResumeCommand,
		worktreeExit:     cfg.WorktreeExit,
	}
	root := &agentSession{id: rootSessionID, name: "main", agent: cfg.Agent}
	m.sessions = []*agentSession{root}
	m.sessionByID = map[string]*agentSession{rootSessionID: root}
	if cfg.AgentCenter {
		c := newAgentCenterSurface(cfg.Agent, cfg.Workspace, cfg.Banner, m.hiddenSessions)
		m.openSurface(c)
		m.startup = c.init()
	} else if cfg.ResumePicker {
		m.openSurface(newSessionPickerSurface(cfg.Agent, cfg.Workspace, cfg.Banner, scopeCwd))
	} else if cfg.Agent.Model() == "" {
		p := newModelPickerSurface(m.ctx, m.client, cfg.Agent, sessionModel, m.mouseOn && m.mouseClicks)
		m.openSurface(p)
		m.startup = p.refresh()
	}
	if cfg.Banner != (Banner{}) {
		m.cur().items = append(m.cur().items, &bannerItem{banner: cfg.Banner})
	}
	if cfg.IntroducePiko {
		m.intro = newPikoIntro(cfg.PikoIntroduced, m.reduceMotion)
	}
	if cfg.ResumeHistory {
		m.seedHistory(resumeHist)
		m.composer.seedImageCounter(resumeHist)
		m.populateSubagentRows()
	}
	return m
}

// ExitStoppedTurn reports whether the user left by stopping main's turn.
func (m FSModel) ExitStoppedTurn() bool { return m.exitStoppedTurn }

// ExitMovedShell is the `!` command the user left running in the background, if any.
func (m FSModel) ExitMovedShell() string { return m.exitMovedShell }

// ExitReopen is the pw the window left to reopen on, after /upgrade installed it; "" for any other exit.
func (m FSModel) ExitReopen() string { return m.reopenOn }

func (m FSModel) ExitWorktree() *WorktreeExitDecision { return m.exitWorktree }

func (m FSModel) ExitWorktreeError() error { return m.exitWorktreeErr }

func (m FSModel) ExitWorktreeShared() string { return m.exitWorktreeShared }

func (m FSModel) Init() tea.Cmd {
	cmds := []tea.Cmd{fetchUsernameCmd(m.ctx, m.agent), m.startup}
	if m.imageOutput != nil {
		cmds = append(cmds, tea.Raw("\x1b[c\x1b[16t"))
	}
	cmds = append(cmds, m.sessionModelCmd())
	if m.intro != nil {
		cmds = append(cmds, m.intro.tick())
	}
	if m.initialPrompt != "" {
		cmds = append(cmds, func() tea.Msg { return initialPromptMsg{} })
	}
	return tea.Batch(cmds...)
}

// sessionModelCmd loads the catalog that names the session's model and reports a connection that cannot serve it.
func (m FSModel) sessionModelCmd() tea.Cmd {
	switch {
	case hasSessionLocalModels(m.agent):
		return loadLocalModelNamesCmd(m.ctx, m.agent.(localModelProvider))
	case m.agent.Model() != "":
		return fetchModelMetadataCmd(m.ctx, m.client)
	}
	return nil
}

func fetchUsernameCmd(ctx context.Context, agent AgentRunner) tea.Cmd {
	return func() tea.Msg {
		agent.FetchUsername(ctx)
		return nil
	}
}

// Update relayouts after every message so the viewport height tracks the footer.
func (m FSModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if ev, ok := msg.(streamEventMsg); ok {
		if s := m.session(ev.session); s == nil || s.events != ev.events {
			drainEvents(ev.events)
			return m, nil
		}
		msg = ev.msg
	}
	var usagePoll tea.Cmd
	switch msg := msg.(type) {
	case claudeAccountsMsg:
		if panel, open := m.host.owner().(*claudeAccountsSurface); open && panel.tabs[0] == msg.from && msg.gen == msg.from.gen && msg.err == nil {
			completion := &m.composer.claudeCompletion
			completion.names = make([]string, len(msg.accounts))
			for i, account := range msg.accounts {
				completion.names[i] = account.Name
			}
			completion.loaded, completion.loadedAt, completion.err = true, time.Now(), nil
		}
	case claudeAccountUsageMsg:
		usagePoll = m.claudeUsageCache().land(msg)
	case claudeAccountUsagePollMsg:
		m.claudeUsageCache().pollTick(msg)
	case claudeLoginDoneMsg:
		cache := m.claudeUsageCache()
		delete(cache.accounts, msg.name)
		cache.invalidate()
	}
	if m.updateImageCapabilities(msg) {
		m.rebuild()
	}
	wasScrolledUp := m.transcript.scrolledUp()
	hostCmd := m.broadcastToSurfaces(msg)
	next, cmd := m.update(msg)
	cmd = tea.Batch(usagePoll, hostCmd, cmd)
	fm, ok := next.(FSModel)
	if !ok {
		return next, cmd
	}
	cmd = tea.Batch(cmd, fm.showPrompt())
	// A note on the mode line clears itself whatever set it; a key always sets its own afresh.
	if _, pressed := msg.(tea.KeyPressMsg); fm.keyNote != "" && (pressed || fm.keyNote != m.keyNote) {
		fm.keyNoteGen++
		cmd = tea.Batch(cmd, expireKeyNoteCmd(fm.keyNoteGen))
	}
	_, resized := msg.(tea.WindowSizeMsg)
	if owner := m.host.owner(); owner != fm.host.owner() || resized {
		if selector, ok := owner.(mouseSelector); ok {
			selector.clearMouseSelection()
		}
	}
	fm.composer.setFocus(fm.composerFocused())
	// A surface eats a drag's release; left set, the next hover grows a phantom selection.
	if fm.host.owner() != nil {
		fm.clearSelection()
	}
	// Hover fires constantly and can't change the layout, bar a surface's highlight.
	if _, isMotion := msg.(tea.MouseMotionMsg); isMotion && !fm.transcript.sel.dragging && !fm.composer.sel.dragging && fm.host.owner() == nil {
		return fm, cmd
	}
	// Turn-ending paths that can't return a command rely on this refresh; it sits below the
	// motion return to keep the agent's subagent lock off the hover path.
	if evict := fm.switcher.refreshEvict(fm.sessions, fm.active, fm.agentsIdle()); evict != nil {
		cmd = tea.Batch(cmd, evict)
	}
	// A peer's keystrokes become the box's real value; stamping lastDraft keeps
	// the applied text from echoing back to its author.
	if fm.peerDraftPending && fm.composerActive() {
		fm.peerDraftPending = false
		// Even one that reads the same may name that window's images.
		fm.composer.droppedPaths = nil
		if draft := fm.composer.bindEntry(fm.peerDraft); fm.composer.value() != draft {
			fm.composer.setValue(draft)
			fm.lastDraft = draft
		}
	}
	fm.composer.forgetAmbiguous()
	// Mirrors keystrokes to other windows; the sender debounces, so this is one compare per Update.
	if draft := fm.composer.value(); draft != fm.lastDraft {
		fm.lastDraft = draft
		if fm.onDraft != nil {
			fm.onDraft(InputEntry{Text: draft, Pastes: fm.composer.pasteRefs(draft)})
		}
	}
	if fm.composer.paletteDismissedFor != "" && fm.composer.value() != fm.composer.paletteDismissedFor {
		fm.composer.paletteDismissedFor = ""
	}
	cmd = tea.Batch(cmd, fm.refreshArguments())
	cmd = tea.Batch(cmd, fm.refreshClaudeAccountCompletions())
	cmd = tea.Batch(cmd, fm.refreshClaudeUsage())
	fm.relayout()
	fm.syncImages()
	// A stray terminal write strands rows, the jump pill among them, that the diff renderer never repaints.
	if wasScrolledUp && !fm.transcript.scrolledUp() {
		cmd = tea.Batch(cmd, clearStrayWrites())
	}
	return fm, cmd
}

// broadcastToSurfaces is routing step 7: async results and ticks reach every surface first.
func (m *FSModel) broadcastToSurfaces(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.KeyPressMsg, tea.PasteMsg, clipboardImageMsg, pasteSavedMsg, tea.WindowSizeMsg,
		tea.MouseWheelMsg, tea.MouseClickMsg, tea.MouseMotionMsg, tea.MouseReleaseMsg:
		return nil
	case agentStartedMsg, TurnStartedMsg, HistoryChangedMsg, SessionClearedMsg, ForeignMessageMsg, PeerDraftMsg,
		StateRefreshMsg, AmbientNoticeMsg, SessionNoticeMsg, SessionArchivedMsg, SessionRestoredMsg, GoalProgressMsg, HookStatusMsg,
		agentStreamChunkMsg, agentReasoningMsg, agentRetractMsg, agentNoticeMsg, agentUsageLimitWaitMsg, agentUserNoteMsg,
		agentImagesMsg, agentToolStartMsg, agentToolUpdateMsg, agentToolEndMsg, agentTurnDoneMsg, agentErrorMsg,
		SubagentEventMsg, tea.FocusMsg, tea.BlurMsg, recapDueMsg, RecapMsg:
		return nil
	case ConfirmRequestMsg, AskUserRequestMsg, PlanRequestMsg, approvalResolvedMsg, planEditedMsg:
		return nil
	case commandTabPollMsg:
		msg.covered = !showsCommandTab(m.host.owner(), msg.tab)
		return m.host.broadcast(msg)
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

// composerFocused hides the composer's cursor while the agent list or search has the keys, to show where they land.
func (m FSModel) composerFocused() bool {
	return m.composerActive() && !m.switcher.focused && !m.transcript.searching
}

// rootWaitingAtUsageLimit reports the root turn is waiting out a usage limit, during which it applies held settings at once.
func (m FSModel) rootWaitingAtUsageLimit() bool {
	root := m.sessions[0]
	return root.turnInFlight() && root.waitingForUsageLimit
}

func (m FSModel) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		// A key typed into a terminal that never reported focus coming back still means the user is here.
		m.recap.back()
		if m.introShowing() {
			return m.advanceIntro()
		}
		return m.handleKey(msg)

	case tea.FocusMsg:
		m.recap.back()
		if m.imageOutput != nil && m.imageOutput.invalidate() {
			// An unchanged view never flushes, so force a write without repainting its text.
			return m, tea.Raw("\x1b7\x1b8")
		}
		return m, nil

	case tea.BlurMsg:
		cmd := m.recap.blur(time.Now())
		return m, cmd

	case recapDueMsg:
		return m.startRecap(msg)

	case RecapMsg:
		root := m.session(rootSessionID)
		root.items = append(root.items, m.recap.item(msg.Text))
		if m.isActive(rootSessionID) {
			m.rebuild()
		}
		return m, nil

	case clipboardCopyMsg:
		if msg.err == nil {
			m.keyNote = fmt.Sprintf("copied %d chars", len([]rune(msg.text)))
			return m, nil
		}
		m.keyNote = fmt.Sprintf("copy requested for %d chars (terminal fallback)", len([]rune(msg.text)))
		return m, setClipboard(msg.text)

	case rewindIntentMsg:
		// A turn sent before the rewind lands would race it truncating the conversation.
		label := "Rewinding..."
		if msg.checkpoint.Timeline {
			label = "Switching timelines..."
		}
		s := newSpinnerSurface(label)
		m.openSurface(s)
		return m, s.start(func() tea.Msg {
			result, err := m.agent.Rewind(m.ctx, msg.checkpoint.ID, msg.mode)
			return rewindResultMsg{from: s, timeline: msg.checkpoint.Timeline, gen: m.rewindGen, result: result, err: err}
		})

	case approveIntentMsg:
		return m, func() tea.Msg {
			return approveResultMsg{err: m.agent.ApproveReviewDenial(m.ctx, msg.denial.Id)}
		}

	case ruleChangeMsg:
		return m, runCommandCmd(m.ctx, m.agent, "permissions", msg.args, func(result string, err error) tea.Msg {
			return rulesChangedMsg{result: result, err: err}
		})

	case rulesChangedMsg:
		if msg.err != nil {
			m.addNotice("Could not change the permission rules: "+msg.err.Error(), errorStyle)
		} else {
			m.addNotice(msg.result, dimStyle)
		}
		m.rebuild()
		return m, nil

	case dirCheckedMsg:
		if msg.from == nil {
			return m.askToAddDir(msg)
		}
		if !m.host.isOpen(msg.from) {
			return m, nil
		}
		res := msg.from.land(msg)
		m.host.apply(msg.from, res)
		return m.applySurfaceResult(res, nil)

	case enableWebMsg:
		return m.enableWeb(msg)

	case addDirMsg:
		return m, runCommandCmd(m.ctx, m.agent, "add-dir", msg.args, func(result string, err error) tea.Msg {
			return dirAddedMsg{result: result, err: err}
		})

	case dirAddedMsg:
		if msg.err != nil {
			return m.update(noticeMsg{text: "Could not add the directory: " + msg.err.Error(), style: errorStyle})
		}
		return m.update(noticeMsg{text: msg.result, style: dimStyle})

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
		// Only an older daemon's single untagged echo can precede our own result.
		legacyEcho := msg.result.UndoID == "" && msg.gen+1 == m.rewindGen && m.rewindEchoGen == m.rewindGen
		if msg.gen != m.rewindGen && !legacyEcho {
			// A queued peer turn may already be streaming on the rewritten history.
			if msg.result.Mode != RewindCode {
				m.refreshRootHistory(true)
			}
			return m.drainQueue(nil)
		}
		m.rewindUndo = nil
		if id := msg.result.UndoID; id != "" {
			m.rewindUndo = &rewindIntentMsg{checkpoint: RewindCheckpoint{ID: id, Timeline: true}, mode: timelineMode(msg.result.FilesRestored > 0)}
		}
		if msg.result.Mode == RewindConversation || msg.result.Mode == RewindCodeAndConversation {
			m.cur().items = nil
			m.cur().resetTimelineState()
			m.appendBanner(m.cur())
			m.seedHistory(m.agent.ConversationHistory())
			if !msg.timeline {
				prompt := msg.result.Prompt
				if msg.result.Typed != "" {
					prompt = m.composer.bindRewound(msg.result, m.agent.SessionId())
				}
				m.composer.setValue(prompt)
			}
		}
		notice := "Conversation restored"
		switch msg.result.Mode {
		case RewindCode:
			notice = fmt.Sprintf("Restored code (%d file(s))", msg.result.FilesRestored)
		case RewindCodeAndConversation:
			notice = fmt.Sprintf("Conversation and %d file(s) restored", msg.result.FilesRestored)
		}
		m.addNotice(notice, dimStyle)
		m.transcript.setFollow(true)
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
		// Search takes a paste as it takes typed keys; an image has nothing to search for.
		if m.transcript.searching {
			if !image {
				m.transcript.pasteSearch(msg.Content)
			}
			return m, nil
		}
		if !m.composerActive() {
			return m, nil
		}
		// A paste lands in the composer, so like a typed key it takes the caret from the agent list.
		if m.switcher.focused {
			m.switcher.leave()
		}
		if image {
			if err := m.composer.attachImageFile(m.agent, path); err != nil {
				m.addNotice(imageNotice("image", err.Error()), errorStyle)
				m.rebuild()
				return m, nil
			}
			_ = os.Remove(path)
			m.refreshCompletions()
			return m, nil
		}
		if m.composer.pasteIsShell(msg.Content) {
			return m.pasteShellText(msg.Content)
		}
		if shouldCollapsePaste(msg.Content) {
			return m.pasteText(msg.Content)
		}
		m.composer.forgetNamed(msg.Content)
		cmd := m.typeIntoComposer(msg)
		m.absorbDroppedImages(false)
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
			if m.composer.pasteIsShell(msg.text) {
				return m.pasteShellText(msg.text)
			}
			if shouldCollapsePaste(msg.text) {
				return m.pasteText(msg.text)
			}
			m.composer.insertText(msg.text)
			m.composer.enterShellMode()
			m.composer.noteBufferEdited()
			m.refreshCompletions()
			return m, nil
		}
		if err := m.composer.attachImage(m.agent, msg.data, msg.mime); err != nil {
			m.addNotice(imageNotice("image", err.Error()), errorStyle)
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

	case uv.DarkColorSchemeEvent:
		m.themeWait = themeWait{dark: true, asks: 1}
		return m, askTerminalColors()

	case uv.LightColorSchemeEvent:
		m.themeWait = themeWait{dark: false, asks: 1}
		return m, askTerminalColors()

	case askColorsMsg:
		return m, askTerminalColors()

	case tea.ForegroundColorMsg:
		m.reportedFg = msg.Color
		return m, nil

	case introTickMsg:
		return m.handleIntroTick(msg)

	case tea.BackgroundColorMsg:
		m.splash.bg = msg.Color
		var cmd tea.Cmd
		if useTerminalColors(m.reportedFg, msg.Color) {
			cmd = m.restyle()
		}
		// A terminal can report a switch before its colors change, so ask again until they agree with the report.
		if w := m.themeWait; w.asks > 0 && w.dark != mdDark && w.asks < themeAsks {
			m.themeWait.asks++
			return m, tea.Batch(cmd, tea.Tick(themeAskDelay, func(time.Time) tea.Msg { return askColorsMsg{} }))
		}
		m.themeWait = themeWait{}
		return m, cmd

	case tea.ColorProfileMsg:
		m.splash.faint = msg.Profile < colorprofile.ANSI256
		return m, nil

	case fsReflowMsg:
		if msg.gen == m.reflowGen {
			m.reflowMarkdown()
			m.rebuild()
			// A terminal can apply a resize after the redraw for it arrives, shifting rows the renderer's diff never repaints.
			return m, tea.ClearScreen
		}
		return m, nil

	case tea.MouseWheelMsg, tea.MouseClickMsg, tea.MouseMotionMsg, tea.MouseReleaseMsg:
		return m.handleMouse(msg)

	case edgeScrollMsg:
		return m, m.transcript.edgeScroll()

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
			// Task glyphs and step dots patch the prerendered lines in place rather than rebuilding per tick.
			for _, it := range append(m.animateRunningBlocks(), m.blinkRunningStep()...) {
				if !m.repaintItem(it) {
					m.rebuild()
					break
				}
			}
			if echo := m.stampRunningShell(); echo != nil && !m.repaintItem(echo) {
				m.rebuild()
			}
			if m.ageRunningCalls() {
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
		if m.transcript.tickDue() {
			start := time.Now()
			m.refreshStreaming()
			var target transcriptItem
			if m.cur().streaming != nil {
				target = m.cur().streaming
			} else if m.cur().thinking != nil {
				target = m.cur().thinking
			}
			if target == nil || !m.transcript.repaintResizedItem(m.cur().items, target, m.contentWidth(), m.lineW()) {
				m.rebuild()
			}
			m.transcript.renderTook(time.Since(start))
		}
		return m, nil

	case exitDisarmMsg:
		if m.exitArmed && msg.gen == m.exitArmGen {
			m.exitArmed = false
		}
		return m, nil

	case keyNoteExpiredMsg:
		if msg.gen == m.keyNoteGen {
			m.keyNote = ""
		}
		return m, nil

	case effortPickedMsg:
		if m.host.owner() != nil {
			return m, nil
		}
		return m.drainQueue(nil)

	case clearDisarmMsg:
		if msg.gen == m.clearArmGen {
			m.clearArmed = false
			m.rewindArmed = false
		}
		return m, nil

	case agentStartedMsg:
		s := m.session(msg.session)
		// A start whose turn was stopped must not open, even with a resend armed in its place.
		if s == nil || s.cancelTurn == nil || alreadyResolved(msg.stopped) {
			drainEvents(msg.events)
			return m, nil
		}
		s.openTurn(msg.events)
		if m.isActive(msg.session) {
			m.transcript.turnStarted()
		}
		return m, tea.Batch(m.spinner.Tick, readNextAgentEvent(msg.events, msg.session))

	case TurnStartedMsg:
		if msg.Session == rootSessionID {
			m.forgetRewind()
		}
		// Another client's turn on this session streams exactly like one of ours.
		s := m.session(msg.Session)
		if s == nil {
			drainEvents(msg.Events)
			return m, nil
		}
		if s.command != nil && s.events == nil {
			s.releaseCommand()
		}
		if s.events != nil || s.cancelTurn != nil {
			// Ours is already consuming, so drain it and reseed when ours ends.
			s.historyStale = true
			drainEvents(msg.Events)
			return m, nil
		}
		if msg.Cancel != nil {
			s.beginTurn(context.CancelFunc(msg.Cancel))
			s.takeBack = msg.TakeBack
		}
		s.openTurn(msg.Events)
		s.waitingForUsageLimit = msg.WaitingForUsageLimit
		if !msg.StartedAt.IsZero() {
			s.turnStart = msg.StartedAt
			s.continueSeededReply()
		}
		if msg.Thinking {
			s.continueSeededThought()
		}
		// This window typed nothing that started the turn, so an error must not hand
		// back its own earlier, already-answered message.
		s.lastSent = ""
		if m.isActive(msg.Session) {
			m.transcript.turnStarted()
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
		m.forgetRewind()
		if msg.UntaggedRewind {
			m.rewindEchoGen = m.rewindGen
		}
		m.refreshRootHistory(msg.Rewind)
		return m, nil

	case ForeignMessageMsg:
		if msg.Session != rootSessionID {
			return m, nil
		}
		m.forgetRewind()
		root := m.sessions[0]
		if msg.Scheduled != nil {
			// Not a peer's send, so nothing goes back to a composer and no draft was sent.
			root.items = append(root.items, newScheduledRun(msg.Scheduled, msg.Text))
			m.rebuild()
			return m, nil
		}
		prompt := &userItem{text: msg.Text}
		root.items = appendImageItems(append(root.items, prompt), msg.Images)
		// While this window holds its own turn it won't adopt the peer's, so this isn't its turn's prompt.
		if root.events == nil && root.cancelTurn == nil {
			root.unread = &unreadPrompt{item: prompt}
		}
		// A peer sent the shared draft; empty ours too, or it sits here ready to send twice.
		m.peerDraft, m.peerDraftPending = InputEntry{}, false
		if strings.TrimSpace(m.composer.value()) == msg.Text {
			m.composer.clearDraft()
			m.lastDraft = ""
		}
		m.rebuild()
		return m, nil

	case PeerDraftMsg:
		// Update's tail applies it once the composer can take it.
		m.peerDraft = InputEntry(msg)
		m.peerDraftPending = true
		return m, nil

	case StateRefreshMsg:
		// A peer changed mode, model or effort; the cache is fresh and relayout repaints it.
		return m, nil

	case AmbientNoticeMsg:
		m.addNotice(strings.TrimSpace(msg.Text), noticeStyle(msg.Warn))
		m.rebuild()
		return m, nil

	case SessionNoticeMsg:
		// Not local: a reseed draws the session's own copy where it was filed.
		root := m.sessions[0]
		root.items = slices.Insert(root.items, m.sessionNoticeAt(), transcriptItem(newNotice(msg.Text, msg.Warn)))
		m.rebuild()
		return m, nil

	case SessionArchivedMsg:
		return m.applyArchived(msg)

	case SessionRestoredMsg:
		return m.applyRestored(msg)

	case sessionRestoreResultMsg:
		return m.applyRestoreResult(msg)

	case AnnouncementMsg:
		m.showAnnouncement(announcementText(msg))
		m.rebuildAnchored()
		return m, nil

	case GoalProgressMsg:
		return m.applyGoalProgress(msg)

	case agentStreamChunkMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		m.appendStreamTo(s, msg.Content)
		if m.isActive(msg.Session) {
			return m, tea.Batch(m.transcript.armTick(), readNextAgentEvent(s.events, msg.Session))
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case agentReasoningMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		m.appendReasoningTo(s, msg.Content)
		if m.isActive(msg.Session) {
			return m, tea.Batch(m.transcript.armTick(), readNextAgentEvent(s.events, msg.Session))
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

	case agentUsageLimitWaitMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		s.waitingForUsageLimit = msg.Waiting
		return m, readNextAgentEvent(s.events, msg.Session)

	case agentNoticeMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		n := newNotice(msg.Content, msg.Warn)
		n.local = !msg.Recorded
		s.items = append(s.items, n)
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
		s.items = appendImageItems(append(s.items, &userItem{text: text}), msg.Images)
		if m.isActive(msg.Session) {
			m.rebuild()
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case agentToolStartMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		m.finalizeStreamingFor(s)
		if msg.Name == "TodoWrite" {
			// The args carry the whole list, so the panel needn't wait for the result.
			if todos, ok := todosFromArgs(msg.Args); ok {
				s.todos = todos
			}
		}
		if !hiddenTranscriptTool(msg.Name) {
			t := &toolItem{name: msg.Name, args: msg.Args, callID: msg.CallID, startLine: msg.StartLine, planFile: planFileEdit(msg.Name, msg.Args, m.isPlanFile), started: time.Now()}
			// A verdict can show before its call starts, and a call waiting on one has not run.
			if m.host.shownPrompt() == nil {
				t.arrived = t.started
			}
			s.items = appendToolBlock(s.items, t)
			s.running = append(s.running, t)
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
		if t := s.runningCall(msg.CallID, msg.Name); t != nil {
			t.args = msg.Args
			// tool_update only ever reports a PreToolUse hook rewriting the args.
			t.hookModified = true
			t.collapsed = t.collapsible(m.contentWidth())
		}
		if m.isActive(msg.Session) {
			m.rebuild()
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case agentImagesMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		s.items = appendImageItems(s.items, msg.Images)
		if m.isActive(msg.Session) {
			m.rebuild()
		}
		return m, readNextAgentEvent(s.events, msg.Session)

	case agentToolEndMsg:
		s := m.session(msg.Session)
		if s == nil || s.events == nil {
			return m, nil
		}
		if t := s.runningCall(msg.CallID, msg.Name); t != nil {
			s.endCall(t, msg.Result, msg.IsError || resultFailed(t.name, msg.Result))
		}
		s.requestStart = time.Now()
		if m.isActive(msg.Session) {
			m.rebuild()
			return m, tea.Batch(m.transcript.repaintStrayWrites(), readNextAgentEvent(s.events, msg.Session))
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
		pausedGoal := s.pausedGoal
		s.endTurn()
		// A note the turn ended without reading, past its step limit or behind a hook, runs next instead of waiting dimmed.
		if len(s.steered) > 0 {
			s.queued = m.takeBackPending(s)
		}
		// The daemon records the line before sending it, so a reseed already has it.
		if s.historyStale {
			m.reseedFromHistory(s)
		} else if msg.TurnEnd != nil {
			s.items = append(s.items, liveTurnEndItem(*msg.TurnEnd, s.agent.RunningShells(), s.agent.RunningMonitors()))
		}
		if pausedGoal {
			m.addNoticeTo(s, goalPausedNote, dimStyle)
		}
		recap := m.recapAfter(msg.Session, msg.TurnEnd)
		if !active {
			return m, tea.Batch(m.startQueuedTurn(s), recap)
		}
		promptShown := m.host.shownPrompt() != nil
		m.rebuild()
		if promptShown {
			return m, recap
		}
		// Background results still pending mean the daemon's continuation runs next, not a wait for input.
		if msg.Session == rootSessionID && !s.agent.PendingSubagentWork() {
			m.idleGen++
			gen := m.idleGen
			return m.drainQueue([]tea.Cmd{recap, tea.Tick(time.Minute, func(time.Time) tea.Msg {
				return idleNotifyMsg{Gen: gen}
			})})
		}
		return m.drainQueue([]tea.Cmd{recap})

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
		unread, stopping, pausedGoal := s.unread, s.stopping(), s.pausedGoal
		// A prompt the model read, such as one a usage limit kept for the next turn, is answered there, so it isn't given back too.
		neverRead := unread != nil
		m.finalizeStreamingFor(s)
		if msg.Interrupted {
			// Every window ends a stopped turn here, the one that stopped it too, so each draws what the session recorded.
			s.interruptCalls()
			s.endTurn()
			s.stopped = true
			if unread == nil {
				if s.historyStale {
					m.reseedFromHistory(s)
				} else {
					// Not local: the daemon records the marker before it sends this, so a reseed draws that one in place.
					s.items = append(s.items, &noticeItem{text: interruptedNotice, style: dimStyle})
				}
			}
		} else {
			// Read or not, a prompt that failed stays where it was sent.
			unread = nil
			s.endTurn()
			s.failed = true
			s.items = append(s.items, &noticeItem{text: "Agent error: " + msg.Err.Error(), style: errorStyle, local: msg.TurnEnd == nil})
			if msg.TurnEnd != nil {
				s.items = append(s.items, liveTurnEndItem(*msg.TurnEnd, s.agent.RunningShells(), s.agent.RunningMonitors()))
			}
		}
		if pausedGoal {
			m.addNoticeTo(s, goalPausedNote, dimStyle)
		}
		recap := m.recapAfter(msg.Session, msg.TurnEnd)
		if stopping {
			// This window's stop handed back what was pending, so what queued since was sent after it and goes ahead.
			if !m.isActive(msg.Session) {
				return m, tea.Batch(m.startQueuedTurn(s), recap)
			}
			m.rebuild()
			return m.drainQueue([]tea.Cmd{recap})
		}
		returned := m.handBack(s, unread, m.takeBackPending(s))
		if !m.isActive(msg.Session) {
			return m, recap
		}
		if !returned && !msg.Interrupted && neverRead && failedBeforeReply(s) {
			m.composer.restoreLastSent(s.lastSent)
		}
		m.rebuild()
		return m, recap

	case modelsLoadedMsg:
		m.agent.SetModelCatalog(msg.Models)
		m.catalog.issues = newProviderIssueSet(msg.Issues)
		m.catalog.models = msg.Models
		return m, nil

	case modelMetadataLoadedMsg:
		if msg.client != m.client {
			return m, nil
		}
		m.agent.SetModelCatalog(msg.Models)
		m.catalog.models = msg.Models
		m.catalog.issues = newProviderIssueSet(msg.Issues)
		if issue := m.activeModelIssue(msg.Models, m.catalog.issues); issue != nil {
			m.addNotice("The connection behind "+m.agent.Model()+" is unavailable: "+providerIssueSummary(*issue)+". Chatting will fail until it is fixed; use /model to pick another.", warnStyle)
			m.rebuild()
		} else if m.activeModelMissing(msg.Models) {
			m.addNotice(m.agent.Model()+" is no longer in your model list: its AI connection was renamed or deleted. Chatting will fail; use /model to pick another.", warnStyle)
			m.rebuild()
		}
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
		if a := m.composer.arguments; a != nil && strings.HasPrefix(a.prefix, "skills ") {
			m.composer.closeArguments()
		}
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

	case offLoopCommandResultMsg:
		return m.landOffLoopCommand(msg)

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
			item.finish("", msg.err)
		case msg.compacted:
			item.finish(msg.result, nil)
			// A child's window compacts the main conversation, and the daemon's change skips this client.
			if root := m.session(rootSessionID); root != compacted {
				root.historyStale = true
			}
		default:
			// Nothing was compacted; drop the progress block so only the reason remains.
			compacted.items = slices.DeleteFunc(compacted.items, func(it transcriptItem) bool { return it == transcriptItem(item) })
			m.addNoticeTo(compacted, msg.result, dimStyle)
		}
		m.rebuild()
		model, cmd := m.drainQueue(nil)
		return model, tea.Batch(clearStrayWrites(), cmd)

	case worktreeExitLoadedMsg:
		if m.host.owner() != msg.from {
			return m, nil
		}
		if msg.err != nil {
			m.exitWorktreeErr = msg.err
			m.host.close(msg.from)
			m.quitting = true
			return m, tea.Quit
		}
		if m.worktreeExitUnsafe() || msg.worktree.Name == "" {
			m.host.close(msg.from)
			m.quitting = true
			return m, tea.Quit
		}
		// The daemon refuses to remove a worktree another session works in, so there is nothing to ask.
		if msg.worktree.Shared {
			m.exitWorktreeShared = msg.worktree.Root
			m.host.close(msg.from)
			m.quitting = true
			return m, tea.Quit
		}
		msg.from.worktree = msg.worktree
		msg.from.loading = false
		return m, nil

	case worktreeExitChosenMsg:
		if msg.remove && !m.worktreeExitUnsafe() {
			m.exitWorktree = &WorktreeExitDecision{Session: msg.from.session, Root: msg.from.worktree.Root, Instance: msg.from.worktree.Instance, Discard: true}
		}
		m.quitting = true
		return m, tea.Quit

	case worktreeExitCanceledMsg:
		m.exitStoppedTurn, m.exitMovedShell = false, ""
		m.exitWorktree = nil
		return m.drainQueue(nil)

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
		m.exitStoppedTurn = msg.main
		return m.requestExit()

	case forkedMsg:
		if !m.host.close(msg.from) {
			return m, nil
		}
		if msg.err != nil {
			return m.update(noticeMsg{text: "Error: " + msg.err.Error(), style: errorStyle})
		}
		if msg.branch {
			m.branchPick = &msg.res
			return m.resumeSelected(SessionInfo{Id: msg.res.Id}, false)
		}
		notice := msg.res.Output + "\nOpen it: " + m.resumeCommand(msg.res.Id)
		m.agent.RecordCommandOutput("fork", msg.prompt, notice)
		return m.update(noticeMsg{text: notice, style: dimStyle})

	case pwUpgradeDoneMsg:
		return m.landUpgrade(msg)

	case skillsCommandResultMsg:
		if !m.host.close(msg.from) {
			return m, nil
		}
		if msg.err != nil {
			m.addNotice("Error: "+msg.err.Error(), errorStyle)
		} else {
			m.composer.reloadCommands(m.agent)
			m.agent.RecordCommandOutput("skills", msg.args, msg.result)
			m.addNotice(msg.result, dimStyle)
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
			m.worktreePick = SessionInfo{}
			if msg.worktree {
				m.worktreePick = msg.sel
				return m.resumeSelected(msg.sel, false)
			}
			if choice := newWorkspaceChoice(msg.sel, m.workspace, m.sessions[0].agent.Remote()); choice != nil {
				m.openSurface(choice)
				return m, nil
			}
			return m.resumeSelected(msg.sel, false)
		}
		return m.leaveSessionPicker()

	case heldSessionMsg:
		return m.heldSessionLanded(msg)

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
		info, err := root.NewSession(msg.workspace)
		if err != nil {
			m.addNotice("Failed to start a session: "+err.Error(), errorStyle)
			m.rebuild()
			return m.leaveSessionPicker()
		}
		return m.resumeSelected(info, false)

	case followMsg:
		if msg.on {
			m.transcript.jumpToBottom()
		} else {
			m.transcript.setFollow(false)
		}
		return m, nil

	case mouseClicksMsg:
		m.mouseClicks = msg.on
		return m, nil

	case recapSettingMsg:
		m.recap.setEnabled(msg.on)
		return m, nil

	case reduceMotionMsg:
		m.reduceMotion = msg.on
		return m, nil

	case claudeUseFailedMsg:
		// The panel opens on the account, one key from signing in to it or picking another.
		model, cmd, _ := m.openOverlay("claude-code", "")
		next := model.(FSModel)
		if panel, ok := next.host.owner().(*claudeAccountsSurface); ok {
			t := panel.tabs[0].(*claudeAccountsTab)
			t.note, t.focusAccount = msg.err.Error(), msg.name
		}
		return next, cmd

	case antigravityLoginDoneMsg:
		return m, m.antigravitySignedIn(msg)
	case claudeAccountSelectedMsg:
		if msg.err != nil {
			return m, nil
		}
		if panel, open := m.host.owner().(*claudeAccountsSurface); open && m.rootWaitingAtUsageLimit() && msg.from != nil && panel.tabs[0] == msg.from {
			msg.from.note = "Using " + msg.name
		}
		if m.host.owner() != nil {
			return m, nil
		}
		return m.drainQueue(nil)

	case noticeMsg:
		m.addNotice(msg.text, msg.style)
		if m.host.owner() != nil {
			m.rebuild()
			return m, nil
		}
		// The surface closed on it, so show it and run what queued behind the surface.
		m.transcript.setFollow(true)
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
			m.noteKeptSession()
			m.rebuild()
			model, cmd := m.leaveSessionPicker()
			return model, tea.Batch(clearStrayWrites(), cmd)
		}
		m.worktreePick = SessionInfo{}
		// Opening a session restores it; an archive the window showed was the session it left.
		m.archived, m.restoring = false, false
		m.sessionWorkspace = msg.resumed.Workspace
		m.banner = msg.resumed.Banner
		// A session from another workspace brings that workspace's skills and custom commands.
		m.composer.reloadCommands(m.agent)
		// Keep the agent's children: it drives the resumed session now, and clearing would end that session's.
		m.resetToRootSession(false)
		hist := m.agent.ConversationHistory()
		m.composer.inputHistory = seedFromConversation(m.agent.LoadInputHistory(), hist, m.agent.SessionId())
		m.composer.historyIdx = len(m.composer.inputHistory)
		// Pending pastes are the previous session's; recalled prompts must not attach them here.
		m.composer.resetImages()
		m.composer.resetPastes(append([]string{m.composer.value()}, m.cur().queued...)...)
		m.composer.seedImageCounter(hist)
		m.clearSelection()
		m.cur().items = nil
		m.appendBanner(m.cur())
		if m.branchPick == nil {
			m.cur().items = append(m.cur().items, &noticeItem{mark: "⏷", text: "Resumed session — " + msg.sel.Title(), style: dimStyle, local: true})
		}
		if msg.moved {
			m.addNotice("Now runs in "+homePath(m.workspace)+" instead of "+homePath(msg.sel.Workspace), dimStyle)
		}
		// Resume restores the recorded mode, which can grant more than this run had; the status
		// line alone is too quiet for authority the user did not just choose.
		if cur := m.agent.PermissionModeString(); cur != msg.prevMode {
			m.addNotice("Permission mode: "+cur+" (was "+msg.prevMode+"), restored from the resumed session", errorStyle)
		}
		m.seedHistory(hist)
		if branch := m.branchPick; branch != nil {
			m.addNotice(branch.Output+" Switched to the copy.", dimStyle)
			m.branchPick = nil
		}
		// After seedHistory, so the revived children can claim the task blocks it rebuilt.
		m.populateSubagentRows()
		// Only now: the reset above would deny the session's waiting prompts and stop its running turn.
		msg.resumed.StartFeed()
		m.transcript.setFollow(true)
		m.reduceMotion = m.agent.ReduceMotionEnabled()
		m.mouseClicks = m.agent.MouseClicksEnabled()
		m.recap.setEnabled(m.agent.RecapEnabled())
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
		info, err := root.NewBlankSession(cmp.Or(msg.sel.Workspace, m.workspace))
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

	case argumentOptionsMsg:
		m.landArgumentOptions(msg)
		return m, nil

	case pickerCatalogMsg:
		m.landModelCompletions(msg)
		return m, nil

	case claudeAccountNamesMsg:
		m.landClaudeAccountNames(msg)
		return m, nil

	case goalCommandResultMsg:
		return m.applyGoalCommandResult(msg)
	case goalConditionMsg:
		return m.applyGoalCondition(msg)

	case planCommandResultMsg:
		return m.applyPlanCommandResult(msg)

	case idleEvictMsg:
		if !m.switcher.evictDue(msg, m.agentsIdle()) {
			return m, nil
		}
		for i, s := range m.sessions {
			if s.evictable(i == m.active) {
				s.hidden = true
			}
		}
		m.switcher.evicted(m.sessions, m.active)
		return m, nil

	case viewAgentMsg:
		m.switchSession(msg.session)
		return m, nil

	case stopAgentMsg:
		m.stopSession(msg.session)
		return m, nil

	case stopAllAgentsMsg:
		m.stopAllAgents()
		return m, nil

	case openTasksMsg:
		model, cmd, _ := m.openOverlay("tasks", "")
		return model, cmd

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
		m.transcript.setFollow(true)
		m.rebuild()
		return m, nil

	case planDecidedMsg:
		root := m.session(rootSessionID)
		if msg.note != "" {
			root.items = append(root.items, &userItem{text: msg.note})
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
		line := &noticeItem{text: m.confirmDecisionLabel(msg), style: plainStyle, local: msg.agent != "" || m.cur().id != rootSessionID}
		// A reseed keeps a local line only at the top level, and a grant outlasts the call, so only a plain approval folds.
		plain := msg.approved && msg.suffix == ""
		filed := false
		if !line.local && msg.callID != "" {
			if call := m.cur().runningCall(msg.callID, ""); call != nil {
				// With several calls open, the line goes under the one that asked, where a reseed puts it.
				m.cur().items, filed = fileUnderCall(m.cur().items, call, line, !plain)
			}
		}
		switch {
		case filed:
		case plain && !line.local:
			m.cur().items = appendApproval(m.cur().items, line)
		default:
			m.cur().items = append(m.cur().items, line)
		}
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
		root.items = append(root.items, &askAnswerItem{lines: msg.lines})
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
	m.addNoticeTo(owner, "Resolved somewhere else.", dimStyle)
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
	m.transcript.closeSearch()
	// ↑/↓/enter drive the prompt now, not the agent list.
	m.switcher.blur()
	m.host.show(graceNow())
	res, cmd := m.host.update(promptShownMsg{viewed: m.activeID()})
	next, shown := m.applySurfaceResult(res, cmd)
	if fm, ok := next.(FSModel); ok {
		*m = fm
	}
	// The asker's calls show at once, so the prompt's command is in view; a prompt names no call.
	if s := m.sessionByID[p.session()]; s != nil {
		for _, t := range s.running {
			t.arrived = time.Time{}
		}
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
		queued := s.queued[0]
		s.queued = s.queued[1:]
		// A shell command goes out as a message here, with the images it was typed with.
		text := m.composer.takeTyped(queued)[0].text
		prompt := promptSpec{text: text}
		if resolved, problem, ok := slashPromptSpec(s.agent, text); ok {
			if problem != "" {
				s.items = append(s.items, &noticeItem{text: problem, style: errorStyle, local: true})
				continue
			}
			prompt = resolved
		}
		item := &userItem{text: text}
		// The images go with the message, so the input gets the command back, which names their files.
		s.unread = &unreadPrompt{item: item, typed: queued}
		s.items = append(s.items, item)
		s.lastSent = queued
		turnCtx := s.beginOwnTurn(m.ctx)
		return tea.Batch(m.spinner.Tick, runAgentTurn(s.agent, turnCtx, prompt, m.composer.pasteRefs(text), m.composer.takeImages(text), s.id))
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

// resetToRootSession stops all turns and collapses to the root; clearAgentChildren drops children.
func (m *FSModel) resetToRootSession(clearAgentChildren bool) {
	m.forgetRewind()
	// Every session, not just the root: a child prompted from the switcher runs on its own context.
	m.stopAllSessions(clearAgentChildren)
	if clearAgentChildren {
		m.sessions[0].agent.ClearSubagents(m.ctx)
	}
	m.cur().items = nil
	m.cur().streaming = nil
	root := m.sessions[0]
	root.items, root.streaming = nil, nil
	root.resetTimelineState()
	root.draft = inputDraft{}
	root.historyStale = false
	m.sessions = []*agentSession{root}
	m.sessionByID = map[string]*agentSession{rootSessionID: root}
	m.active = 0
	m.agent = root.agent
	m.switcher.leave()
	m.subBlocks = map[string]*subagentItem{}
}

// redrawCleared repaints the window onto the fresh conversation a clear left.
func (m *FSModel) redrawCleared(notice string) tea.Cmd {
	m.composer.resetImages()
	m.composer.resetPastes(append([]string{m.composer.value()}, m.cur().queued...)...)
	m.clearSelection()
	m.appendBanner(m.cur())
	m.addNotice(notice, dimStyle)
	m.transcript.setFollow(true)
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
	if owner == rootSessionID && m.activeID() == rootSessionID {
		return m.interruptTurn()
	}
	for i, s := range m.sessions {
		if s.id == owner {
			m.stopSession(i)
			break
		}
	}
	m.rebuild()
	return m.nextConfirm()
}

// clearSelection drops both drag selections, whose stored rows go wrong once the screen changes.
func (m *FSModel) clearSelection() {
	m.transcript.clearSelection()
	m.composer.clearSelection()
}

// appendStreamTo grows the in-flight message; background text renders on finalize or switch-in.
func (m *FSModel) appendStreamTo(s *agentSession, chunk string) {
	m.finalizeThinkingFor(s)
	if s.streaming == nil {
		s.streaming = &assistantItem{streaming: true}
		s.items = append(s.items, s.streaming)
	}
	s.streaming.raw += chunk
	if s == m.cur() {
		m.transcript.markDirty()
	}
}

// continueSeededReply makes the reply the history ended with the one in flight: a turn already running when the
// window opened streamed it before then, and its next chunks continue it rather than starting another.
func (s *agentSession) continueSeededReply() {
	if s.streaming != nil || len(s.items) == 0 {
		return
	}
	if reply, ok := s.items[len(s.items)-1].(*assistantItem); ok {
		// Its rendered markdown stops at the seed; the raw text shows until the reply ends and renders again.
		reply.streaming, reply.rendered = true, ""
		s.streaming = reply
	}
}

// continueSeededThought makes the thought the history ended with the one in flight, so the turn's next reasoning
// continues it rather than joining it as a part of its own.
func (s *agentSession) continueSeededThought() {
	if s.thinking != nil || len(s.items) == 0 {
		return
	}
	if th, ok := s.items[len(s.items)-1].(*thinkingItem); ok {
		th.streaming, th.started = true, time.Now()
		s.thinking = th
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
		m.transcript.markDirty()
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
	w = max(w-stepIndent, 1)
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
	w = max(w-stepIndent, 1)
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
	// A thought that opens with a heading streams as its newest heading alone, so its markdown waits until it ends.
	if s.thinking != nil && s.thinking.streaming && !opensWithHeading(s.thinking.raw) {
		renderThinking(s.thinking, m.contentWidth())
	}
}

// discardStreamingFor drops a cut-short reply unfinalized, so its retry has nothing to duplicate.
func (m *FSModel) discardStreamingFor(s *agentSession) {
	if s.thinking != nil {
		s.items = dropItemFrom(s.items, s.thinking)
		s.thinking = nil
		if s == m.cur() {
			m.transcript.markDirty()
		}
	}
	if s.streaming == nil {
		return
	}
	s.items = dropItemFrom(s.items, s.streaming)
	s.streaming = nil
	if s == m.cur() {
		m.transcript.markDirty()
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
	s.streaming = nil
}

// restyle redraws in the terminal's new colors: the composer keeps the styles it was built with, the transcript and surfaces their last render.
func (m *FSModel) restyle() tea.Cmd {
	m.composer.textarea.SetStyles(textareaStyles())
	m.reflowMarkdown()
	m.rebuild()
	return m.host.broadcast(fsReflowMsg{gen: m.reflowGen})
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
		case *planItem:
			v.lines = nil // drawn in the previous terminal colors after a theme change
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

func (m *FSModel) addNotice(text string, style lipgloss.Style) {
	m.addNoticeTo(m.cur(), text, style)
}

func (m *FSModel) addNoticeTo(s *agentSession, text string, style lipgloss.Style) {
	s.items = append(s.items, &noticeItem{text: text, style: style, local: true})
}

func announcementText(msg AnnouncementMsg) string {
	text := sanitizePanelText(strings.TrimSpace(msg.Text))
	if msg.From == "" {
		return text
	}
	return dimStyle.Render("Message from "+sanitizeLabel(msg.From)+":") + "\n" + text
}

// setVerbose drops every session's per-block expansions: ctrl+o is a mode, not a per-block toggle.
func (m *FSModel) setVerbose(v bool) {
	m.transcript.setVerbose(v)
	for _, s := range m.sessions {
		s.collapse.clear()
	}
}

// renderItemLines separates items with a blank unless one attaches up; owners holds -1 for blanks.
func renderItemLines(items []transcriptItem, width int) (lines []string, owners []int) {
	var prev transcriptItem
	for i, it := range items {
		if u, ok := it.(*userItem); ok {
			above, ok := prev.(*userItem)
			u.continued = ok && above.fromMain == u.fromMain
		}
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
		prev = it
	}
	return lines, owners
}

func (m *FSModel) repaintItem(target transcriptItem) bool {
	return m.transcript.repaintItem(m.cur().items, target, m.contentWidth(), m.lineW())
}

func (m *FSModel) rebuild() {
	s := m.cur()
	m.layoutImages(s.items)
	s.collapse.applyTo(s.items, !m.transcript.verbose)
	m.transcript.rebuild(s.items, m.contentWidth(), m.lineW(), m.tailLines)
}

// rebuildAnchored keeps a scrolled-up reader's top item in place when every block changes height.
func (m *FSModel) rebuildAnchored() {
	anchor := m.transcript.topItem()
	m.rebuild()
	m.transcript.scrollToItem(anchor)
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
	m.switcher.reanchor(m.sessions, m.active, func() bool { return m.shellsPillShown() })
	// View reuses this render, so the footer builds once per frame, not for measure and draw.
	footer := m.layoutFooter()
	height := max(m.height-lipgloss.Height(footer.text), 1)
	if selector, ok := m.host.owner().(mouseSelector); ok && height != m.transcript.vp.Height() {
		selector.clearMouseSelection()
		footer = m.layoutFooter()
	}
	m.footerCache = footer.text
	m.draftImagePlacements = footer.images
	m.nextDraftImage = footer.nextImage
	inputTop := footer.inputTop
	m.transcript.resize(m.width, height)
	// The footer's line 0 sits at screen row vp.Height(), directly below the viewport.
	if inputTop < 0 {
		m.inputBoxTop = -1
		m.inputBoxLines = 0
	} else {
		m.inputBoxTop = m.transcript.vp.Height() + inputTop
		m.inputBoxLines = lipgloss.Height(m.composer.textarea.View())
	}
	// After the height the tail hangs from; here so queue and spinner mutators needn't refresh it.
	frozen := m.transcriptFrozen()
	off := m.transcript.vp.YOffset()
	if !m.transcript.repaintTail(m.lineW(), m.tailLines) {
		m.rebuild()
	}
	// Frozen, it skips the bottom-pin: a growing footer covers rows instead of scrolling the chat.
	m.transcript.settle(frozen, off)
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
	// Already stopped and waiting on its end event; stopping again would pause the goal twice.
	if m.cur().stopping() {
		return m, nil
	}
	// A command's round trip holding the slot is no goal turn, so stopping it leaves the goal running.
	goalPausing := m.cur().command == nil && m.pausesGoal()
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

// stopTurn stops the viewed window's turn; goalPausing only adds the goal's line.
func (m *FSModel) stopTurn(goalPausing bool) {
	m.dropPrompts(func(p prompt) bool { return m.stoppedByInterrupt(p.session()) })
	s := m.cur()
	// Ahead of the stop, whose batch boundary would otherwise hand the model what goes back to the composer.
	pending := m.takeBackPending(s)
	unread := s.stopTurn(goalPausing)
	if s.id == rootSessionID {
		m.markSubagentsInterrupted(false)
	}
	m.handBack(s, unread, pending)
	if !s.stopping() {
		// Nothing streamed, a command's round trip or a prompt the model never read, so nothing is recorded.
		m.finalizeStreamingFor(s)
		if unread == nil {
			m.addNotice(unrecordedInterruptNotice, dimStyle)
		}
		if goalPausing {
			m.addNotice(goalPausedNote, dimStyle)
		}
	}
	m.rebuild()
}

// handBack returns a stop's unread text to the input in send order, taking the prompt out of the transcript.
func (m *FSModel) handBack(s *agentSession, prompt *unreadPrompt, pending []string) bool {
	var back []inputDraft
	if prompt != nil {
		if start := slices.Index(s.items, transcriptItem(prompt.item)); start >= 0 {
			end := start + 1
			for end < len(s.items) {
				if _, image := s.items[end].(*imageItem); !image {
					break
				}
				end++
			}
			s.items = slices.Delete(s.items, start, end)
		}
		if prompt.typed != "" {
			back = append(back, inputDraft{text: prompt.typed})
		}
	}
	return m.returnToDraft(s, append(back, m.composer.takeTyped(pending...)...))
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
	m.addNotice(unrecordedInterruptNotice, dimStyle)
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
		m.addNotice(noActionsToApprove, dimStyle)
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
		echo = &unreadPrompt{item: &userItem{text: echoUser}, typed: s.lastSent}
		s.items = appendAttachmentItems(append(s.items, echo.item), images)
	}
	m.transcript.setFollow(true)
	if serverapi.IsOrgModel(m.agent.Model()) && m.agent.Allocation() == "" {
		m.pendingPrompt = prompt
		m.pendingImages = images
		m.pendingEcho = echo
		m.rebuild()
		return m.openAllocationPicker()
	}
	s.unread = echo
	turnCtx := s.beginOwnTurn(m.ctx)
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runAgentTurn(m.agent, turnCtx, prompt, m.composer.pasteRefs(prompt.text), images, s.id))
}

// steerCurrent delivers text into the running turn, or queues it if the turn just ended.
func (m FSModel) steerCurrent(text string) (tea.Model, tea.Cmd) {
	m.idleGen++
	s := m.cur()
	images := m.composer.referencedImages(text)
	id, delivered, err := m.agent.Steer(m.ctx, text, m.composer.pasteRefs(text), images)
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
	m.composer.takeImages(text)
	s.lastSent = text
	m.transcript.setFollow(true)
	s.steered = append(s.steered, steeredNote{text: text, sent: text, id: id, images: images})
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
	return m.returnToDraft(s, m.composer.takeTyped(m.takeBackPending(s)...))
}

func (m *FSModel) returnToDraft(s *agentSession, back []inputDraft) bool {
	if len(back) == 0 {
		return false
	}
	if s != m.cur() {
		s.draft = joinDrafts(back, s.draft)
		return true
	}
	m.composer.setDraft(joinDrafts(back, m.composer.draft()))
	return true
}

// takeBackPending empties s's pending messages; one the model already has shows as sent instead.
func (m *FSModel) takeBackPending(s *agentSession) []string {
	texts, read := m.withdrawPending(s)
	for _, n := range read {
		s.items = appendAttachmentItems(append(s.items, &userItem{text: n.text}), n.images)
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
			m.composer.restoreImages(n.images)
			continue
		}
		read = append(read, n)
	}
	texts = append(texts, s.queued...)
	s.steered, s.queued = nil, nil
	return texts, read
}

// startShell runs a `!` command; RunShellCommand records it and its output, and the session starts a turn that replies to them.
func (m FSModel) startShell(command string) (tea.Model, tea.Cmd) {
	s := m.cur()
	echo := &shellEchoItem{command: command, local: true, running: true}
	s.items = append(s.items, echo)
	m.transcript.setFollow(true)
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
	m.transcript.setFollow(true)
	m.rebuild()
	// What queued meanwhile waits for a reply on this session, as for any turn.
	return m.drainQueue(cmds)
}

// readOnlySlashCommands never mutate session state, so they run mid-turn instead of queueing.
var readOnlySlashCommands = map[string]bool{
	"help":    true,
	"version": true,
	"recap":   true,
}

// midTurnSlashCommands can change session state without waiting for the running turn to finish.
var midTurnSlashCommands = map[string]bool{
	"retry":       true,
	"rename":      true,
	"hooks":       true,
	"permissions": true,
	"add-dir":     true,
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

// runCommandCmd runs a slash command off the loop and hands its answer to done.
func runCommandCmd(ctx context.Context, svc CommandService, name, args string, done func(result string, err error) tea.Msg) tea.Cmd {
	return func() tea.Msg { return done(svc.HandleSlashCommand(ctx, name, args)) }
}

type clearCommandResultMsg struct {
	from   *switchSpinner
	result string
	err    error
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

type offLoopCommandResultMsg struct {
	session string
	echo    *userItem
	stopped bool
	result  string
	err     error
}

// offLoopSlashCommands are round trips to the model, and a slow one would freeze the transcript and any prompt the turn raises.
var offLoopSlashCommands = map[string]bool{
	"recap": true,
}

// echoCommand finalizes a streaming block first: a command answered mid-turn would otherwise echo above the rest of the reply.
func (m *FSModel) echoCommand(s *agentSession, name, args string) *userItem {
	m.finalizeStreamingFor(s)
	echo := &userItem{text: slashInvocationText(name, args)}
	s.items = append(s.items, echo)
	return echo
}

// runOffLoopCommand echoes the command at once; an idle window's round trip counts as a turn until the answer hangs off the echo.
func (m FSModel) runOffLoopCommand(name, args string) (tea.Model, tea.Cmd) {
	s := m.cur()
	echo := m.echoCommand(s, name, args)
	ctx, cancel := context.WithCancel(m.ctx)
	var spin tea.Cmd
	if !s.working() {
		s.beginCommand(cancel, echo)
		spin = m.spinner.Tick
	}
	m.transcript.setFollow(true)
	m.rebuild()
	return m, tea.Batch(spin, runCommandCmd(ctx, m.agent, name, args, func(result string, err error) tea.Msg {
		defer cancel()
		return offLoopCommandResultMsg{session: s.id, echo: echo, stopped: ctx.Err() != nil, result: result, err: err}
	}))
}

// landOffLoopCommand hangs the answer off its echo, wherever later items put it.
func (m FSModel) landOffLoopCommand(msg offLoopCommandResultMsg) (tea.Model, tea.Cmd) {
	// The window that asked may have closed; what it held is not the next one's to show.
	s := m.session(msg.session)
	if s == nil {
		return m, nil
	}
	// Stopped: the interrupt notice under the echo is its answer.
	if msg.stopped {
		return m, nil
	}
	// Only a command still holding the turn slot ends a turn; one that ran during a turn, or whose slot a turn took, just answers.
	held := s.command == msg.echo
	if held {
		s.endTurn()
	}
	answer := commandAnswer(msg.result, msg.err)
	if i := slices.Index(s.items, transcriptItem(msg.echo)); i >= 0 {
		s.items = slices.Insert(s.items, i+1, transcriptItem(answer))
	} else {
		s.items = append(s.items, msg.echo, answer)
	}
	if !held {
		m.rebuild()
		return m, nil
	}
	if !m.isActive(s.id) {
		return m, m.startQueuedTurn(s)
	}
	m.rebuild()
	return m.drainQueue(nil)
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
	if offLoopSlashCommands[cmdName] {
		return m.runOffLoopCommand(cmdName, cmdArgs)
	}
	result, err := m.agent.HandleSlashCommand(m.ctx, cmdName, cmdArgs)
	if err != nil {
		m.addNotice("Error: "+err.Error(), errorStyle)
		m.rebuild()
		return m, nil
	}
	m.addCommandAnswer(result)
	m.rebuild()
	return m, nil
}

// addCommandAnswer shows a command's answer; one whose change the session announced answers with nothing.
func (m *FSModel) addCommandAnswer(result string) {
	if result != "" {
		m.addNotice(result, dimStyle)
	}
}

func (m FSModel) submitMessage(text string) (tea.Model, tea.Cmd) {
	m.rewindUndo = nil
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
		cmdName = m.composer.canonicalCommand(cmdName)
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
		case "fork", "branch":
			return m.fork(cmdName, cmdArgs)
		case "goal":
			return m.handleGoalCommand(cmdArgs)
		case "plan":
			return m.runPlanCommand(cmdArgs)
		}

		// Checked before MCP prompts so an mcp__-named user command stays reachable.
		if prompt, problem, ok := slashPromptSpec(m.agent, text); ok {
			if problem != "" {
				m.composer.restoreLastSent(text)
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
		if cmdName == "clear" || cmdName == "archive" {
			// Both leave the root's session for the root window, so they act on the root agent even from a child's.
			target = m.session(rootSessionID)
		}
		if target.turnInFlight() {
			// Mutating commands block on the agent's turn; waiting would freeze the UI, even the
			// permission prompt that turn may be about to raise.
			m.addNotice(stillWorking(target), dimStyle)
			m.rebuild()
			return m, nil
		}
		if cmdName == "archive" {
			return m.archiveCurrent()
		}
		if cmdName == "upgrade" {
			if model, cmd, ok := m.runUpgrade(); ok {
				return model, cmd
			}
		}
		if offLoopSlashCommands[cmdName] {
			return m.runOffLoopCommand(cmdName, cmdArgs)
		}
		if cmdName == "skills" {
			// Off the loop: /skills may scan or hash bundles.
			s := newSpinnerSurface("Updating skills...")
			m.openSurface(s)
			return m, s.start(runCommandCmd(m.ctx, target.agent, cmdName, cmdArgs, func(result string, err error) tea.Msg {
				return skillsCommandResultMsg{from: s, args: cmdArgs, result: result, err: err}
			}))
		}
		if cmdName == "compact" {
			// A model round trip, so off the loop; the composer stays live to queue behind it.
			ctx, cancel := context.WithCancel(m.ctx)
			target.compactCancel = cancel
			target.compaction = &compactItem{start: time.Now(), spinnerFrame: m.blockSpinnerFrame()}
			// Echoed like a prompt: once closed, the progress block leaves no record of the ask.
			target.items = append(target.items,
				&userItem{text: slashInvocationText(cmdName, cmdArgs)},
				target.compaction)
			m.transcript.setFollow(true)
			m.rebuild()
			return m, tea.Batch(m.spinner.Tick, runCompactCommandCmd(ctx, target.agent, cmdArgs, target.id, target.compaction))
		}
		if cmdName == "clear" {
			// Off the loop: /clear's lease fsync and child wait would freeze the UI.
			s := newSwitchSpinner()
			m.openSurface(s)
			return m, s.start(runCommandCmd(m.ctx, target.agent, cmdName, cmdArgs, func(result string, err error) tea.Msg {
				return clearCommandResultMsg{from: s, result: result, err: err}
			}))
		}
		result, err := target.agent.HandleSlashCommand(m.ctx, cmdName, cmdArgs)
		if err != nil {
			m.addNotice("Error: "+err.Error(), errorStyle)
			m.rebuild()
			return m, nil
		}
		m.agent.RecordCommandOutput(cmdName, cmdArgs, result)
		m.addCommandAnswer(result)
		m.rebuild()
		return m, clearStrayWrites()
	}

	images := m.composer.takeImages(text)
	// Prune against every session's draft and queue, or a paste in another window's draft is lost.
	keep := []string{m.composer.textarea.Value()}
	for _, s := range m.sessions {
		keep = append(keep, s.draft.text)
		keep = append(keep, s.queued...)
	}
	for _, typed := range m.composer.typedCommands {
		keep = append(keep, typed.draft.text)
	}
	m.composer.pruneImages(keep...)
	return m.startTurn(linkifyImagePlaceholders(text, images), promptSpec{text: text}, images)
}

// openOverlay opens the surface an overlay command names, or switches for /claude-code use without one, if it may run mid-turn.
func (m FSModel) openOverlay(name, args string) (tea.Model, tea.Cmd, bool) {
	switch {
	case name == "claude-code":
		svc, ok := m.sessions[0].agent.(claudeAccountService)
		if !ok {
			return m, nil, false
		}
		words := strings.Fields(args)
		if name, all, ok := claudeUseArgs(words); ok && all {
			return m, useClaudeAccountEverywhere(m.ctx, svc, name), true
		} else if ok {
			return m, useClaudeAccount(m.ctx, svc, name), true
		}
		panel := newClaudeAccountsSurface(m.ctx, svc, m.claudeUsageCache())
		completion := m.composer.claudeCompletion
		if completion.loaded && completion.err == nil && time.Since(completion.loadedAt) < time.Minute {
			t := panel.tabs[0].(*claudeAccountsTab)
			t.accounts = make([]serverapi.ClaudeAccount, len(completion.names))
			for i, name := range completion.names {
				t.accounts[i] = serverapi.ClaudeAccount{Name: name}
			}
			t.setRows(len(t.accounts)+1, func(int) string { return "" })
			t.gen = 1
		}
		m.openSurface(panel)
		t := panel.tabs[0].(*claudeAccountsTab)
		if len(words) > 0 && len(words) <= 2 && words[0] == "login" {
			name := "default"
			if len(words) == 2 {
				name = words[1]
			}
			return m, t.login(name), true
		}
		if len(words) == 2 && words[0] == "remove" {
			t.confirmRemove(words[1])
			return m, panel.show(0), true
		}
		if len(words) > 0 && (len(words) != 1 || words[0] != "use") {
			t.note = "Usage: /claude-code [login <name>|use [--all] <name>|remove <name>]"
		}
		return m, panel.show(0), true
	case name == "antigravity":
		cmd, took := m.antigravityOverlay(strings.Fields(args))
		return m, cmd, took
	case name == "model" && args == "":
		model, cmd := m.openModelPicker(sessionModel)
		return model, cmd, true
	case name == "allocation" && args == "" && serverapi.IsOrgModel(m.agent.Model()):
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
	case name == "diff":
		d := newDiffSurface(m.ctx, m.agent)
		m.openSurface(d)
		return m, d.open(), true
	case name == "agents" && args == "":
		model, cmd := m.openAgentCenter()
		return model, cmd, true
	case name == "tasks":
		s := newShellsSurface(m.ctx, m.agent, args)
		m.openSurface(s)
		return m, s.open(), true
	case name == "web":
		model, cmd := m.handleWebCommand(args)
		return model, cmd, true
	case name == "resume":
		// Sessions are the root's; a child adopting one would append its transcript to it.
		root := m.sessions[0].agent
		m.openSurface(newSessionPickerSurface(root, m.workspace, m.banner, scopeCwd))
		return m, nil, true
	// openPermissions and openSettings change m, so each runs before m is returned, not in the same return.
	case name == "permissions" && args == "":
		cmd := m.openPermissions()
		return m, cmd, true
	case name == "settings":
		cmd := m.openSettings(settingsList)
		return m, cmd, true
	case name == "status":
		cmd := m.openSettings(settingsStatus)
		return m, cmd, true
	case name == "cost" || name == "usage":
		cmd := m.openSettingsAs(settingsUsage, tabShownMsg{refresh: args == "refresh"})
		return m, cmd, true
	case name == "effort" && args == "":
		e := newEffortSurface(m.agent, m.reduceMotion)
		m.openSurface(e)
		return m, e.armWave(), true
	case name == "add-dir" && strings.TrimSpace(args) == "":
		m.openSurface(newAddDirSurface(m.ctx, m.agent))
		return m, nil, true
	// --remember already says what to do with the directory, so only a bare path asks.
	case name == "add-dir" && !rememberArgs(args):
		return m, checkDirectoryCmd(m.ctx, m.agent, args, dirCheckedMsg{}), true
	}
	return m, nil, false
}

// askToAddDir confirms the directory /add-dir <path> resolved to, or says why it can't be added.
func (m FSModel) askToAddDir(msg dirCheckedMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.err != nil:
		return m.update(noticeMsg{text: "Could not check the directory: " + msg.err.Error(), style: errorStyle})
	case msg.check.Problem != "":
		return m.update(noticeMsg{text: msg.check.Problem, style: errorStyle})
	}
	m.openSurface(newAddDirChoice(msg.check.Path))
	return m, nil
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
		step.composer.takeTyped(next)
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
	seeded := buildTranscriptItems(items, m.contentWidth(), m.sessionWorkspace, m.isPlanFile)
	if s.id == rootSessionID {
		noteRunningShells(seeded, s.agent.RunningShells(), s.agent.RunningMonitors())
		if m.backgroundAgentsPending() {
			waitOnBackgroundAgents(seeded)
		}
	}
	s.items = append(s.items, seeded...)
	if todos, ok := todosFromHistory(items); ok {
		s.todos = todos
	}
}

// buildTranscriptItems is shared by live resume and the read-only preview so the two can't diverge.
func buildTranscriptItems(items []HistoryItem, width int, workspace string, isPlanFile func(string) bool) []transcriptItem {
	var out []transcriptItem
	// Results pair by call id; one without, from an older session, pairs FIFO, so every call takes a slot.
	var pending []pendingResult
	for _, it := range items {
		switch it.Kind {
		case "user":
			if command, output, ok := recordedShellRun(it.Text); ok {
				out = append(out, &shellEchoItem{command: command})
				if output = strings.TrimRight(output, "\n"); output != "" {
					out = append(out, &shellOutputItem{output: output})
				}
				continue
			}
			if isRecordedBlock(it.Text) {
				continue
			}
			if it.Scheduled != nil {
				out = append(out, newScheduledRun(it.Scheduled, it.Text))
				continue
			}
			out = appendImageItems(append(out, &userItem{text: it.Text, fromMain: it.FromMain}), it.Images)
		case "turn_end":
			if it.TurnEnd != nil {
				out = append(out, newTurnEndItem(*it.TurnEnd, time.Now()))
			}
		case "recap":
			out = append(out, &recapItem{text: it.Text})
		case "plan_view":
			// The record names the file, so this shows the plan as it is now, or its path if gone.
			out = append(out, &userItem{text: it.ToolName},
				&commandAnswerItem{text: planAnswerLine(it.ToolName, it.Text, width), style: dimStyle})
			if it.PlanBody != "" {
				out = append(out, &planItem{plan: it.PlanBody})
			}
		case "goal_progress":
			if p, ok := serverapi.DecodeGoalProgress(it.Text); ok {
				out = append(out, &goalProgressItem{msg: GoalProgressFromWire(p)})
			}
		case "goal_view":
			// The answer is the record: what /goal said when it ran, not a re-read like plan_view.
			out = append(out, &userItem{text: it.ToolName},
				&commandAnswerItem{text: it.Text, style: lipgloss.NewStyle()})
		case "compaction":
			// An automatic compaction has no /compact to hang off; its notice is the live one's record.
			if it.ToolName == "" {
				out = append(out, &noticeItem{mark: compactedMark, text: "Conversation compacted", style: dimStyle, detail: it.Text})
				continue
			}
			out = append(out, &userItem{text: it.ToolName}, &compactItem{done: true, summary: it.Text})
		case "notice":
			if n := parseSubagentNotice(it.Text); n != nil {
				if !n.stopped {
					out = append(out, &taskNoticeItem{notice: *n})
				}
				continue
			}
			out = append(out, newNotice(it.Text, false))
		case "warning":
			out = append(out, newNotice(it.Text, true))
		case "error":
			out = append(out, &noticeItem{text: "Agent error: " + it.Text, style: errorStyle})
		case "thinking":
			out = appendThinking(out, &thinkingItem{raw: it.Text, duration: time.Duration(it.DurationMs) * time.Millisecond}, width)
		case "assistant":
			if isInterruptionMarker(it.Text) {
				// Filed as the assistant's, but a status written on interrupt, not an answer.
				out = append(out, &noticeItem{text: strings.Trim(it.Text, "[]"), style: dimStyle})
				continue
			}
			a := &assistantItem{raw: it.Text}
			renderAssistant(a, width)
			out = append(out, a)
		case "tool_call":
			if it.ToolName == "TodoWrite" {
				// No block, but the result still needs a slot so later ones pair correctly.
				pending = append(pending, pendingResult{it.CallId, &toolItem{}})
				continue
			}
			if it.ToolName == "ExitPlanMode" {
				// The plan is the whole argument, so it rebuilds as the live block, not a Q&A pair.
				pending = append(pending, pendingResult{it.CallId, &toolItem{}})
				out = append(out, &planItem{plan: planFromArgs(it.ToolArgs)})
				continue
			}
			if hiddenTranscriptTool(it.ToolName) {
				if d := it.Decision; d != nil && len(d.Answers) > 0 {
					// The record holds every answer; the result still needs a slot so later ones pair correctly.
					out = append(out, &askAnswerItem{lines: askAnswerLines(d.Answers, d.Status == serverapi.DecisionDenied)})
					pending = append(pending, pendingResult{it.CallId, &toolItem{}})
					continue
				}
				// The answer is in a later tool_result; its slot keeps a mixed batch paired.
				blk := &askAnswerItem{lines: []askAnswerLine{{question: askQuestionFromArgs(it.ToolArgs)}}}
				out = append(out, blk)
				pending = append(pending, pendingResult{it.CallId, blk})
				continue
			}
			if it.ToolName == "Task" {
				// Rebuild the live Task widget, not the raw call whose args carry the whole prompt.
				desc, agentType := taskCallFromArgs(it.ToolArgs)
				blk := &subagentItem{description: sanitizeLabel(desc), agentType: agentTypeLabel(agentType), done: true}
				out = append(out, blk)
				pending = append(pending, pendingResult{it.CallId, blk})
				continue
			}
			t := &toolItem{name: it.ToolName, args: it.ToolArgs, callID: it.CallId, startLine: serverapi.DiffStartLine(workspace, it.ToolName, it.ToolArgs), planFile: planFileEdit(it.ToolName, it.ToolArgs, isPlanFile)}
			out = appendToolBlock(out, t)
			pending = append(pending, pendingResult{it.CallId, t})
			if it.Decision != nil {
				out = appendDecision(out, t, *it.Decision, true)
			}
		case "tool_result":
			if len(pending) == 0 {
				continue
			}
			slot := max(slices.IndexFunc(pending, func(p pendingResult) bool { return it.CallId != "" && p.callID == it.CallId }), 0)
			switch b := pending[slot].item.(type) {
			case *askAnswerItem:
				b.lines[0].answer = it.Text
				if strings.HasPrefix(it.Text, serverapi.AskChatResultPrefix) {
					b.lines[0].answer = askChatLabel
				}
			case *subagentItem:
				if strings.HasPrefix(it.Text, backgroundStartedPrefix) || strings.HasPrefix(it.Text, backgroundMovedPrefix) {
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
			pending = slices.Delete(pending, slot, slot+1)
			out = appendImageItems(out, it.Images)
		}
	}
	// A question with no result yet is still waiting, and its prompt shows it, not an answered block.
	for _, slot := range pending {
		if blk, ok := slot.item.(*askAnswerItem); ok {
			out = slices.DeleteFunc(out, func(it transcriptItem) bool { return it == transcriptItem(blk) })
		}
	}
	return out
}

// pendingResult is a call in a rebuilt transcript waiting for its result, with the id the result names it by.
type pendingResult struct {
	callID string
	item   transcriptItem
}

// These must match how subagent.go begins the result of a task started in the background, and of one send now moved there.
const (
	backgroundStartedPrefix = "Started background subagent"
	backgroundMovedPrefix   = "The user sent a message while subagent"
)

// interruptedNotice is how the user's stop reads, live and replayed from its marker.
var interruptedNotice = strings.Trim(serverapi.InterruptedMarker, "[]")

// compactedMark leads automatic compaction's row, live in the agent's notice text and replayed.
const compactedMark = "✻"

// unrecordedInterruptNotice is a stop the session keeps no marker for.
const unrecordedInterruptNotice = "(interrupted)"

const goalPausedNote = "Goal paused; /goal resume to pick it back up."

// isInterruptionMarker must match the message agent.go files when a turn is stopped, for any reason.
func isInterruptionMarker(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasPrefix(text, "[Request interrupted ") && strings.HasSuffix(text, ".]")
}

// replaceWithBackgroundLaunch turns the Task block of a task that runs in the background into a row of the launch tree.
func replaceWithBackgroundLaunch(out []transcriptItem, blk *subagentItem) []transcriptItem {
	for i, item := range slices.Backward(out) {
		if item != transcriptItem(blk) {
			continue
		}
		rows, from, to := []subagentLaunchRow{{description: blk.description, color: blk.color}}, i, i+1
		if from > 0 {
			if above, ok := out[from-1].(*subagentLaunchItem); ok {
				rows = slices.Concat(above.rows, rows)
				from--
			}
		}
		if to < len(out) {
			if below, ok := out[to].(*subagentLaunchItem); ok {
				rows = slices.Concat(rows, below.rows)
				to++
			}
		}
		return slices.Replace(out, from, to, transcriptItem(&subagentLaunchItem{rows: rows}))
	}
	return out
}
