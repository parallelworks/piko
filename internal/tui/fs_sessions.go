package tui

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/piko/serverapi"
)

// agentSession is the root agent or a subagent, the sole owner of its transcript and turn state.
type agentSession struct {
	id    string // rootSessionID or a subagent id
	name  string // "main" or a short slug of the subagent description
	agent AgentRunner

	items     []transcriptItem
	streaming *assistantItem
	thinking  *thinkingItem
	// running holds the calls this turn started that have not ended, oldest first.
	running []*toolItem
	// reviewing holds the tool calls the automatic reviewer is judging, and decided those it has finished.
	reviewing map[string]bool
	decided   map[string]bool
	collapse  collapseChoices // the user's expand/collapse choices, by tool-call ordinal

	events               <-chan any
	cancelTurn           context.CancelFunc
	command              *userItem // the echo of a command holding the turn slot while its round trip runs
	compaction           *compactItem
	compactCancel        context.CancelFunc
	shell                *shellRun
	turnStart            time.Time
	requestStart         time.Time
	turnWord             string // status word for the current turn, picked once at turn start
	waitingForUsageLimit bool
	queued               []string
	draft                inputDraft // typed while this session was viewed
	lastSent             string     // this session's most recent submission, restored when its turn fails before a reply

	// takeBack stops a turn this window started as cancelTurn does, and hands its prompt back.
	takeBack context.CancelFunc
	// unread is the turn's prompt until the model reads it; a stop until then takes it back.
	unread *unreadPrompt
	// pausedGoal: this window's stop paused the goal, which the line ending the turn names.
	pausedGoal bool

	color       string        // agent-type display color
	agentType   string        // custom agent type the child runs as; empty for plain Task children
	started     time.Time     // when the child's current delegated task began
	doneAt      time.Time     // when its last run ended, so the fold keeps the newest finishers listed
	ranFor      time.Duration // how long its last run went, frozen at its end
	todos       []todoRow     // this agent's working plan, pinned above the composer
	taskRunning bool          // a subagent's initial Task is still running
	failed      bool          // the last run ended in error
	stopped     bool          // the last run was stopped
	background  bool          // task detached from the spawning turn; a root interrupt does not stop it
	fromHistory bool          // child transcript is rebuilt from ConversationHistory on switch-in
	// hidden only hides the row; the session stays registered, and a rerun shows it again.
	hidden bool
	// dirty: history changed outside the event stream; reseeding only then keeps local items.
	dirty bool
	// historyStale is a peer's rewrite deferred to the turn's end; nothing announces it twice.
	historyStale   bool
	historyRewound bool
	// steered went into the running turn ahead of queued; the daemon holds them until the model reads them.
	steered []steeredNote
}

// steeredNote keeps the text as typed for this window and as sent, and the id the daemon named it by.
type steeredNote struct {
	text, sent, id string
	images         []ImageAttachment
}

// readAs reports whether a user_note names this message: by id, or by text from a daemon that names none.
func (n steeredNote) readAs(noteID, content string) bool {
	if noteID != "" {
		return n.id == noteID
	}
	return n.sent == content
}

// pendingTexts is what waits on the turn, steered messages first, as the model reads them before the queue runs.
func (s *agentSession) pendingTexts() []string {
	texts := make([]string, 0, len(s.steered)+len(s.queued))
	for _, n := range s.steered {
		texts = append(texts, n.text)
	}
	return append(texts, s.queued...)
}

func (s *agentSession) pendingCount() int { return len(s.steered) + len(s.queued) }

// canSendNow: a turn or a child's task runs with steered messages the model hasn't read.
func (s *agentSession) canSendNow() bool {
	return len(s.steered) > 0 && (s.phase() == phaseTurn || s.taskRunning)
}

// turnPhase is what a session's turn is doing; a delegated child stays idle while its task runs.
type turnPhase int

const (
	phaseIdle turnPhase = iota
	phaseTurn
	phaseShell
)

// phase reads the work the session holds; a `!` comes first, since a turn opened behind it waits for it.
func (s *agentSession) phase() turnPhase {
	switch {
	case s.shell != nil:
		return phaseShell
	case s.events != nil || s.cancelTurn != nil:
		return phaseTurn
	}
	return phaseIdle
}

// stopping: the run was stopped, and its stream still carries what the session records until its end event.
func (s *agentSession) stopping() bool { return s.stopped && s.events != nil }

// shellRun is a `!` command in flight; its result lands only while it is still the session's run.
type shellRun struct {
	command string
	cancel  context.CancelFunc
	start   time.Time
	echo    *shellEchoItem
	leaving bool // the window exits once the run lands, moved to the background
}

// interruptCalls closes the calls a stopped turn left open, as the session records them.
func (s *agentSession) interruptCalls() {
	for len(s.running) > 0 {
		s.endCall(s.running[0], serverapi.UserInterruptedTool(s.running[0].name), false)
	}
}

// runningCall is the call an event names; a daemon older than tool_end's call id names none, so the newest call of that name stands in.
func (s *agentSession) runningCall(callID, name string) *toolItem {
	for _, t := range slices.Backward(s.running) {
		if callID != "" && t.callID == callID || callID == "" && t.name == name {
			return t
		}
	}
	return nil
}

func (s *agentSession) endCall(t *toolItem, result string, isError bool) {
	t.result, t.isError, t.done = result, isError, true
	s.running = slices.DeleteFunc(s.running, func(r *toolItem) bool { return r == t })
}

// turnInFlight reports whether input must queue rather than submit into this session.
func (s *agentSession) turnInFlight() bool {
	// A user message between tool calls and their results corrupts the provider's history.
	// A compaction holds the turn slot too, so typing queues behind it.
	return s.events != nil || s.cancelTurn != nil || s.taskRunning || s.compaction != nil
}

// runningCommand reports whether s runs a `!` or a Bash call, which ctrl+b moves to the background.
func (s *agentSession) runningCommand() bool {
	return s.shell != nil || slices.ContainsFunc(s.running, func(t *toolItem) bool { return t.name == "Bash" })
}

// activityStart falls back to started, the only clock a delegated task sets.
func (s *agentSession) activityStart() time.Time {
	if !s.turnStart.IsZero() {
		return s.turnStart
	}
	return s.started
}

func (s *agentSession) working() bool { return s.turnInFlight() || s.shell != nil }

// dismissable: x on an idle child drops its row rather than stopping anything.
func (s *agentSession) dismissable() bool {
	return s.id != rootSessionID && !s.taskRunning && s.phase() == phaseIdle
}

// runStart is when the agent's own run began, a turn's or its task's; zero under a `!` or a command, which are the user's.
func (s *agentSession) runStart() time.Time {
	switch {
	case !s.turnStart.IsZero() && s.command == nil:
		return s.turnStart
	case s.taskRunning:
		return s.started
	}
	return time.Time{}
}

// finishRun stops the run's clock; once it is stopped no run is left to time, so a later end event keeps the first end.
func (s *agentSession) finishRun() {
	if start := s.runStart(); !start.IsZero() {
		s.doneAt = time.Now()
		s.ranFor = s.doneAt.Sub(start)
	}
}

// elapsed is how long the running run has gone, else how long the last one went.
func (s *agentSession) elapsed(now time.Time) time.Duration {
	if start := s.runStart(); !start.IsZero() {
		return now.Sub(start)
	}
	return s.ranFor
}

// beginTurn arms a turn; its stream arrives later, with openTurn.
func (s *agentSession) beginTurn(cancel context.CancelFunc) {
	s.cancelTurn = cancel
}

// beginCommand holds the turn slot for a command's round trip, so the window shows it working, esc stops it and typing queues behind it.
func (s *agentSession) beginCommand(cancel context.CancelFunc, echo *userItem) {
	s.beginTurn(cancel)
	s.command = echo
	s.turnStart = time.Now()
	s.turnWord = randomActivityWord()
}

// releaseCommand hands a command's hold on the turn slot to a turn that starts meanwhile, leaving its round trip running.
func (s *agentSession) releaseCommand() {
	s.command = nil
	s.cancelTurn = nil
}

// beginOwnTurn arms a turn this window starts, whose stop can also take its prompt back.
func (s *agentSession) beginOwnTurn(parent context.Context) context.Context {
	ctx, cancel := context.WithCancelCause(parent)
	s.beginTurn(func() { cancel(nil) })
	s.takeBack = func() { cancel(ErrPromptUnread) }
	return ctx
}

func (s *agentSession) openTurn(events <-chan any) {
	s.events = events
	s.waitingForUsageLimit = false
	s.turnStart = time.Now()
	s.taskRunning = false
	s.failed = false
	s.stopped = false
	s.requestStart = time.Now()
	s.turnWord = randomActivityWord()
}

type unreadPrompt struct {
	item *userItem
	// typed is what goes back to the input: a steer replaces lastSent, and a peer's prompt has none here.
	typed string
}

// stopTurn keeps a streaming turn for its end event, and ends one that streamed nothing, handing back its unread prompt.
func (s *agentSession) stopTurn(pausingGoal bool) *unreadPrompt {
	unread := s.unread
	// A command holding the turn slot is the user's, not a run of the agent's.
	if s.command == nil && (s.events != nil || s.cancelTurn != nil) {
		s.stopped = true
	}
	if unread == nil && s.stopping() {
		if s.cancelTurn != nil {
			s.cancelTurn()
			s.cancelTurn = nil
		}
		s.takeBack = nil
		s.pausedGoal = s.pausedGoal || pausingGoal
		return nil
	}
	if unread != nil && s.takeBack != nil {
		s.takeBack()
	}
	s.endTurn()
	return unread
}

// endTurn drops the stream too: handlers guard on events, so a stale one lets late events in.
func (s *agentSession) endTurn() {
	s.finishRun()
	if s.cancelTurn != nil {
		s.cancelTurn()
		s.cancelTurn = nil
	}
	s.takeBack = nil
	s.unread = nil
	s.events = nil
	s.waitingForUsageLimit = false
	s.command = nil
	s.turnStart = time.Time{}
	s.pausedGoal = false
	// A review the turn's end cut short sends no verdict.
	s.reviewing = nil
	// With the stream gone no end event can reach a call still running, which would otherwise run forever inside its rollup.
	for len(s.running) > 0 {
		s.endCall(s.running[0], orphanedCallResult, true)
	}
}

// orphanedCallResult settles a call whose turn ended before its end event, so nothing says how it went.
const orphanedCallResult = "(interrupted)"

func (s *agentSession) beginShell(command string, cancel context.CancelFunc) *shellRun {
	s.shell = &shellRun{command: command, cancel: cancel, start: time.Now()}
	return s.shell
}

func (s *agentSession) endShell() {
	if s.shell != nil {
		s.shell.cancel()
		if s.shell.echo != nil {
			s.shell.echo.running = false
		}
		s.shell = nil
	}
}

// viewedChildWorking catches a delegated task, which phase gates miss: it stays idle.
func (m FSModel) viewedChildWorking() bool {
	cur := m.cur()
	return cur.id != rootSessionID && (cur.taskRunning || cur.events != nil)
}

// anyAgentRunning keeps the spinner ticking while any session, viewed or not, is working.
func (m FSModel) anyAgentRunning() bool {
	// A goal check has no turn or event stream, so nothing else keeps the spinner ticking.
	if m.sessions[0].agent.GoalStatus().Checking {
		return true
	}
	for _, s := range m.sessions {
		if s.events != nil || s.taskRunning || s.compaction != nil || s.command != nil {
			return true
		}
	}
	return false
}

// evictable exempts every row that is the only route back to what it leads to.
func (s *agentSession) evictable(viewed bool) bool {
	// The root leads to main, a failed row to its notice, and a draft would be stranded.
	return s.id != rootSessionID && !viewed && !s.failed && strings.TrimSpace(s.draft.text) == "" && !s.working()
}

func (m FSModel) agentsIdle() bool {
	for _, s := range m.sessions {
		if s.working() {
			return false
		}
	}
	// Undelivered work becomes a root turn moments later, so evicting on it would only undo.
	// The root owns that queue; m.agent is whichever session is viewed.
	return !m.sessions[0].agent.PendingSubagentWork()
}

// backgroundAgentsPending reports a background child still running, or a result main hasn't read.
func (m FSModel) backgroundAgentsPending() bool {
	if m.sessions[0].agent.PendingSubagentWork() {
		return true
	}
	return slices.ContainsFunc(m.sessions, func(s *agentSession) bool {
		return s.id != rootSessionID && s.background && s.taskRunning
	})
}

// A different timeline can have no plan and reuse tool-call ordinals for unrelated calls.
func (s *agentSession) resetTimelineState() {
	s.todos = nil
	s.collapse.clear()
	s.historyRewound = false
}

// reseedFromHistory renders at the current width, so no reflow is needed after.
func (m *FSModel) reseedFromHistory(s *agentSession) {
	// A live turn's streamed text is not in history yet, so a reseed would wipe it until it lands.
	if s.events != nil {
		return
	}
	local := localItems(s.items)
	s.dirty = false
	s.historyStale = false
	if s.historyRewound {
		s.resetTimelineState()
	}
	before := callsBefore(s.items, len(s.items))
	s.items = nil
	s.streaming = nil
	// The banner is in no history, so put it back above the history, where it was drawn.
	if s.id == rootSessionID {
		m.appendBanner(s)
	}
	m.seedHistoryInto(s, s.agent.ConversationHistory())
	s.items = append(s.items, local...)
	// Fewer calls means compaction renumbered ordinals; old choices would open untouched blocks.
	if callsBefore(s.items, len(s.items)) < before {
		s.collapse.clear()
	}
	if s.id == rootSessionID {
		m.reclaimSubagentBlocks()
		m.colorRebuiltDeliveries()
	}
}

func (m *FSModel) refreshRootHistory(rewind bool) {
	root := m.sessions[0]
	root.historyRewound = root.historyRewound || rewind
	if root.events != nil || m.host.holdingSession() {
		// Nothing announces the change twice, so the flag makes the turn's end reseed.
		root.historyStale = true
		return
	}
	m.reseedFromHistory(root)
	m.rebuild()
}

// reclaimSubagentBlocks re-points subBlocks at rebuilt items; the old ones render nowhere.
func (m *FSModel) reclaimSubagentBlocks() {
	rebuilt := m.unclaimedSubagentBlocks()
	for id, b := range m.subBlocks {
		if blk := claimSubagentBlock(rebuilt, b.description); blk != nil {
			m.subBlocks[id] = blk
		}
	}
}

// appendBanner restores the banner, which no history holds, wherever the root's items are emptied.
func (m *FSModel) appendBanner(s *agentSession) {
	if m.banner == (Banner{}) {
		return
	}
	s.items = append(s.items, &bannerItem{banner: m.banner, announcement: m.announcement})
}

// showAnnouncement puts the startup announcement under the header, so every restore of the banner keeps it.
func (m *FSModel) showAnnouncement(text string) {
	m.announcement = text
	for _, it := range m.session(rootSessionID).items {
		if b, ok := it.(*bannerItem); ok {
			b.announcement = text
			return
		}
	}
}

// localItems keeps the UI-owned items, which a rebuild from history would drop for good.
func localItems(items []transcriptItem) []transcriptItem {
	var local []transcriptItem
	for _, it := range items {
		if localOnlyItem(it) {
			local = append(local, it)
		}
	}
	return local
}

func localOnlyItem(it transcriptItem) bool {
	switch v := it.(type) {
	case *noticeItem:
		return v.local
	case *shellEchoItem:
		return v.local
	case *shellOutputItem:
		return v.local
	}
	return false
}

// replyStart is where the reply still streaming begins, which reaches the history after anything filed meanwhile.
func (s *agentSession) replyStart() int {
	if i := slices.IndexFunc(s.items, func(it transcriptItem) bool {
		return s.thinking != nil && it == transcriptItem(s.thinking) || s.streaming != nil && it == transcriptItem(s.streaming)
	}); i >= 0 {
		return i
	}
	return len(s.items)
}

// sessionNoticeAt is where a session's line goes: above a prompt the session has yet to take, else above the reply still streaming.
func (m FSModel) sessionNoticeAt() int {
	root := m.sessions[0]
	untaken := m.pendingEcho
	if untaken == nil && root.events == nil && root.takeBack != nil {
		untaken = root.unread
	}
	if untaken != nil {
		if i := slices.Index(root.items, transcriptItem(untaken.item)); i >= 0 {
			return i
		}
	}
	return root.replyStart()
}

// reseedActiveFromHistory keeps a viewed child live mid-task, when only labels arrive.
func (m *FSModel) reseedActiveFromHistory() {
	m.reseedPending = false
	m.reseedFromHistory(m.cur())
	m.rebuild()
}

func (m FSModel) cur() *agentSession { return m.sessions[m.active] }
func (m *FSModel) activeID() string  { return m.sessions[m.active].id }

func (m *FSModel) applySubagentEvent(msg SubagentEventMsg) {
	switch msg.Type {
	case "subagent_start":
		m.applySubagentStart(msg.ID, msg.Description, msg.Background, msg.Color, msg.AgentType)
	case "subagent_action":
		m.applySubagentAction(msg.ID, msg.Action)
	case "subagent_end":
		m.applySubagentEnd(msg.ID, msg.Summary, msg.IsError, msg.Interrupted)
	case "subagent_delivered":
		m.applySubagentDelivered(msg.Notice)
	case "subagent_user_note":
		m.applySubagentUserNote(msg.ID, msg.Action, msg.NoteID)
	case "subagent_decision":
		if msg.Decision != nil {
			m.applySubagentDecision(msg.ID, *msg.Decision)
		}
	case serverapi.EventSubagentDismissed:
		m.applySubagentDismissed(msg.ID)
	}
}

// applySubagentDismissed drops the row another window dismissed, unless this one is viewing it, has it at work, or
// holds a draft that the row is the only way back to.
func (m *FSModel) applySubagentDismissed(id string) {
	i := slices.IndexFunc(m.sessions, func(s *agentSession) bool { return s.id == id })
	if i > 0 && i != m.active && m.sessions[i].dismissable() && strings.TrimSpace(m.sessions[i].draft.text) == "" {
		m.dismissSession(i)
	}
}

// applySubagentDecision shows a delegated task's running reviews on its activity line and its block's, and the verdict in its transcript.
func (m *FSModel) applySubagentDecision(id string, d serverapi.ToolDecision) {
	s := m.sessionByID[id]
	if s == nil {
		return
	}
	m.applyDecision(s, d)
	if d.Status != serverapi.DecisionReviewing && d.Status != serverapi.DecisionAborted {
		s.dirty = true
	}
	if block := m.subBlocks[id]; block != nil && block.reviewing != len(s.reviewing) {
		block.reviewing = len(s.reviewing)
		if m.activeID() == rootSessionID && !m.repaintItem(block) {
			m.rebuild()
		}
	}
}

// applySubagentStart opens a switcher session and a transcript block for a delegated task.
func (m *FSModel) applySubagentStart(id, description string, background bool, color, agentType string) {
	desc := sanitizeLabel(description)
	// Sanitized where stored: a repo-supplied type name must not smuggle control bytes.
	agentType = agentTypeLabel(agentType)
	if s, exists := m.sessionByID[id]; exists && s.taskRunning && background && !s.background {
		// Send now moved a running foreground task to the background, so its block becomes the launch a replay rebuilds.
		s.background = true
		if block := m.subBlocks[id]; block != nil {
			delete(m.subBlocks, id)
			root := m.sessions[0]
			if i := slices.Index(root.items, transcriptItem(block)); i >= 0 {
				root.collapse.drop(callsBefore(root.items, i))
			}
			root.items = replaceWithBackgroundLaunch(root.items, block)
			if m.activeID() == rootSessionID {
				m.rebuild()
			}
		}
		return
	}
	if s, exists := m.sessionByID[id]; exists {
		// A resumed child runs again: reopen its session and block.
		s.taskRunning = true
		s.failed = false
		s.stopped = false
		s.hidden = false
		s.dirty = true
		s.background = background
		s.started = time.Now()
		s.turnWord = randomActivityWord()
		if agentType != "" {
			s.agentType = agentType
		}
		if block := m.subBlocks[id]; block != nil {
			block.done = false
			block.background = background
			if agentType != "" {
				block.agentType = agentType
			}
		} else if background {
			m.appendBackgroundLaunch(s.name, s.color)
		} else {
			m.appendSubagentBlock(id, s.name, s.color, s.agentType)
		}
		return
	}
	if block, exists := m.subBlocks[id]; exists {
		// A dismissed child's rerun reuses its block; it must spin, not keep its old summary.
		block.done = false
		block.background = background
	} else if background {
		m.appendBackgroundLaunch(desc, color)
	} else {
		m.appendSubagentBlock(id, desc, color, agentType)
	}
	agent := m.sessions[0].agent.Subagent(id)
	if agent == nil {
		// A start queued before /clear has no agent, and an agentless row panics on selection.
		return
	}
	child := &agentSession{
		id:          id,
		name:        desc,
		agent:       agent,
		fromHistory: true,
		dirty:       true,
		taskRunning: true,
		background:  background,
		color:       color,
		agentType:   agentType,
		started:     time.Now(),
		turnWord:    randomActivityWord(),
	}
	m.sessions = append(m.sessions, child)
	m.sessionByID[id] = child
}

func (m *FSModel) appendSubagentBlock(id, description, color, agentType string) {
	block := &subagentItem{description: description, color: color, agentType: agentType}
	m.subBlocks[id] = block
	m.appendToRoot(block)
}

func (m *FSModel) applySubagentAction(id, action string) {
	// Each action is one line; an embedded newline would desync the line-to-item mapping below.
	action = sanitizeLabel(action)
	if child := m.session(id); child != nil {
		child.dirty = true
		if child.id == m.activeID() {
			m.reseedPending = true
		}
	}
	if block := m.subBlocks[id]; block != nil {
		block.actions = append(block.actions, action)
		block.latestAction = action
		block.spinnerFrame = m.blockSpinnerFrame()
		if m.activeID() == rootSessionID && !m.repaintItem(block) {
			m.rebuild()
		}
	}
}

// applySubagentUserNote stops showing a child's steered message as waiting once the child reads it; its history draws it.
func (m *FSModel) applySubagentUserNote(id, note, noteID string) {
	child := m.session(id)
	if child == nil {
		return
	}
	if i := slices.IndexFunc(child.steered, func(n steeredNote) bool { return n.readAs(noteID, note) }); i >= 0 {
		child.steered = slices.Delete(child.steered, i, i+1)
	}
	child.dirty = true
	if child.id == m.activeID() {
		m.reseedActiveFromHistory()
	}
}

func (m *FSModel) applySubagentEnd(id, summary string, isError, interrupted bool) {
	if interrupted {
		m.applySubagentStop(id)
		return
	}
	// A summary can carry a provider error's text, so strip its control bytes.
	summary = sanitizeLabel(summary)
	desc := id
	background := false
	if child := m.session(id); child != nil {
		desc = child.name
		background = child.background
		// A review the task's end cut short sends no verdict.
		child.reviewing = nil
		child.finishRun()
		child.taskRunning = false
		// The daemon's end wins over a stop this window drew first: the task finished anyway.
		child.failed, child.stopped = isError, false
		m.endSubagentTask(child)
		if isError {
			// History lacks the error; without this local notice a failed view just stops.
			m.addNoticeTo(child, "Task failed: "+summary, errorStyle)
		}
		if child.id == m.activeID() {
			m.reseedActiveFromHistory()
		}
	}
	block := m.subBlocks[id]
	if block == nil && background {
		// Its line comes with its result, once that reaches the main conversation.
		return
	}
	if block == nil {
		block = &subagentItem{description: desc}
		m.subBlocks[id] = block
		m.appendToRoot(block)
	}
	block.summary = summary
	block.done = true
	block.reviewing = 0
	block.isError = isError
	// Collapse is left alone: forcing it could only undo a deliberate expansion.
	if m.activeID() == rootSessionID {
		m.rebuild()
	}
}

// applySubagentStop ends a task someone stopped: the window that stopped it drew its end then, and the others draw it now.
func (m *FSModel) applySubagentStop(id string) {
	child := m.session(id)
	if child != nil && child.taskRunning {
		m.markSubagentInterrupted(child)
	}
	// Done or not: a block rebuilt from history reads done while its task runs, and one drawn before /clear has no session.
	if block := m.subBlocks[id]; block != nil {
		interruptBlock(block)
	}
	if child != nil {
		m.endSubagentTask(child)
		if child.id == m.activeID() {
			m.reseedActiveFromHistory()
			return
		}
	}
	if m.activeID() == rootSessionID {
		m.rebuild()
	}
}

func (m *FSModel) endSubagentTask(child *agentSession) {
	// A message the task ended without reading runs next instead of waiting dimmed.
	if len(child.steered) > 0 {
		child.queued = m.takeBackPending(child)
	}
	child.dirty = true
}

// appendBackgroundLaunch groups back-to-back launches, so a batch of Task calls reads as one tree.
func (m *FSModel) appendBackgroundLaunch(description, color string) {
	root := m.session(rootSessionID)
	if root == nil {
		return
	}
	row := subagentLaunchRow{description: description, color: color}
	if len(root.items) > 0 {
		if group, ok := root.items[len(root.items)-1].(*subagentLaunchItem); ok {
			group.rows = append(group.rows, row)
			if m.activeID() == rootSessionID {
				m.rebuild()
			}
			return
		}
	}
	m.appendToRoot(&subagentLaunchItem{rows: []subagentLaunchRow{row}})
}

// animateRunningBlocks stamps the spinner onto running task blocks, which render only on the root.
func (m *FSModel) animateRunningBlocks() []transcriptItem {
	if m.reduceMotion || m.activeID() != rootSessionID {
		return nil
	}
	var updated []transcriptItem
	for _, b := range m.subBlocks {
		if !b.done {
			b.spinnerFrame = m.spinner.View()
			updated = append(updated, b)
		}
	}
	return updated
}

// stampRunningShell ages the viewed session's running `!`, returning its echo to repaint.
func (m *FSModel) stampRunningShell() *shellEchoItem {
	run := m.cur().shell
	if run == nil || run.echo == nil {
		return nil
	}
	run.echo.elapsed = time.Since(run.start)
	return run.echo
}

// ageRunningCalls stamps the viewed session's running calls, reporting whether one just began running long.
func (m *FSModel) ageRunningCalls() bool {
	prompted := m.host.shownPrompt() != nil
	now := time.Now()
	began := false
	for _, t := range m.cur().running {
		switch {
		case t.longRunning:
		case prompted:
			t.started = now
		case now.Sub(t.started) >= backgroundHintAfter:
			t.longRunning = true
			began = true
		}
		t.elapsed = now.Sub(t.started)
	}
	return began
}

// dotBlinkTicks spinner ticks, at the spinner's 10 frames a second, hold each phase of a running step's dot.
const dotBlinkTicks = 5

// blinkRunningStep flips the dots of the viewed session's streaming reply and running calls, returning the items to repaint.
func (m *FSModel) blinkRunningStep() []transcriptItem {
	m.dotTicks++
	if m.dotTicks%dotBlinkTicks != 0 {
		return nil
	}
	off := !m.reduceMotion && m.dotTicks/dotBlinkTicks%2 == 1
	s := m.cur()
	var repaint []transcriptItem
	if a := s.streaming; a != nil {
		a.dotOff = off
		repaint = append(repaint, a)
	}
	for _, t := range s.running {
		t.dotOff = off
		if h := holderOf(s.items, t); !slices.Contains(repaint, h) {
			repaint = append(repaint, h)
		}
	}
	return repaint
}

// holderOf is the top-level item that draws t: the run it joined, or t itself.
func holderOf(items []transcriptItem, t *toolItem) transcriptItem {
	for _, it := range slices.Backward(items) {
		if g, ok := it.(*toolGroupItem); ok && slices.Contains(g.tools, t) {
			return g
		}
	}
	return t
}

// blockSpinnerFrame is empty under reduce motion, so the block falls back to its static dot.
func (m *FSModel) blockSpinnerFrame() string {
	if m.reduceMotion {
		return ""
	}
	return m.spinner.View()
}

// styledAgentName falls back to the id for a child spawned without a description.
func styledAgentName(name, id, color string) string {
	n := sanitizeLabel(name)
	if n == "" {
		n = id
	}
	if st, ok := agentColorStyle(color); ok {
		return st.Render(n)
	}
	return n
}

// applySubagentDelivered marks where a background task's result or message entered the main conversation.
func (m *FSModel) applySubagentDelivered(notice string) {
	n := parseSubagentNotice(notice)
	if n == nil {
		return
	}
	item := &taskNoticeItem{notice: *n}
	if s := m.sessionByID[n.id]; s != nil {
		item.color = s.color
	}
	m.appendToRoot(item)
}

func (m *FSModel) colorRebuiltDeliveries() {
	for _, it := range m.sessions[0].items {
		t, ok := it.(*taskNoticeItem)
		if !ok {
			continue
		}
		if s := m.sessionByID[t.notice.id]; s != nil {
			t.color = s.color
		}
	}
}

// markSubagentsInterrupted stops rows spinning now: subagent_end may lag or never come.
func (m *FSModel) markSubagentsInterrupted(includeBackground bool) {
	for _, s := range m.sessions {
		// Detached background children survive a root interrupt but not a stop-all.
		if s.id != rootSessionID && s.taskRunning && (includeBackground || !s.background) {
			m.markSubagentInterrupted(s)
		}
	}
}

func (m *FSModel) markSubagentInterrupted(s *agentSession) {
	s.finishRun()
	s.taskRunning = false
	s.stopped = true
	s.reviewing = nil
	m.markSubagentBlockInterrupted(s)
}

// markSubagentBlockInterrupted marks the block done; left open it would freeze on a spinner frame.
func (m *FSModel) markSubagentBlockInterrupted(s *agentSession) {
	block := m.subBlocks[s.id]
	if block == nil {
		// A background child has no block, so its stop gets its own line.
		if s.background {
			m.appendToRoot(&taskNoticeItem{notice: subagentNotice{id: s.id, description: s.name, stopped: true, elapsed: s.ranFor}, color: s.color})
		}
		return
	}
	if !block.done {
		interruptBlock(block)
	}
}

func interruptBlock(block *subagentItem) {
	block.done = true
	block.reviewing = 0
	block.isError = true
	block.summary = "interrupted"
}

// populateSubagentRows registers resumed children hidden: a resume restores nothing to show.
func (m *FSModel) populateSubagentRows() {
	rootAgent := m.sessions[0].agent
	blocks := m.unclaimedSubagentBlocks()
	for _, info := range rootAgent.Subagents() {
		if m.subBlocks[info.ID] == nil {
			if blk := claimSubagentBlock(blocks, sanitizeLabel(info.Description)); blk != nil {
				m.subBlocks[info.ID] = blk
			}
		}
		if _, ok := m.sessionByID[info.ID]; ok {
			continue
		}
		child := rootAgent.Subagent(info.ID)
		if child == nil {
			continue
		}
		s := &agentSession{id: info.ID, name: sanitizeLabel(info.Description), agent: child, fromHistory: true, hidden: true, background: info.Background, color: info.Color, agentType: agentTypeLabel(info.AgentType)}
		m.sessions = append(m.sessions, s)
		m.sessionByID[info.ID] = s
	}
	m.colorRebuiltDeliveries()
}

// unclaimedSubagentBlocks lists id-less rebuilt blocks by description, so a rerun reuses one.
func (m *FSModel) unclaimedSubagentBlocks() map[string][]*subagentItem {
	claimed := make(map[*subagentItem]bool, len(m.subBlocks))
	for _, b := range m.subBlocks {
		claimed[b] = true
	}
	out := map[string][]*subagentItem{}
	for _, it := range m.sessions[0].items {
		b, ok := it.(*subagentItem)
		if !ok || claimed[b] {
			continue
		}
		out[b.description] = append(out[b.description], b)
	}
	return out
}

// claimSubagentBlock takes the next block per description, so siblings each get their own.
func claimSubagentBlock(blocks map[string][]*subagentItem, description string) *subagentItem {
	queued := blocks[description]
	if len(queued) == 0 {
		return nil
	}
	blocks[description] = queued[1:]
	return queued[0]
}

func (m *FSModel) appendToRoot(item transcriptItem) {
	root := m.session(rootSessionID)
	if root == nil {
		return
	}
	if root.id == m.activeID() {
		m.cur().items = append(m.cur().items, item)
		m.rebuild()
		return
	}
	root.items = append(root.items, item)
}

func currentModelName(agent AgentRunner) string { return agent.ModelName(agent.Model()) }

// session treats an empty id as the viewed session: untagged events belong to the current view.
func (m *FSModel) session(id string) *agentSession {
	if id == "" {
		return m.sessions[m.active]
	}
	return m.sessionByID[id]
}

func (m *FSModel) isActive(id string) bool {
	return id == "" || id == m.activeID()
}

// saveActive stows the window's draft; the session already holds the rest.
func (m *FSModel) saveActive() {
	m.sessions[m.active].draft = m.composer.draft()
}

// loadActive rebuilds a child from its history, since its task runs outside the TUI event stream.
func (m *FSModel) loadActive() {
	s := m.sessions[m.active]
	m.agent = s.agent
	// Reseed only on first view or outside changes; always reseeding erases local notices.
	if (s.fromHistory && (s.dirty || len(s.items) == 0)) || s.historyStale {
		m.reseedFromHistory(s)
	} else {
		// A resize reflows only the viewed transcript, so catch up on one missed in the background.
		m.reflowMarkdown()
	}
	// Each session keeps its own draft, so a half-typed prompt stays with the agent it was meant for.
	if m.composer.value() != s.draft.text {
		m.composer.setValue(s.draft.text)
	}
	m.composer.droppedPaths = s.draft.droppedPaths
	m.rebuild()
}

func (m *FSModel) switchSession(target int) {
	if target < 0 || target >= len(m.sessions) || target == m.active {
		return
	}
	m.forgetRewind()
	m.saveActive()
	m.active = target
	m.transcript.setFollow(true)
	m.reseedPending = false // the switch-in reseed below supersedes any queued one
	m.loadActive()
}
