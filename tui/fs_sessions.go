package tui

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// agentSession is one switchable agent in the footer switcher: the root/main
// agent or a subagent. It is the single owner of its transcript and turn
// state, viewed or not; event routing mutates the owning session and the view
// renders cur().
type agentSession struct {
	id    string // rootSessionID or a subagent id
	name  string // "main" or a short slug of the subagent description
	agent AgentRunner

	items     []transcriptItem
	streaming *assistantItem
	thinking  *thinkingItem
	lastTool  *toolItem
	collapse  collapseChoices // the user's expand/collapse choices, by tool-call ordinal

	events        <-chan any
	cancelTurn    context.CancelFunc
	compaction    *compactItem
	compactCancel context.CancelFunc
	turnStart     time.Time
	requestStart  time.Time
	turnWord      string // status word for the current turn, picked once at turn start
	queued        []string
	draft         string // composer text typed while this session was viewed
	lastSent      string // this session's most recent submission, restored on interrupt
	state         agentState
	assistantOpen bool // an assistant header has rendered since the last user message

	color        string    // agent-type display color for the switcher dot
	agentType    string    // custom agent type the child runs as; empty for plain Task children
	started      time.Time // when the child's current delegated task began, for the finished line's duration
	doneAt       time.Time // when its last task ended, so the fold keeps the newest finishers listed
	activity     string    // switcher activity line ("reading foo.go", "idle", "Done (...)")
	todos        []todoRow // this agent's working plan, pinned above the composer
	taskRunning  bool      // a subagent's initial Task is still running
	failed       bool      // the last run ended in error; the switcher paints the activity in errorStyle
	background   bool      // task detached from the spawning turn; a root interrupt does not stop it
	producedText bool      // the running turn committed assistant text (else the empty-response notice)
	fromHistory  bool      // child transcript is rebuilt from ConversationHistory on switch-in
	// hidden keeps the row off the switcher; the session stays live and
	// registered, so this is not a dismissal and a rerun brings the row back.
	hidden bool
	// dirty marks history changes made outside the TUI event stream (Task
	// turns, compaction); switch-in reseeds only then, so local-only items
	// (decision notices) survive idle switches.
	dirty bool
	// historyStale is a peer's rewrite that landed mid-turn, which nothing may
	// reseed over; the turn's end applies it, since nothing announces it twice.
	historyStale bool
}

// turnInFlight reports whether this session's agent is mid-turn: a TUI turn, a
// turn whose events have not arrived yet, or the delegated task that runs
// outside the TUI event loop. Input must never be submitted into such a
// session — a user message landing between an assistant's tool calls and their
// results corrupts the live history the provider sees.
func (s *agentSession) turnInFlight() bool {
	// A running compaction counts: it holds the agent's turn slot, so anything
	// typed meanwhile must queue behind it rather than race it.
	return s.events != nil || s.cancelTurn != nil || s.taskRunning || s.compaction != nil
}

// activityStart is when the work the activity line describes began: the TUI
// turn's start, or the delegated task's, which sets only started.
func (s *agentSession) activityStart() time.Time {
	if !s.turnStart.IsZero() {
		return s.turnStart
	}
	return s.started
}

// viewedChildWorking reports whether the viewed subagent is mid-work. Its
// delegated task runs outside the TUI turn loop, so the session sits in
// stateReady and the state-based gates miss it.
func (m FSModel) viewedChildWorking() bool {
	cur := m.cur()
	return cur.id != rootSessionID && (cur.taskRunning || cur.events != nil)
}

// anyAgentRunning reports whether any session (active or background) has a live
// turn or an in-flight subagent task, so the spinner keeps ticking.
func (m FSModel) anyAgentRunning() bool {
	// A goal check spends tokens session-side with no turn — and so no event
	// stream — to show for it, so the spinner would stop re-ticking without this.
	if m.sessions[0].agent.GoalStatus().Checking {
		return true
	}
	for _, s := range m.sessions {
		if s.events != nil || s.taskRunning || s.compaction != nil {
			return true
		}
	}
	return false
}

const idleRowsShown = 3

// evictable exempts the rows whose only route in is the row itself: the root is
// the way back to the main conversation, the viewed child owns the window, a
// failed child's row leads to its "Task failed" notice, and a child holding an
// unsent draft would lose that text with no way to reach it again.
func (m FSModel) evictable(i int) bool {
	s := m.sessions[i]
	return s.id != rootSessionID && i != m.active && !s.failed &&
		strings.TrimSpace(s.draft) == "" && !s.turnInFlight()
}

// agentsIdle starts the evict countdown. Undelivered subagent work counts as
// busy: it becomes a root continuation turn moments later, so evicting on it
// would only evict and undo.
func (m FSModel) agentsIdle() bool {
	for _, s := range m.sessions {
		if s.turnInFlight() {
			return false
		}
	}
	// The root owns the delivery queue; m.agent is whichever session is viewed.
	return !m.sessions[0].agent.PendingSubagentWork()
}

// runningBackgroundCount is the number of detached children still on their
// initial task, for the waiting notice's count.
func (m FSModel) runningBackgroundCount() int {
	n := 0
	for _, s := range m.sessions {
		if s.id != rootSessionID && s.background && s.taskRunning {
			n++
		}
	}
	return n
}

// reseedFromHistory resets a session's transcript state and reseeds it from
// the agent's conversation history; seeding renders at the current width, so
// no reflow is needed after. A session with a live TUI turn is skipped: its
// in-flight streamed text is not in history yet, so a reseed would wipe it
// from the display until the turn's message lands.
func (m *FSModel) reseedFromHistory(s *agentSession) {
	if s.events != nil {
		return
	}
	local := localItems(s.items)
	s.dirty = false
	s.historyStale = false
	before := callsBefore(s.items, len(s.items))
	s.items = nil
	s.lastTool = nil
	s.streaming = nil
	// The run's banner belongs to no conversation, so a reseed has to put it
	// back — and above the history, where it was drawn.
	if s.id == rootSessionID {
		m.appendBanner(s)
	}
	m.seedHistoryInto(s, s.agent.ConversationHistory())
	s.items = append(s.items, local...)
	// A history that lost calls was compacted, which renumbers every ordinal the
	// choices are keyed by; keeping them would open blocks the user never touched.
	if callsBefore(s.items, len(s.items)) < before {
		s.collapse.clear()
	}
	if s.id == rootSessionID {
		m.reclaimSubagentBlocks()
	}
}

// reclaimSubagentBlocks re-points each child's task block at the item the reseed
// rebuilt for it. The pointers it replaces are off the transcript, so a child
// still running would patch a block nothing renders.
func (m *FSModel) reclaimSubagentBlocks() {
	rebuilt := m.unclaimedSubagentBlocks()
	for id, b := range m.subBlocks {
		if blk := claimSubagentBlock(rebuilt, b.description); blk != nil {
			m.subBlocks[id] = blk
		}
	}
}

// appendBanner puts the run's banner on a transcript. It belongs to no
// conversation, so every path that empties the root's items has to restore it.
func (m *FSModel) appendBanner(s *agentSession) {
	if m.banner == "" {
		return
	}
	s.items = append(s.items, &bannerItem{text: m.banner})
}

// localItems picks out the transcript items the UI owns (decision notices, `!`
// shell blocks), which a rebuild from history would otherwise drop for good.
func localItems(items []transcriptItem) []transcriptItem {
	var local []transcriptItem
	for _, it := range items {
		if localOnlyItem(it) {
			local = append(local, it)
		}
	}
	return local
}

// localOnlyItem reports whether a transcript item exists only in the UI and is
// not re-derivable from the agent's conversation history.
func localOnlyItem(it transcriptItem) bool {
	switch v := it.(type) {
	case *noticeItem:
		return v.local
	case *shellEchoItem, *shellOutputItem:
		return true
	}
	return false
}

// reseedActiveFromHistory rebuilds the active (child) session's transcript from
// its agent's conversation history — used to keep a viewed subagent live during
// its initial task, whose activity arrives only as progress labels.
func (m *FSModel) reseedActiveFromHistory() {
	m.reseedPending = false
	m.reseedFromHistory(m.cur())
	m.rebuild()
}

// cur is the viewed session — the single owner of transcript and turn state.
func (m FSModel) cur() *agentSession            { return m.sessions[m.active] }
func (m *FSModel) activeSession() *agentSession { return m.sessions[m.active] }
func (m *FSModel) activeID() string             { return m.sessions[m.active].id }

// applySubagentEvent routes one child lifecycle event to its transcript and
// switcher effects; pump re-arming stays with the caller.
func (m *FSModel) applySubagentEvent(msg SubagentEventMsg) {
	switch msg.Type {
	case "subagent_start":
		m.applySubagentStart(msg.ID, msg.Description, msg.Background, msg.Color, msg.AgentType)
	case "subagent_action":
		m.applySubagentAction(msg.ID, msg.Action)
	case "subagent_end":
		m.applySubagentEnd(msg.ID, msg.Summary, msg.IsError)
	case "subagent_delivered":
		m.applySubagentDelivered(msg.ID, msg.Description, msg.Summary, msg.Action, msg.Interim)
	}
}

// applySubagentStart opens a switcher session and a live transcript block for a
// delegated task (the root agent owns every child).
func (m *FSModel) applySubagentStart(id, description string, background bool, color, agentType string) {
	desc := sanitizeLabel(description)
	// Sanitized at the storage point: subagentItem.render titles the block
	// with it, and a repo-supplied type name must not smuggle control bytes
	// into the terminal.
	agentType = agentTypeLabel(agentType)
	if s, exists := m.sessionByID[id]; exists {
		// A resumed child runs again: reopen its session and block.
		s.taskRunning = true
		s.failed = false
		s.hidden = false
		s.activity = "resuming…"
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
		}
		return
	}
	if block, exists := m.subBlocks[id]; exists {
		// A dismissed child restarting reuses its block; it must spin again
		// rather than keep showing the previous run's Done summary.
		block.done = false
		block.background = background
	} else if background {
		m.appendBackgroundLaunch(desc, color)
	} else {
		if root := m.session(rootSessionID); root != nil && !root.assistantOpen {
			m.appendToRoot(&turnHeaderItem{model: root.agent.Model()})
			root.assistantOpen = true
		}
		block := &subagentItem{description: desc, background: background, color: color, agentType: agentType}
		m.subBlocks[id] = block
		m.appendToRoot(block)
	}
	agent := m.sessions[0].agent.Subagent(id)
	if agent == nil {
		// A start queued before /clear emptied the registry: the block above
		// still records it, but a switcher row without an agent would panic on
		// selection.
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
		activity:    "starting…",
	}
	m.sessions = append(m.sessions, child)
	m.sessionByID[id] = child
}

func (m *FSModel) applySubagentAction(id, action string) {
	// The block renders each action as one line; an embedded newline would
	// desynchronize the transcript's line-to-item mapping below it.
	action = sanitizeLabel(action)
	if child := m.session(id); child != nil {
		child.activity = action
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

func (m *FSModel) applySubagentEnd(id, summary string, isError bool) {
	// The summary can carry a provider error's text; strip control bytes before
	// it lands in the block, the switcher row, and the child's transcript.
	summary = sanitizeLabel(summary)
	desc := id
	color := ""
	background := false
	var elapsed time.Duration
	if child := m.session(id); child != nil {
		desc = child.name
		color = child.color
		background = child.background
		if !child.started.IsZero() {
			elapsed = time.Since(child.started)
		}
		child.taskRunning = false
		child.failed = isError
		child.doneAt = time.Now()
		status := "Done"
		if isError {
			status = "Failed"
		}
		child.activity = status + " (" + summary + ")"
		child.dirty = true
		if isError {
			// The child's conversation history has no record of the turn error,
			// so without this a failed child's view just stops mid-task. Local:
			// reseeds from history keep it.
			m.addNoticeTo(child, "Task failed: "+summary, errorStyle)
		}
		if child.id == m.activeID() {
			m.reseedActiveFromHistory()
		}
	}
	block := m.subBlocks[id]
	if block == nil && background {
		// A background child has no block; its launch notice already stands in
		// the transcript, so its completion is announced as its own line.
		verb := "finished"
		if isError {
			verb = "failed"
		}
		m.appendToRoot(&noticeItem{text: subagentFinishedLine(desc, id, color, verb, elapsed), style: plainStyle})
		return
	}
	if block == nil {
		block = &subagentItem{description: desc}
		m.subBlocks[id] = block
		m.appendToRoot(block)
	}
	block.summary = summary
	block.done = true
	block.isError = isError
	// Collapse state is left alone: the block starts collapsed, so forcing it
	// here could only undo a deliberate expansion.
	if m.activeID() == rootSessionID {
		m.rebuild()
	}
}

// appendBackgroundLaunch announces a detached child on the root transcript.
// Children spawned back-to-back join the same launch group, so one batch of
// Task calls reads as a single tree rather than a stack of blocks.
func (m *FSModel) appendBackgroundLaunch(description, color string) {
	root := m.session(rootSessionID)
	if root == nil {
		return
	}
	if !root.assistantOpen {
		m.appendToRoot(&turnHeaderItem{model: root.agent.Model()})
		root.assistantOpen = true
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

// subagentFinishedLine announces a background child's completion on the root
// transcript: ● Agent "scan the repo" finished · 2m 59s
func subagentFinishedLine(description, id, color, verb string, elapsed time.Duration) string {
	dot := toolDotStyle.Render("●")
	if verb != "finished" {
		dot = errorStyle.Render("●")
	}
	line := "  " + dot + " Agent \"" + styledAgentName(description, id, color) + "\" " + verb
	if elapsed > 0 {
		line += dimStyle.Render(" · " + formatAgentDuration(elapsed))
	}
	return line
}

// formatAgentDuration renders an elapsed run time the way the finished line
// shows it: 42s, 2m 59s, 1h 4m.
func formatAgentDuration(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

// animateRunningBlocks stamps the current spinner frame onto every still-running
// task block, returning the updated blocks, while the root transcript — where
// the blocks render — is the viewed session.
func (m *FSModel) animateRunningBlocks() []*subagentItem {
	if m.reduceMotion || m.activeID() != rootSessionID {
		return nil
	}
	var updated []*subagentItem
	for _, b := range m.subBlocks {
		if !b.done {
			b.spinnerFrame = m.spinner.View()
			updated = append(updated, b)
		}
	}
	return updated
}

// animateRunningRollup stamps the frame onto the run holding the call in flight.
// Only the tail run can hold one, and the tool blocks the run replaced carry
// their own spinner while they are still their own items.
func (m *FSModel) animateRunningRollup() *toolGroupItem {
	if m.reduceMotion {
		return nil
	}
	items := m.cur().items
	if len(items) == 0 {
		return nil
	}
	g, ok := items[len(items)-1].(*toolGroupItem)
	if !ok || !g.active() {
		return nil
	}
	g.spinnerFrame = m.spinner.View()
	return g
}

// blockSpinnerFrame is the frame stamped onto a running task block; reduce
// motion leaves it empty so the block falls back to its static dot.
func (m *FSModel) blockSpinnerFrame() string {
	if m.reduceMotion {
		return ""
	}
	return m.spinner.View()
}

// styledAgentName renders a child's display name in its agent color; the id
// stands in when the child was spawned without a description.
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

// applySubagentDelivered records on the root transcript the moment a child's
// report or interim message entered the main conversation.
func (m *FSModel) applySubagentDelivered(id, description, preview, report string, interim bool) {
	color := ""
	if s := m.sessionByID[id]; s != nil {
		color = s.color
	}
	m.appendToRoot(&noticeItem{text: subagentDeliveryLine(description, id, color, preview, interim), detail: strings.TrimSpace(report), style: plainStyle})
}

// subagentDeliveryLine marks a child's report entering the main conversation.
// A resume rebuilds it from the recorded notice, so both paths share it.
func subagentDeliveryLine(description, id, color, preview string, interim bool) string {
	name := styledAgentName(description, id, color)
	label := dimStyle.Render("  ↳ ") + name + dimStyle.Render(" reported back")
	if interim {
		label = dimStyle.Render("  ↳ message from ") + name
	}
	if preview != "" {
		label += dimStyle.Render(": " + sanitizeLabel(preview))
	}
	return label
}

// markSubagentsInterrupted reflects a cancellation onto running children so
// their rows stop spinning immediately: their subagent_end may lag (or never
// arrive) once contexts are cancelled. A root-turn interrupt passes
// includeBackground=false — background children run on detached contexts and
// keep going — while an explicit stop-all cancels those too, so their rows
// must read stopped as well.
func (m *FSModel) markSubagentsInterrupted(includeBackground bool) {
	for _, s := range m.sessions {
		if s.id != rootSessionID && s.taskRunning && (includeBackground || !s.background) {
			s.taskRunning = false
			s.activity = "interrupted"
			m.markSubagentBlockInterrupted(s)
		}
	}
}

// markSubagentBlockInterrupted stops one child's task block from spinning; the
// spinner animation only runs for blocks that are not done, so a stopped child
// whose block stays open would freeze mid-frame. A background child has no
// block, so the stop is recorded as its own transcript line instead.
func (m *FSModel) markSubagentBlockInterrupted(s *agentSession) {
	block := m.subBlocks[s.id]
	if block == nil {
		if s.background {
			var elapsed time.Duration
			if !s.started.IsZero() {
				elapsed = time.Since(s.started)
			}
			m.appendToRoot(&noticeItem{text: subagentFinishedLine(s.name, s.id, s.color, "interrupted", elapsed), style: plainStyle})
		}
		return
	}
	if block.done {
		return
	}
	block.done = true
	block.isError = true
	block.summary = "interrupted"
}

// populateSubagentRows registers root children revived by a session resume,
// which arrive without any start event. They start hidden because a resume
// restores no activity, failure or summary for their rows to show.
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
}

// unclaimedSubagentBlocks groups by description the task blocks a resumed
// transcript rebuilt from history, in transcript order. They carry no task id,
// so unclaimed a child that runs again appends a duplicate. Every occurrence is
// kept: two children can share a description.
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

// claimSubagentBlock takes the next block left for a description, so siblings
// sharing one do not all land on the same block.
func claimSubagentBlock(blocks map[string][]*subagentItem, description string) *subagentItem {
	queued := blocks[description]
	if len(queued) == 0 {
		return nil
	}
	blocks[description] = queued[1:]
	return queued[0]
}

// appendToRoot adds a transcript item to the root conversation, whether or not
// the root is the viewed session.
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

// session resolves a session id. An empty id means the active session (events
// constructed in tests or edge paths carry no tag and belong to the current view).
func (m *FSModel) session(id string) *agentSession {
	if id == "" {
		return m.sessions[m.active]
	}
	return m.sessionByID[id]
}

// isActive reports whether an event's session id targets the viewed session.
func (m *FSModel) isActive(id string) bool {
	return id == "" || id == m.activeID()
}

// saveActive stows the window-level state (modal state, composer draft) with
// the session being left; transcript and turn state already live on the
// session itself.
func (m *FSModel) saveActive() {
	s := m.sessions[m.active]
	s.state = m.state
	s.draft = m.textarea.Value()
}

// loadActive makes the entered session the viewed one. Children are rebuilt
// from their own ConversationHistory (their initial task runs outside the TUI
// event stream); the root's items are its own record (it has local-only items
// like notices).
func (m *FSModel) loadActive() {
	s := m.sessions[m.active]
	m.agent = s.agent
	// Reseed only when history changed outside the TUI stream (or on first
	// view): an unconditional reseed would erase local-only items like
	// permission-decision notices from an idle child's transcript.
	if (s.fromHistory && (s.dirty || len(s.items) == 0)) || s.historyStale {
		m.reseedFromHistory(s)
	} else {
		// Catch up on any resize that happened while this session was in the
		// background: resize reflows only the viewed transcript.
		m.reflowMarkdown()
	}
	m.state = s.state
	// Each session keeps its own composer draft, so a half-typed prompt stays
	// with the agent it was meant for (e.g. across a confirm auto-switch).
	if m.textarea.Value() != s.draft {
		m.textarea.SetValue(s.draft)
	}
	m.rebuild()
}

// switchSession makes the session at index target active.
func (m *FSModel) switchSession(target int) {
	if target < 0 || target >= len(m.sessions) || target == m.active {
		return
	}
	m.saveActive()
	m.active = target
	m.follow = true
	m.reseedPending = false // the switch-in reseed below supersedes any queued one
	m.loadActive()
	// The input is shown (and typeable, to queue) in every session state a
	// switch can land on; keep it focused so typing works after switching back.
	switch m.state {
	case stateReady, stateStreaming, stateToolExec:
		m.textarea.Focus()
	default:
		m.textarea.Blur()
	}
}

func (s *agentSession) addToolSnapshot(name, args string) {
	if !s.assistantOpen {
		s.items = append(s.items, &turnHeaderItem{model: s.agent.Model()})
		s.assistantOpen = true
	}
	t := &toolItem{name: name, args: args}
	s.items = appendToolBlock(s.items, t)
	s.lastTool = t
}
