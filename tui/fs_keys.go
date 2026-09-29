package tui

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/ai/chats"
	"github.com/parallelworks/core/internal/auth"
)

func (m FSModel) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if !key.Matches(msg, globalKeys.interrupt) {
		m.exitArmed = false
	}
	if !key.Matches(msg, globalKeys.escape) {
		m.clearArmed = false
	}
	m.copyNote = "" // a transient copy confirmation clears on the next keystroke

	if m.host.owner() != nil && !key.Matches(msg, globalKeys.interrupt) {
		return m.updateOwner(msg)
	}

	if m.searching {
		return m.handleSearchKey(msg)
	}

	if m.inAgentList {
		if !m.switcherFocusable() {
			// A state change opened a modal over the switcher, or the list emptied
			// under the caret; either way the list no longer owns these keys.
			m.leaveAgentList()
		} else if model, cmd, handled := m.handleAgentListKey(msg); handled {
			return model, cmd
		} else {
			m.leaveAgentList() // any other key leaves the list and is handled normally
		}
	}

	// Esc or ctrl+c cancels an in-flight MCP prompt fetch; the generation bump
	// makes the late result a no-op.
	if m.state == stateLoadingPrompt && key.Matches(msg, globalKeys.escape, globalKeys.interrupt) {
		m.mcpPromptGen++
		m.state = stateReady
		m.textarea.Focus()
		m.addNotice("  (mcp prompt cancelled)", dimStyle)
		m.rebuild()
		return m.drainQueue(nil)
	}

	if key.Matches(msg, globalKeys.interrupt) {
		if m.state == stateStreaming || m.state == stateToolExec {
			return m.interruptTurn()
		}
		if m.state == stateShellExec {
			return m.interruptShell()
		}
		// An open question or permission prompt belongs to a running turn too —
		// stop the turn, don't exit the whole session.
		if m.state == stateAskUser {
			return m.cancelAsk()
		}
		if m.state == stateConfirm {
			owner := m.confirm.session
			m.replyConfirm(ConfirmResult{Allowed: false})
			// Stop the OWNER of the prompt, not the viewed window. interruptTurn is
			// right only when the root's own turn is both the owner and on screen;
			// every other case — a child (viewed or background), or the root shown
			// over a child window — must stop the owner via stopSession, which also
			// reaches a child's initial task (StopSubagent) and never cancels the
			// wrong session.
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
			m.restoreTurnView()
			m.rebuild()
			return m.nextConfirm()
		}
		if m.state == statePlanApprove {
			// The plan prompt belongs to the root's turn; unblock it as unapproved
			// and stop that turn rather than exiting the session — or, when the
			// prompt was answered over a child's window, rather than stopping the
			// child, which interruptTurn would take for the turn to end.
			m.replyPlan(PlanDecision{})
			if m.activeID() == rootSessionID {
				return m.interruptTurn()
			}
			for i, s := range m.sessions {
				if s.id == rootSessionID {
					m.stopSession(i)
					break
				}
			}
			m.restoreTurnView()
			m.rebuild()
			return m.nextConfirm()
		}
		// A compaction runs with the composer live, so it is interrupted here
		// rather than ahead of the modal cases above, which own the key first.
		if m.cur().compaction != nil {
			m.cancelCompaction()
			return m.drainQueue(nil)
		}
		if m.state == stateReady {
			// The composer is hidden under a surface, so keep its draft and arm exit.
			if m.host.owner() == nil && strings.TrimSpace(m.textarea.Value()) != "" {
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
		// A switch (/clear or a picker resume) is mid lease-move on a background
		// goroutine; a single ctrl+c would quit and orphan the half-claimed lease,
		// so require the same double-press the ready state does.
		if m.state == stateSwitchingSession && !m.exitArmed {
			m.exitArmed = true
			m.exitArmGen++
			return m, disarmExitCmd(m.exitArmGen)
		}
		m.releaseTurn()
		m.quitting = true
		return m, tea.Quit
	}

	switch m.state {
	case stateSwitchingSession:
		// The switch owns the screen while it drains writers and moves the lease
		// off the update loop; any other key here would fall through to the
		// pickers below and move m.state, stranding the switch's result handler.
		return m, nil
	case stateConfirm:
		return m.handleConfirmKey(msg)
	case statePlanApprove:
		return m.handlePlanKey(msg)
	case stateModelSelect, stateAllocationSelect, stateSettings, stateSessionSelect:
		return m.handlePickerKey(msg)
	case stateEffortSelect:
		return m.handleEffortKey(msg)
	case stateAskUser:
		return m.handleAskKey(msg)
	}

	if m.paletteActive() {
		cmds := m.filteredCommands()
		if m.palettePicker.navKey(msg.String(), len(cmds), maxPaletteRows) {
			return m, nil
		}
		switch msg.String() {
		case "tab":
			if m.palettePicker.cursor < len(cmds) {
				m.insertPaletteSelection(cmds[m.palettePicker.cursor].Name, " ")
				m.palettePicker.cursor = 0
			}
			return m, nil
		case "enter":
			if m.palettePicker.cursor < len(cmds) {
				m.insertPaletteSelection(cmds[m.palettePicker.cursor].Name, "")
				m.palettePicker.cursor = 0
			}
		case "esc":
			// Close the palette and keep the draft; it reopens when the input
			// changes. Returning here also skips the composer-clear arming.
			m.paletteDismissedFor = m.textarea.Value()
			m.palettePicker.cursor = 0
			return m, nil
		}
	}

	if m.atPickerActive() && typeaheadKey(msg.String(), &m.atPicker, len(m.mentionMatches)+len(m.fileMatches), maxAtRows, func() {
		if m.insertAtSelection() {
			m.refreshCompletions()
		}
	}) {
		return m, nil
	}

	if m.emojiPickerActive() && typeaheadKey(msg.String(), &m.emojiPicker, len(m.emojiMatches), maxEmojiRows, m.insertEmojiSelection) {
		return m, nil
	}

	// Full-screen transcript controls, only in the interactive states.
	if m.state == stateReady || m.state == stateStreaming || m.state == stateToolExec || m.state == stateShellExec {
		if m.pageTranscript(msg.String()) {
			return m, nil
		}
		switch {
		case key.Matches(msg, globalKeys.follow):
			m.follow = !m.follow
			if m.follow {
				m.vp.GotoBottom()
			}
			return m, nil
		case key.Matches(msg, globalKeys.verbose):
			m.setVerbose(!m.verbose)
			m.rebuildAnchored()
			return m, nil
		case key.Matches(msg, globalKeys.todos):
			m.todosHidden = !m.todosHidden
			return m, nil
		case key.Matches(msg, globalKeys.search):
			m.searching = true
			m.searchQuery = ""
			m.searchMatches = nil
			m.searchIdx = 0
			return m, nil
		case key.Matches(msg, globalKeys.jumpBottom):
			// Only while scrolled up; at the tail the textarea keeps its
			// input-end binding.
			if m.scrolledUp() {
				m.follow = true
				m.vp.GotoBottom()
				return m, nil
			}
		case key.Matches(msg, globalKeys.jumpTop):
			// Mirror of ctrl+end: at the top the textarea keeps its
			// input-begin binding.
			if !m.vp.AtTop() {
				m.follow = false
				m.vp.GotoTop()
				return m, nil
			}
		}
	}

	switch {
	case key.Matches(msg, globalKeys.escape):
		if m.showShortcuts {
			m.showShortcuts = false
			return m, nil
		}
		if m.escStopsViewedChild() {
			m.stopSession(m.active)
			m.rebuild()
			return m, nil
		}
		switch m.state {
		case stateReady:
			// Interrupting the run wins over the composer, matching how esc
			// treats a streaming turn typed over.
			if m.cur().compaction != nil {
				m.cancelCompaction()
				return m.drainQueue(nil)
			}
			// First esc arms the clear and shows the hint; the second one clears.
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
			return m.interruptTurn()
		case stateShellExec:
			return m.interruptShell()
		}
		return m, nil

	case key.Matches(msg, globalKeys.quit):
		if m.state != stateReady {
			return m, nil
		}
		if m.textarea.Value() == "" {
			m.quitting = true
			return m, tea.Quit
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		m.refreshCompletions()
		return m, cmd

	case key.Matches(msg, globalKeys.clearScreen):
		return m, tea.ClearScreen

	case key.Matches(msg, globalKeys.paste):
		// Intercepts the textarea's text-paste binding to also handle images;
		// pasteImageCmd falls back to the text clipboard itself.
		switch m.state {
		case stateReady, stateStreaming, stateToolExec:
			return m, pasteImageCmd(m.ctx)
		}
		return m, nil

	case key.Matches(msg, globalKeys.cycleMode):
		// New mode applies to the next tool decision, not the in-flight tool.
		switch m.state {
		case stateReady, stateStreaming, stateToolExec:
			m.agent.CyclePermissionMode(m.ctx)
		}
		return m, nil

	case key.Matches(msg, globalKeys.shortcuts):
		// At an empty prompt ? opens the shortcuts grid; with text it's a literal
		// character, so fall through to the textarea.
		if m.state == stateReady && strings.TrimSpace(m.textarea.Value()) == "" {
			m.showShortcuts = !m.showShortcuts
			return m, nil
		}

	case msg.String() == "enter":
		text := strings.TrimSpace(m.textarea.Value())
		if text == "" {
			return m, nil
		}
		if target, body, ok := m.mentionedSession(text); ok {
			if body == "" {
				return m, nil
			}
			m.recordHistory(text)
			m.textarea.Reset()
			return m.sendToSubagent(target, body)
		}
		if !isAuthSlashCommand(text) {
			m.recordHistory(text)
		}
		m.textarea.Reset()
		// A viewed child sits in stateReady while its delegated task runs; its
		// turn owns the history, so the message waits for the turn to end
		// exactly like one typed during a streaming turn.
		if m.state == stateStreaming || m.state == stateToolExec || (m.state == stateReady && m.cur().turnInFlight()) {
			// /goal reaches the agent even mid-turn: it is how the user stops an
			// autonomous loop, and queuing it behind the turn that loop just
			// started is exactly what they are trying to avoid.
			if cmdName, cmdArgs, ok := SplitSlashInvocation(text); ok && cmdName == "goal" {
				return m.handleGoalCommand(cmdArgs)
			}
			// Read-only slash commands (e.g. /cost, /status) display information
			// without touching session state, so they run immediately during the
			// root's own turn. A viewed child's input still queues so it records
			// into that child once its delegated task finishes.
			if m.state != stateReady && strings.HasPrefix(text, "/") {
				parts := strings.SplitN(text[1:], " ", 2)
				cmdName := parts[0]
				if readOnlySlashCommands[cmdName] {
					cmdArgs := ""
					if len(parts) > 1 {
						cmdArgs = strings.TrimSpace(parts[1])
					}
					return m.runReadOnlyCommand(cmdName, cmdArgs)
				}
			}
			// Plain direction steers the turn in flight: it reaches the model at
			// its next boundary instead of a turn later, which is the whole point
			// of typing while the agent works. A state-changing slash command and
			// a `!` shell command still queue — a mid-turn /model switch applies
			// to the next turn, not the one in flight.
			if !strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "!") {
				return m.steerCurrent(text)
			}
			m.cur().queued = append(m.cur().queued, text)
			return m, nil
		}
		if m.state != stateReady {
			return m, nil
		}
		return m.submitMessage(text)
	}

	switch m.state {
	case stateReady:
		// Any key that edits or navigates the input dismisses the shortcuts grid.
		m.showShortcuts = false
		switch msg.String() {
		case "up":
			if m.historyPrev() {
				return m, nil
			}
		case "down":
			if m.historyNext() {
				return m, nil
			}
			if m.enterAgentList() {
				return m, nil
			}
		}
		m.palettePicker.resetTop()
		browsing := m.browsingHistory()
		before := ""
		if browsing {
			before = m.textarea.Value()
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		if browsing && m.textarea.Value() != before {
			m.historyIdx = len(m.inputHistory)
			m.historyDraft = ""
		}
		m.absorbDroppedImages()
		m.refreshCompletions()
		if nm, c := m.maybeStartAuthPromptFromInput(); c != nil {
			return nm, c
		}
		return m, cmd
	case stateStreaming, stateToolExec:
		// A running turn (e.g. main waiting on subagents) still recalls input
		// history so old prompts stay reachable while agents work. historyPrev/
		// historyNext self-gate on cursor position, so they run whether or not the
		// input already holds a recalled prompt — otherwise ↓ would jam after the
		// first ↑. Only queued-recall and entering the agent list need empty input.
		switch msg.String() {
		case "up":
			if m.recallQueuedToInput() {
				return m, nil
			}
			if m.historyPrev() {
				return m, nil
			}
		case "down":
			if m.historyNext() {
				return m, nil
			}
			if m.enterAgentList() {
				return m, nil
			}
		}
		browsing := m.browsingHistory()
		before := ""
		if browsing {
			before = m.textarea.Value()
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		if browsing && m.textarea.Value() != before {
			m.historyIdx = len(m.inputHistory)
			m.historyDraft = ""
		}
		m.absorbDroppedImages()
		return m, cmd
	}

	return m, nil
}

// updateOwner keys the footer's surface; closing the last one hands input back and runs the queue.
func (m FSModel) updateOwner(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	res, cmd := m.host.update(msg)
	m.pageTranscript(res.page)
	if m.host.owner() != nil {
		return m, cmd
	}
	m.textarea.Focus()
	return m.drainQueue([]tea.Cmd{cmd})
}

// recallQueuedToInput pops the viewed session's most recent queued message back
// into an empty composer, reporting whether it did. The up arrow is the only
// unqueue gesture: Esc leaves the queue alone, so an interrupt still sends
// what was queued.
func (m *FSModel) recallQueuedToInput() bool {
	s := m.cur()
	if strings.TrimSpace(m.textarea.Value()) != "" || len(s.queued) == 0 {
		return false
	}
	m.textarea.SetValue(s.queued[len(s.queued)-1])
	s.queued = s.queued[:len(s.queued)-1]
	return true
}

// escStopsViewedChild reports whether Esc stops the viewed subagent. Only the
// conversation states qualify — a `!` shell, a picker or a menu keeps its own
// Esc — and a typed draft keeps the two-press clear flow, which Esc resumes
// owning once the box is empty.
func (m FSModel) escStopsViewedChild() bool {
	if !m.viewedChildWorking() {
		return false
	}
	switch m.state {
	case stateStreaming, stateToolExec:
		return true
	case stateReady:
		return strings.TrimSpace(m.textarea.Value()) == ""
	}
	return false
}

// switcherFocusable reports whether the agent list may own ↑/↓/enter/x: only
// the states that draw the switcher, so a modal opening over it takes the keys
// back rather than sharing them with the list behind.
func (m FSModel) switcherFocusable() bool {
	switch m.state {
	case stateReady, stateStreaming, stateToolExec:
		return m.switcherVisible()
	}
	return false
}

// enterAgentList moves the cursor from the input into the agent list, on the active
// window's row. A typed draft is preserved so ↓ is never a dead key, and a multi-row
// draft lets ↓ move the cursor until the last visual row.
func (m *FSModel) enterAgentList() bool {
	if !m.switcherVisible() || !m.cursorOnLastRow() {
		return false
	}
	m.inAgentList = true
	m.switcherCursor = rowIndexOf(m.switcherRows(), m.active)
	m.switcherAnchor = m.sessions[m.active].id
	// The composer cursor follows the focus: hidden while the caret browses the
	// list, back when typing returns, so it is obvious where keys will land.
	m.textarea.Blur()
	return true
}

// handleAgentListKey drives navigation while the cursor is in the agent list.
// ↓ moves the caret down (bounded); ↑ moves up and, past the top row, returns to
// the input; Enter views the caret's agent and keeps the caret in the list, so
// arrows keep moving between agents; x/ctrl+x stop. It returns handled=false
// for any other key so typing leaves the list and is handled normally.
func (m FSModel) handleAgentListKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	rows := m.switcherRows()
	// Indexing rows below panics if the caret is stale, and relayout's clamp has
	// not seen a fold applied by this same keystroke yet.
	m.switcherCursor = min(max(m.switcherCursor, 0), len(rows)-1)
	switch msg.String() {
	case "down", "ctrl+n":
		if m.switcherCursor < len(rows)-1 {
			m.switcherCursor++
			m.setSwitcherAnchor(rows)
		}
		return m, nil, true
	case "up", "ctrl+p":
		if m.switcherCursor > 0 {
			m.switcherCursor--
			m.setSwitcherAnchor(rows)
		} else {
			m.leaveAgentList() // past the top row → back to the input
		}
		return m, nil, true
	case "enter":
		if rows[m.switcherCursor].session < 0 {
			m.idleRowsExpanded = true
			// The summary row the anchor names is gone now; re-take it from the
			// agent that unfolded into its place.
			m.setSwitcherAnchor(m.switcherRows())
			return m, nil, true
		}
		m.switchSession(rows[m.switcherCursor].session)
		if m.state != stateReady && m.state != stateStreaming && m.state != stateToolExec {
			m.leaveAgentList() // a modal in this window owns ↑/↓/enter now
		} else {
			m.textarea.Blur() // switchSession focuses; the caret is still in the list
		}
		return m, nil, true
	case "esc":
		// Only when there is something to refold, or esc silently does nothing
		// instead of returning to the composer.
		if m.idleRowsExpanded && m.foldable() {
			m.idleRowsExpanded = false // first esc refolds, second leaves the list
			return m, nil, true
		}
		m.leaveAgentList()
		return m, nil, true
	case "x":
		if rows[m.switcherCursor].session < 0 {
			return m, nil, true // nothing behind the summary row to stop
		}
		m.stopSession(rows[m.switcherCursor].session)
		if m.inAgentList {
			m.textarea.Blur() // stopSession focuses; the caret is still in the list
		}
		return m, nil, true
	case "ctrl+x":
		m.stopAllSessions(true)
		m.leaveAgentList()
		return m, nil, true
	}
	return m, nil, false
}

// leaveAgentList returns the cursor to the composer, refolding on the way out:
// an expansion is for browsing, not a mode carried back to the input.
func (m *FSModel) leaveAgentList() {
	m.inAgentList = false
	m.idleRowsExpanded = false
	m.switcherAnchor = ""
	m.textarea.Focus()
}

// stopSession stops the session at the given switcher index: its user-prompted
// turn (if any) and, for a child, its still-running initial task. A finished
// child has nothing to stop — x dismisses its row instead.
func (m *FSModel) stopSession(idx int) {
	if idx < 0 || idx >= len(m.sessions) {
		return
	}
	s := m.sessions[idx]
	s.abortCompaction()
	if s.id != rootSessionID && !s.taskRunning && s.events == nil && s.cancelTurn == nil {
		m.dismissSession(idx)
		return
	}
	m.denyQueuedConfirms(s.id)
	if s.cancelTurn != nil {
		s.cancelTurn()
		s.cancelTurn = nil
	}
	if s.id == rootSessionID {
		m.markSubagentsInterrupted(false)
		m.pendingAsk = nil // a question deferred behind a dialog belongs to this root turn
		m.pendingPlan = nil
		m.planRestarting = false
	} else {
		// The root agent owns every child, and the initial-task cancel is
		// separate from a user-prompted turn's, so stop it regardless.
		m.sessions[0].agent.StopSubagent(s.id)
		s.taskRunning = false
		s.activity = "interrupted"
		m.markSubagentBlockInterrupted(s)
	}
	// Finalize the stopped session's own streaming item, viewed or not: leaving
	// it open would splice its next turn's reply onto the interrupted message.
	m.finalizeStreamingFor(s)
	if idx == m.active {
		m.releaseTurn()
		m.cur().events = nil
		m.cur().turnStart = time.Time{}
		m.state = stateReady
		m.textarea.Focus()
	}
	// Nothing drains a stopped session's queue, so text queued behind the turn
	// would render under the composer forever and never send. An explicit stop
	// means the user is done with this session, so drop it.
	if len(s.queued) > 0 {
		s.queued = nil
		if idx == m.active {
			m.addNotice("  (stopped — discarded queued messages)", dimStyle)
		}
	}
	s.events = nil
	s.state = stateReady
	m.rebuild()
}

// dismissSession removes an idle child's switcher row so finished agents don't
// crowd the list forever. The child stays registered with the root — its
// transcript persists and task_id follow-ups still work — and a rerun
// (subagent_start for the same id) recreates the row.
func (m *FSModel) dismissSession(idx int) {
	s := m.sessions[idx]
	m.denyQueuedConfirms(s.id)
	if idx == m.active {
		m.switchSession(0)
	}
	delete(m.sessionByID, s.id)
	m.sessions = append(m.sessions[:idx:idx], m.sessions[idx+1:]...)
	if idx < m.active {
		m.active--
	}
	// Hand the caret to the session that took this one's place, by identity: a
	// fold dissolving on the way out re-inserts rows above it, so holding the
	// index instead would drop the caret on an agent that was never on screen.
	if len(m.sessions) > 1 {
		m.switcherAnchor = m.sessions[min(idx, len(m.sessions)-1)].id
	}
	if !m.switcherVisible() {
		m.leaveAgentList()
	}
	m.rebuild()
}

// stopAllSessions cancels every session's turn/task and clears the agent list.
// stopChildren also stops and marks the agent's subagents; the resume path
// passes false because ResumeSession has already settled the outgoing children
// and rehydrated the resumed session's own, which must not be torn down here.
func (m *FSModel) stopAllSessions(stopChildren bool) {
	m.denyQueuedConfirms("")
	// The root turn owning any deferred question or plan is being stopped.
	m.pendingAsk, m.pendingPlan = nil, nil
	m.releaseTurn()
	m.finalizeStreaming()
	m.cur().events = nil
	m.cur().turnStart = time.Time{}
	m.state = stateReady
	m.textarea.Focus()
	for _, s := range m.sessions {
		s.abortCompaction()
		if s.cancelTurn != nil {
			s.cancelTurn()
			s.cancelTurn = nil
		}
		// Finalize each session's own streaming item and drop its queue, viewed or
		// not — matching stopSession. Leaving a non-viewed session's streaming open
		// splices its next reply onto the interrupted message, and a stranded queue
		// auto-submits out of order later.
		m.finalizeStreamingFor(s)
		s.queued = nil
		s.events = nil
		s.state = stateReady
	}
	if stopChildren {
		m.sessions[0].agent.StopAllSubagents()
		m.markSubagentsInterrupted(true)
	}
	// Clear the agent list too: an explicit stop-all means the user is done
	// with these children. They stay registered — task_id follow-ups work and
	// a rerun brings its row back.
	for i := len(m.sessions) - 1; i > 0; i-- {
		m.dismissSession(i)
	}
}

func (m *FSModel) closeSearch() {
	m.searching = false
	m.searchQuery = ""
	m.searchMatches = nil
	m.searchIdx = 0
	m.applyOverlays()
}

func (m FSModel) handleSearchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.closeSearch()
		return m, nil
	case "enter", "down", "ctrl+n":
		if len(m.searchMatches) > 0 {
			m.searchIdx = (m.searchIdx + 1) % len(m.searchMatches)
			m.applyOverlays() // repaint so the reverse "current match" moves
			m.gotoSearchMatch()
		}
		return m, nil
	case "up", "ctrl+p":
		if len(m.searchMatches) > 0 {
			m.searchIdx = (m.searchIdx - 1 + len(m.searchMatches)) % len(m.searchMatches)
			m.applyOverlays()
			m.gotoSearchMatch()
		}
		return m, nil
	case "backspace":
		if m.searchQuery != "" {
			// Delete a whole rune, not a byte, so a multibyte query stays valid UTF-8.
			_, size := utf8.DecodeLastRuneInString(m.searchQuery)
			m.searchQuery = m.searchQuery[:len(m.searchQuery)-size]
			m.refreshSearch()
			m.applyOverlays()
			m.gotoSearchMatch()
		}
		return m, nil
	}
	// Key.Text carries the typed character(s) — non-empty only for actual input,
	// and correct for multibyte/non-ASCII. Fall back to a single-rune key code
	// for synthetic events that don't populate Text.
	typed := msg.Text
	if typed == "" {
		if s := msg.String(); utf8.RuneCountInString(s) == 1 {
			typed = s
		}
	}
	if typed != "" {
		m.searchQuery += typed
		m.refreshSearch()
		m.applyOverlays()
		m.gotoSearchMatch()
	}
	return m, nil
}

// refreshSearch scans the transcript once, collecting both the matching line
// indices (for jump navigation) and the per-line column ranges (for the
// highlight overlay) so the two never diverge and the lines are walked once.
func (m *FSModel) refreshSearch() {
	if !m.searching || m.searchQuery == "" {
		m.searchMatches = nil
		m.searchRanges = nil
		m.searchIdx = 0
		return
	}
	lq := strings.ToLower(m.searchQuery)
	matches := m.searchMatches[:0]
	ranges := make([][][2]int, len(m.plainLines))
	for i, ln := range m.plainLines {
		if r := matchRanges(ln, lq); len(r) > 0 {
			ranges[i] = r
			matches = append(matches, i)
		}
	}
	m.searchMatches = matches
	m.searchRanges = ranges
	if m.searchIdx >= len(m.searchMatches) {
		m.searchIdx = 0
	}
}

func (m *FSModel) gotoSearchMatch() {
	if len(m.searchMatches) == 0 {
		return
	}
	if m.searchIdx < 0 {
		m.searchIdx = 0
	}
	if m.searchIdx >= len(m.searchMatches) {
		m.searchIdx = len(m.searchMatches) - 1
	}
	m.follow = false
	m.vp.SetYOffset(m.searchMatches[m.searchIdx])
}

// pageTranscript scrolls the transcript half a screen on pgup/pgdn so the chat
// stays scrollable behind an overlay (arrows drive the overlay's own list). It
// reports whether the key was a page key.
func (m *FSModel) pageTranscript(key string) bool {
	switch key {
	case "pgup":
		m.vp.ScrollUp(max(m.vp.Height()/2, 1))
		m.follow = false
	case "pgdown":
		m.vp.ScrollDown(max(m.vp.Height()/2, 1))
		m.follow = m.vp.AtBottom()
	default:
		return false
	}
	return true
}

func (m FSModel) handleConfirmKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.pageTranscript(msg.String()) {
		return m, nil
	}
	switch msg.String() {
	case "up", "k":
		m.confirmPicker.moveUp()
		return m, nil
	case "down", "j":
		m.confirmPicker.moveDown()
		return m, nil
	case "pgup":
		m.vp.ScrollUp(max(m.vp.Height()/2, 1))
		m.follow = false
		return m, nil
	case "pgdown":
		m.vp.ScrollDown(max(m.vp.Height()/2, 1))
		m.follow = m.vp.AtBottom()
		return m, nil
	case "enter":
		if time.Since(m.confirm.shownAt) < confirmKeyGrace {
			return m, nil
		}
		return m.confirmSelection()
	case "esc":
		if time.Since(m.confirm.shownAt) < confirmKeyGrace {
			return m, nil
		}
		decision := m.confirmDecisionLabel("denied", "", "✗", dimStyle)
		m.replyConfirm(ConfirmResult{Allowed: false})
		m.restoreTurnView()
		m.addNotice(decision, plainStyle)
		m.rebuild()
		return m.nextConfirm()
	}
	return m, nil
}

// confirmKeyGrace ignores answer keys just after a permission dialog appears:
// dialogs swap in asynchronously, and a keystroke already in flight toward the
// composer must not become an approval (or denial).
var confirmKeyGrace = 350 * time.Millisecond

// confirmDecisionLabel spells out who decided what on a permission prompt: a
// styled verdict mark, the authenticated user, and the requesting agent (in
// its display color) in normal text, with the decided command on a connected
// dim line below, like a tool block's result. Pre-styled; render with
// plainStyle.
func (m *FSModel) confirmDecisionLabel(verdict, suffix, mark string, markStyle lipgloss.Style) string {
	who := m.agent.Username()
	if who == "" {
		who = "You"
	}
	label := "  " + markStyle.Render(mark) + " " + who + " " + verdict
	if m.confirm.agent != "" {
		color := ""
		if s := m.sessionByID[m.confirm.session]; s != nil {
			color = s.color
		}
		label += " for " + styledAgentName(m.confirm.agent, m.confirm.agent, color)
	}
	if suffix != "" {
		label += " " + suffix
	}
	// sanitizeLabel flattens newlines: a multi-line command would render its
	// later lines flush-left, outside the gutter this notice promises.
	command := "    " + toolGutterStyle.Render("⎿") + " " + dimStyle.Render(clip(sanitizeLabel(m.confirm.command), 70))
	return label + "\n" + command
}

// confirmSelection applies the permission option at the picker cursor, shared by
// the Enter key and a picker click.
func (m FSModel) confirmSelection() (tea.Model, tea.Cmd) {
	switch m.confirmRows()[m.confirmPicker.cursor] {
	case confirmAllow:
		decision := m.confirmDecisionLabel("approved", "", "✓", successStyle)
		m.replyConfirm(ConfirmResult{Allowed: true})
		m.restoreTurnView()
		m.addNotice(decision, plainStyle)
	case confirmAllowDir:
		decision := m.confirmDecisionLabel("approved", "(directory whitelisted for session)", "✓", successStyle)
		m.replyConfirm(ConfirmResult{Allowed: true, AllowDir: true})
		m.restoreTurnView()
		m.addNotice(decision, plainStyle)
	case confirmDeny:
		decision := m.confirmDecisionLabel("denied", "", "✗", dimStyle)
		m.replyConfirm(ConfirmResult{Allowed: false})
		m.restoreTurnView()
		m.addNotice(decision, plainStyle)
	case confirmFeedback:
		confirmCh, confirmDone := m.confirm.ch, m.confirm.done
		m.confirm = activeConfirm{}
		m.resetAsk()
		// The request is still unanswered until the feedback lands, so the
		// prompt keeps watching for a peer answering it first.
		m.askDone = confirmDone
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
		go func() {
			feedback := <-feedbackCh
			if confirmCh != nil {
				confirmCh <- ConfirmResult{Allowed: false, DenyMessage: feedback.Text}
			}
		}()
		m.addNotice("  Denied. Type feedback:", dimStyle)
		// The feedback prompt owns the footer now; queued confirms replay when
		// the feedback is submitted or abandoned.
		m.rebuild()
		return m, nil
	}
	m.rebuild()
	return m.nextConfirm()
}

func (m *FSModel) replyConfirm(r ConfirmResult) {
	if m.confirm.ch != nil {
		m.confirm.ch <- r
	}
	m.confirm = activeConfirm{}
}

// restoreTurnView returns the window to its live turn if one is running, else to
// the composer. Modal prompts can outlive any turn in the viewed window — an
// out-of-band subagent confirm has no event chain behind it, so restoring
// stateToolExec unconditionally would leave the spinner running forever.
func (m *FSModel) restoreTurnView() {
	// Re-focus in BOTH branches: a modal (a subagent confirm) can be answered
	// while the caret was in the agent switcher, which blurred the composer.
	// Restoring stateToolExec without focusing would silently swallow every
	// keystroke (a blurred textarea drops them) for the rest of the turn.
	m.textarea.Focus()
	if m.cur().events != nil {
		m.state = stateToolExec
		return
	}
	m.state = stateReady
}

func (m FSModel) handleAskKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.pageTranscript(msg.String()) {
		return m, nil
	}

	if m.askOther {
		switch ev, answer := applyAskOtherKey(msg.String(), m.textarea.Value(), len(m.askOptions) > 0, m.askChat); ev {
		case askSubmit:
			m.submitAsk(answer)
			m.rebuild()
			return m.nextConfirm()
		case askBack:
			m.askOther = false
			m.askChat = false
			m.textarea.Blur()
			return m, nil
		case askCancel:
			return m.cancelAsk()
		case askNone:
			return m, nil
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		return m, cmd
	}

	switch ev, answer := applyAskListKey(msg.String(), m.askOptions, m.askMultiSelect, &m.askPicker.cursor, m.askSelected); ev {
	case askSubmit:
		m.submitAsk(answer)
		m.rebuild()
		return m.nextConfirm()
	case askFreeText:
		m.askOther = true
		m.askChat = answer.Chat
		m.openAskInput(answer.Chat)
	case askCancel:
		return m.cancelAsk()
	}
	return m, nil
}

// confirmAskSelection acts on the option at the ask picker cursor, shared by the
// Enter key path and a picker click.
func (m FSModel) confirmAskSelection() (tea.Model, tea.Cmd) {
	switch ev, answer := applyAskListKey("enter", m.askOptions, m.askMultiSelect, &m.askPicker.cursor, m.askSelected); ev {
	case askSubmit:
		m.submitAsk(answer)
		m.rebuild()
		return m.nextConfirm()
	case askFreeText:
		m.askOther = true
		m.askChat = answer.Chat
		m.openAskInput(answer.Chat)
	}
	return m, nil
}

// cancelAsk abandons the question by interrupting the whole turn (Claude Code
// parity) — answering "dismissed" invites the model to immediately re-ask. Esc
// on the deny-feedback prompt keeps the plain denial instead: the permission
// decision was already made, only its explanation is being abandoned.
func (m FSModel) cancelAsk() (tea.Model, tea.Cmd) {
	if m.askFeedback {
		m.submitAsk(AskAnswer{})
		m.rebuild()
		return m.nextConfirm()
	}
	if m.askOther {
		// Discard the partial answer; a draft typed before the question appeared
		// only exists in list mode, where the box is untouched.
		m.textarea.Reset()
	}
	owner := m.askSession
	m.resetAsk()
	if owner == "" || owner == m.activeID() {
		return m.interruptTurn()
	}
	// The question belongs to another session (the root, shown over a child
	// window): interrupt THAT turn so its parked ask callback unblocks via its
	// context — interrupting the viewed window would cancel the wrong agent
	// and leave the asker wedged forever.
	for i, s := range m.sessions {
		if s.id == owner {
			m.stopSession(i)
			break
		}
	}
	m.restoreTurnView()
	m.rebuild()
	return m.nextConfirm()
}

func (m *FSModel) submitAsk(answer AskAnswer) {
	if m.askResponseCh != nil {
		m.askResponseCh <- answer
		m.askResponseCh = nil
	}
	feedback := m.askFeedback
	question := m.askQuestion
	// The Q&A record belongs to the session that asked (the root can ask over
	// a child's window); a child's transcript is reseeded from its own history
	// and would both show a question its agent never asked and lose it.
	owner := m.session(m.askSession)
	if owner == nil {
		owner = m.cur()
	}
	m.textarea.Reset()
	m.resetAsk()
	m.restoreTurnView()
	// Feedback and free-text "discuss" replies read as ordinary user turns; only a
	// direct answer to a structured question gets the question→answer block.
	if feedback || answer.Chat {
		echo := answer.Text
		if echo == "" {
			echo = "(dismissed)"
		}
		owner.items = append(owner.items, &userItem{text: echo, who: m.agent.Username()})
		owner.assistantOpen = false
		return
	}
	owner.items = append(owner.items, &askAnswerItem{question: question, answer: answer.Text})
}

func (m *FSModel) resetAsk() {
	m.askResponseCh = nil
	m.askDone = nil
	m.askSession = ""
	m.askOptions = nil
	m.askSelected = nil
	m.askPicker = picker{}
	m.askOther = false
	m.askChat = false
	m.askFeedback = false
	m.textarea.Placeholder = defaultPlaceholder
}

// pickerBinding supplies the per-picker semantics that handlePickerKey layers on
// the shared navigation engine. Zero-valued fields opt out of the corresponding
// behavior (no zone cycling, no controls, no extra keys, no sub-mode takeover).
type pickerBinding struct {
	p          *picker
	budget     int // visible-row budget for focus movement / followCursor
	pageBudget int // cursor step for pgup/pgdn; defaults to budget when zero

	cyclesZones   bool // Tab/Shift+Tab traverse zones; ctrl+p/ctrl+n alias ↑/↓
	enterConfirms bool // Enter confirms from any zone, rather than leaving the search box

	refilter     func() // re-derive the filtered list after the search text changed
	cycleControl func() // ←/→ on a focused control
	activate     func() (tea.Model, tea.Cmd)
	dismiss      func() (tea.Model, tea.Cmd)
	extraKey     func(key string) (tea.Model, tea.Cmd, bool)
	takeover     func(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool)
}

// pickerBinding returns the open footer list picker's binding, or ok=false when
// none is open. The closures capture the model pointer so they act on the state
// as it stands when the key resolves, mirroring overlayPickerBinding.
func (m *FSModel) pickerBinding() (pickerBinding, bool) {
	switch m.state {
	case stateModelSelect:
		return pickerBinding{
			p:        &m.modelPicker,
			budget:   m.fsPickerRows(),
			refilter: func() { m.filterModels() },
			activate: func() (tea.Model, tea.Cmd) { return m.confirmModelSelectionFS() },
			dismiss:  func() (tea.Model, tea.Cmd) { return m.dismissModelPicker() },
			extraKey: func(key string) (tea.Model, tea.Cmd, bool) {
				if key == "ctrl+r" {
					md, cmd := m.openModelPicker(true)
					return md, cmd, true
				}
				return nil, nil, false
			},
		}, true
	case stateAllocationSelect:
		return pickerBinding{
			p:        &m.allocationPicker,
			budget:   m.fsPickerRows(),
			refilter: func() { m.filterAllocations() },
			activate: func() (tea.Model, tea.Cmd) { return m.confirmAllocationSelection() },
			dismiss:  func() (tea.Model, tea.Cmd) { return m.dismissAllocationPicker() },
		}, true
	case stateSettings:
		m.layoutSettingsRows(m.filteredSettings(), m.width)
		return pickerBinding{
			p:        &m.settingsPicker,
			budget:   settingsMaxRows(m.height),
			refilter: func() { m.refreshSettingsRows(m.width) },
			activate: func() (tea.Model, tea.Cmd) { return m.activateSettingsRow(m.filteredSettings()) },
			dismiss:  func() (tea.Model, tea.Cmd) { return m.dismissSettings() },
			takeover: func(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
				if m.settingsEditRow != 0 {
					md, cmd := m.handleSettingsEditKey(msg)
					return md, cmd, true
				}
				return nil, nil, false
			},
		}, true
	case stateSessionSelect:
		budget := m.sessionPicker.rowBudget(m.height)
		return pickerBinding{
			p:             &m.sessionPicker.picker,
			budget:        budget,
			pageBudget:    m.fsPickerRows(),
			cyclesZones:   true,
			enterConfirms: true,
			refilter:      func() { m.sessionPicker.recompute() },
			cycleControl:  func() { m.sessionPicker.changeOption() },
			activate: func() (tea.Model, tea.Cmd) {
				sel, ok := m.sessionPicker.selected()
				if !ok {
					return m.leaveSessionPicker()
				}
				return m.resumeSelected(sel)
			},
			dismiss: func() (tea.Model, tea.Cmd) { return m.leaveSessionPicker() },
			extraKey: func(key string) (tea.Model, tea.Cmd, bool) {
				switch key {
				case "ctrl+o":
					m.sessionPicker.toggleDensity()
					m.sessionPicker.followCursor(budget)
					return *m, nil, true
				case "ctrl+g":
					m.sessionPicker.expanded = !m.sessionPicker.expanded
					m.sessionPicker.followCursor(budget)
					return *m, nil, true
				case "ctrl+t":
					md, cmd := m.openSessionPreview()
					return md, cmd, true
				case "f2":
					m.sessionPicker.beginRename()
					return *m, nil, true
				}
				return nil, nil, false
			},
			takeover: func(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
				if m.sessionPicker.previewing {
					md, cmd := m.handleSessionPreviewKey(msg)
					return md, cmd, true
				}
				// The inline rename editor owns typing while it is open.
				if m.sessionPicker.renaming {
					md, cmd := m.handleSessionRenameKey(msg)
					return md, cmd, true
				}
				return nil, nil, false
			},
		}, true
	}
	return pickerBinding{}, false
}

// handlePickerKey is the single key handler for the footer list pickers (model,
// allocation, settings, session): the base engine owns zone navigation and the
// filter text, and the binding supplies each picker's confirm/dismiss/control/
// extra-key semantics and any sub-mode takeover.
func (m FSModel) handlePickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.state == stateSessionSelect && m.sessionPicker == nil {
		return m.leaveSessionPicker()
	}
	b, ok := (&m).pickerBinding()
	if !ok {
		return m, nil
	}
	if b.takeover != nil {
		if md, cmd, handled := b.takeover(msg); handled {
			return md, cmd
		}
	}
	key := msg.String()
	pageBudget := b.pageBudget
	if pageBudget == 0 {
		pageBudget = b.budget
	}
	if b.p.page(key, pageBudget) {
		b.p.focus = b.p.listZone()
		return m, nil
	}
	if b.extraKey != nil {
		if md, cmd, handled := b.extraKey(key); handled {
			return md, cmd
		}
	}
	switch key {
	case "esc":
		if b.p.query() != "" {
			b.p.setQuery("")
			b.refilter()
			return m, nil
		}
		return b.dismiss()
	case "up":
		b.p.focusUp(b.budget)
		return m, nil
	case "down":
		b.p.focusDown(b.budget)
		return m, nil
	case "ctrl+p":
		if b.cyclesZones {
			b.p.focusUp(b.budget)
			return m, nil
		}
	case "ctrl+n":
		if b.cyclesZones {
			b.p.focusDown(b.budget)
			return m, nil
		}
	case "tab":
		if b.cyclesZones {
			b.p.cycleFocus(false)
			return m, nil
		}
	case "shift+tab":
		if b.cyclesZones {
			b.p.cycleFocus(true)
			return m, nil
		}
	case "left", "right":
		if b.cycleControl != nil && b.p.controlIndex() >= 0 {
			b.cycleControl()
			return m, nil
		}
	case "enter":
		if b.p.onSearch() && !b.enterConfirms {
			b.p.focusDown(b.budget)
			return m, nil
		}
		return b.activate()
	}
	// The search box owns text editing: full readline motion when it is focused,
	// and type/backspace anywhere else so typing filters without leaving the list.
	if b.p.onSearch() || isSearchEditKey(msg) {
		if b.p.editSearch(msg) {
			b.refilter()
		}
	}
	return m, nil
}

// isSearchEditKey reports whether a key edits the search box while another zone
// is focused — a printable rune or backspace, keeping type-anywhere-to-filter.
func isSearchEditKey(msg tea.KeyPressMsg) bool {
	return typedRune(msg) != "" || msg.String() == "backspace"
}

// dismissModelPicker closes the model picker without selecting, returning to the
// settings menu when it was opened from there, else to the prompt.
func (m FSModel) dismissModelPicker() (tea.Model, tea.Cmd) {
	m.modelList = nil
	m.modelListAll = nil
	m.modelPicker = picker{}
	// A dismissed subagent-model pick must not retarget the next /model.
	m.pickerForSubagent = false
	if m.pickerReturn == stateSettings {
		m.enterSettings()
		return m, nil
	}
	m.state = stateReady
	m.textarea.Focus()
	return m.drainQueue(nil)
}

// confirmModelSelectionFS applies the model at the picker cursor and advances,
// shared by the Enter key and a picker click so both select and confirm identically.
func (m FSModel) confirmModelSelectionFS() (tea.Model, tea.Cmd) {
	if m.modelPicker.cursor < 0 || m.modelPicker.cursor >= len(m.modelList) {
		return m, nil
	}
	selected := m.modelList[m.modelPicker.cursor]
	if selected.ToolCallingMode == "none" && !m.agent.ToolsEffectivelyDisabled() {
		m.addNotice("This model does not support tools. Relaunch "+auth.ProgramName()+" with --no-tools to use it in chat-only mode, or use /model to pick a different model.", errorStyle)
		m.rebuild()
		return m, nil
	}
	if m.pickerForSubagent {
		// The subagent default never touches the session's own model, and an
		// org model here needs no allocation prompt — children inherit it.
		m.pickerForSubagent = false
		m.agent.SetSubagentModel(selected.ID)
		m.modelList = nil
		m.modelListAll = nil
		m.modelPicker = picker{}
		m.addNotice("Subagent model: "+selected.ID, dimStyle)
		m.enterSettings()
		m.rebuild()
		return m, nil
	}
	m.agent.SetModel(selected.ID)
	m.agent.SaveModelPreference(selected.ID)
	m.modelList = nil
	m.modelListAll = nil
	m.modelPicker = picker{}
	m.addNotice("Model: "+selected.ID, dimStyle)
	if chats.IsOrgModel(selected.ID) && m.agent.Allocation() == "" {
		m.state = stateLoadingAllocations
		m.rebuild()
		return m, tea.Batch(m.spinner.Tick, fetchAllocationsCmd(m.ctx, m.client))
	}
	if m.pickerReturn == stateSettings {
		m.enterSettings()
		m.rebuild()
		return m, nil
	}
	m.state = stateReady
	m.textarea.Focus()
	m.rebuild()
	return m.drainQueue(nil)
}

// handleSettingsEditKey drives the numeric type-in box that replaces the settings
// list while a number row is being edited.
func (m FSModel) handleSettingsEditKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "enter":
		m.applySettingsEdit()
		m.refreshSettingsRows(m.width)
		return m, nil
	case "esc":
		m.settingsEditRow = 0
		m.settingsEdit.SetValue("")
		return m, nil
	}
	// Digit-only: swallow non-digit runes; forward digits and editing keys.
	if t := typedRune(msg); t != "" && (len(t) != 1 || t < "0" || t > "9") {
		return m, nil
	}
	m.settingsEdit, _ = m.settingsEdit.Update(normalizeRuneKey(msg))
	return m, nil
}

func (m FSModel) dismissSettings() (tea.Model, tea.Cmd) {
	m.state = stateReady
	m.textarea.Focus()
	return m.drainQueue(nil)
}

// activateSettingsRow applies the row under the cursor, opening a picker when the
// row is a launcher.
func (m FSModel) activateSettingsRow(rows []settingRow) (tea.Model, tea.Cmd) {
	if len(rows) == 0 || m.settingsPicker.cursor >= len(rows) {
		return m, nil
	}
	switch m.settingsActivate(m.ctx, rows[m.settingsPicker.cursor]) {
	case settingsOpenModel, settingsOpenSubagentModel:
		return m.openModelPicker(false)
	case settingsOpenAllocation:
		return m.openAllocationPicker()
	case settingsSyncFollow:
		m.follow = m.agent.AutoScrollEnabled()
		if m.follow {
			m.vp.GotoBottom()
		}
	case settingsSyncMouse:
		m.mouseClicks = m.agent.MouseClicksEnabled()
	}
	// Toggling attribution rebuilds the system prompt, which shells out to git.
	return m, clearStrayWrites()
}

// enterSettings opens the settings menu with a fresh, unfiltered view.
func (m *FSModel) enterSettings() {
	m.pickerReturn = stateReady
	m.settingsPicker = newPickerWithSearch(0)
	m.refreshSettingsRows(m.width)
	m.state = stateSettings
	m.textarea.Blur()
}

// enterEffort opens the /effort slider with the current model's stops and the
// cursor on the current level.
func (m *FSModel) enterEffort() {
	m.effortLevels = effortLevelsFor(m.agent.Effort(), m.agent.SupportedEfforts())
	m.effortCursor = effortIndex(m.agent.Effort(), m.effortLevels)
	m.state = stateEffortSelect
	m.textarea.Blur()
}

// handleEffortKey drives the /effort slider: ←/→ move, enter applies and
// persists, esc closes without changing anything.
func (m FSModel) handleEffortKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.state = stateReady
		m.textarea.Focus()
		return m.drainQueue(nil)
	case "left":
		if m.effortCursor > 0 {
			m.effortCursor--
		}
		return m, m.armEffortWave()
	case "right":
		if m.effortCursor < len(m.effortLevels)-1 {
			m.effortCursor++
		}
		return m, m.armEffortWave()
	case "enter":
		level := m.effortLevels[m.effortCursor]
		m.agent.SetEffort(level.Value)
		m.agent.SaveEffortPreference(level.Value)
		m.state = stateReady
		m.textarea.Focus()
		m.addNotice("Effort set to "+level.Label, dimStyle)
		m.follow = true
		m.rebuild()
		return m.drainQueue(nil)
	}
	return m, nil
}

// openModelPicker blurs the input and shows the model list. A cached list (from a
// prior fetch this session) is reused to avoid a refetch; pass force to bypass.
func (m FSModel) openModelPicker(force bool) (tea.Model, tea.Cmd) {
	m.textarea.Blur()
	if !force && m.modelsCache != nil {
		m.modelListAll = sortModelsByProvider(m.modelsCache)
		m.modelPicker = newPickerWithSearch(0)
		m.filterModels()
		m.state = stateModelSelect
		return m, nil
	}
	m.state = stateLoadingModels
	return m, tea.Batch(m.spinner.Tick, fetchModelsCmd(m.ctx, m.client))
}

// openAllocationPicker blurs the input and fetches the allocation list.
func (m FSModel) openAllocationPicker() (tea.Model, tea.Cmd) {
	m.textarea.Blur()
	m.state = stateLoadingAllocations
	return m, tea.Batch(m.spinner.Tick, fetchAllocationsCmd(m.ctx, m.client))
}

// handleAuthCommand applies /auth through the shared secure prompt. Inline
// credentials are ignored so secrets never enter chat history or command recall.
func (m FSModel) handleAuthCommand(args string) (tea.Model, tea.Cmd) {
	if strings.TrimSpace(args) != "" {
		m.addNotice("Inline credentials are not supported; opening secure authentication prompt.", dimStyle)
	}
	m.follow = true
	m.rebuild()
	return m, authPromptCmd(m.ctx, m.agent)
}

// maybeStartAuthPromptFromInput routes a typed or pasted "/auth " into the
// secure terminal prompt before any secret can be submitted or recorded.
func (m FSModel) maybeStartAuthPromptFromInput() (tea.Model, tea.Cmd) {
	v := m.textarea.Value()
	if len(v) < 6 || v[:6] != "/auth " {
		return m, nil
	}
	m.textarea.Reset()
	m.textarea.Blur()
	if strings.TrimSpace(v[6:]) != "" {
		m.addNotice("Inline credentials are not supported; opening secure authentication prompt.", dimStyle)
	}
	m.follow = true
	m.rebuild()
	return m, authPromptCmd(m.ctx, m.agent)
}

func isAuthSlashCommand(text string) bool {
	text = strings.TrimSpace(text)
	return text == "/auth" || strings.HasPrefix(text, "/auth ")
}

// dismissAllocationPicker closes the allocation picker without selecting. A
// deferred prompt that triggered the picker is handed back to the input rather
// than dropped, since its echo is already in the transcript.
func (m FSModel) dismissAllocationPicker() (tea.Model, tea.Cmd) {
	m.allocationList = nil
	m.allocationListAll = nil
	if m.pendingPrompt.text != "" {
		m.textarea.SetValue(m.pendingPrompt.text)
		m.restoreImages(m.pendingImages)
	}
	m.pendingPrompt = promptSpec{}
	m.pendingImages = nil
	if m.pickerReturn == stateSettings {
		m.enterSettings()
		return m, nil
	}
	m.state = stateReady
	m.textarea.Focus()
	return m.drainQueue(nil)
}

// confirmAllocationSelection applies the allocation at the picker cursor, shared
// by the Enter key and a picker click.
func (m FSModel) confirmAllocationSelection() (tea.Model, tea.Cmd) {
	if m.allocationPicker.cursor < 0 || m.allocationPicker.cursor >= len(m.allocationList) {
		return m, nil
	}
	selected := m.allocationList[m.allocationPicker.cursor]
	m.agent.SetAllocation(selected.Name)
	m.agent.SaveAllocationPreference(selected.Name)
	m.allocationList = nil
	m.allocationListAll = nil
	m.addNotice("Allocation: "+selected.Name, dimStyle)

	if m.pendingPrompt.text != "" {
		prompt := m.pendingPrompt
		images := m.pendingImages
		m.pendingPrompt = promptSpec{}
		m.pendingImages = nil
		m.textarea.Blur()
		m.state = stateStreaming
		turnCtx, cancel := context.WithCancel(m.ctx)
		s := m.cur()
		s.cancelTurn = cancel
		s.taskRunning = false
		m.rebuild()
		return m, tea.Batch(m.spinner.Tick, runAgentTurn(m.agent, turnCtx, prompt, images, s.id))
	}

	if m.pickerReturn == stateSettings {
		m.enterSettings()
		m.rebuild()
		return m, nil
	}
	m.state = stateReady
	m.textarea.Focus()
	m.rebuild()
	return m.drainQueue(nil)
}

// handleSessionRenameKey drives the inline rename editor: enter commits, esc
// cancels, and every other key edits the name through the text field.
func (m FSModel) handleSessionRenameKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	p := m.sessionPicker
	switch msg.String() {
	case "enter":
		return m.commitRename()
	case "esc":
		p.cancelRename()
		return m, nil
	}
	p.editRename(msg)
	return m, nil
}

// commitRename persists the edited label and reflects it in the list in place,
// keeping the cursor on the renamed row. An empty name cancels instead of
// committing: clearing a label would also drop a header-only named session out
// of the picker. A failed write surfaces a notice and closes the editor.
func (m FSModel) commitRename() (tea.Model, tea.Cmd) {
	p := m.sessionPicker
	id := p.renameID
	name := strings.TrimSpace(p.renameInput.Value())
	p.cancelRename()
	if id == "" || name == "" {
		return m, nil
	}
	if err := m.agent.RenameSavedSession(id, name); err != nil {
		// Shown in the picker itself: a transcript notice renders behind it and
		// the refusal would read as a silent no-op until the picker closes.
		p.notice = "Rename failed: " + err.Error()
		m.addNotice("Failed to rename session: "+err.Error(), errorStyle)
		m.rebuild()
		return m, nil
	}
	p.applyRename(id, name)
	return m, nil
}

// resumeSelected loads the chosen session into the root agent and redraws the
// transcript. The outgoing conversation's turn is interrupted first so the
// background ResumeSession's WaitForTurn returns promptly; its view, draft, and
// children survive until the destructive reset runs in the success handler once
// the claim holds — see resumeSessionResultMsg.
func (m FSModel) resumeSelected(sel SessionInfo) (tea.Model, tea.Cmd) {
	m.sessionPicker = nil
	// Saved sessions belong to the root agent, so the resume routes there even
	// when a child is the viewed session — a child adopting one would append its
	// transcript to that file. The reset that makes root active runs only on
	// success (resumeSessionResultMsg), so it is chosen explicitly here.
	root := m.sessions[0].agent
	// The cheap early check catches the common refusal (a session live in
	// another process) without moving any state; the claim inside ResumeSession
	// is what actually decides. The picker can open while the root streams —
	// viewing a child leaves m.state ready — so the outgoing turn is cancelled
	// below to bound the switch's wait by its unwind, not the whole turn.
	if err := root.CanResumeSession(sel.Id); err != nil {
		m.addNotice("Failed to resume session: "+err.Error(), errorStyle)
		m.rebuild()
		// leaveSessionPicker restores the composer (state and focus); returning
		// with the picker nil but the state still stateSessionSelect would blank
		// the footer until the next keypress, which it would then swallow.
		model, cmd := m.leaveSessionPicker()
		return model, tea.Batch(clearStrayWrites(), cmd)
	}
	prevMode := root.PermissionModeString()
	m.cancelOutgoingTurns()
	m.textarea.Blur()
	m.state = stateSwitchingSession
	return m, tea.Batch(m.spinner.Tick, runResumeSessionCmd(m.ctx, root, sel, prevMode))
}

// leaveSessionPicker returns to the ready prompt after the resume picker is
// dismissed without resuming. If no model was ever chosen (pw code --resume with
// no saved model), fetch models now — the initial model fetch is skipped while
// the picker is up, so otherwise the user would be stranded with no model.
func (m FSModel) leaveSessionPicker() (tea.Model, tea.Cmd) {
	if m.agent.Model() == "" {
		m.textarea.Blur()
		m.state = stateLoadingModels
		return m, tea.Batch(m.spinner.Tick, fetchModelsCmd(m.ctx, m.client))
	}
	m.state = stateReady
	m.textarea.Focus()
	return m.drainQueue(nil)
}

// openSessionPreview enters the read-only preview of the highlighted session.
func (m FSModel) openSessionPreview() (tea.Model, tea.Cmd) {
	p := m.sessionPicker
	sel, ok := p.selected()
	if !ok {
		return m, nil
	}
	items, err := m.sessions[0].agent.SessionHistory(sel.Id)
	p.previewItems = items
	p.previewErr = err != nil
	p.previewBanner = m.banner
	p.previewModel = sel.Model
	if p.previewModel == "" {
		// A resume keeps the current model when the session stored none; match it.
		p.previewModel = m.sessions[0].agent.Model()
	}
	p.previewLines = nil
	p.previewWidth = 0
	p.previewTitle = sel.Title()
	p.previewScroll = 0
	p.previewAtBottom = true
	p.previewExpanded = false
	p.previewing = true
	return m, nil
}

// handleSessionPreviewKey handles scroll, back, and resume while the preview is open.
func (m FSModel) handleSessionPreviewKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	p := m.sessionPicker
	budget := p.previewRowBudget(m.height)
	switch msg.String() {
	case "ctrl+t", "esc":
		p.previewing = false
	case "up", "ctrl+p":
		p.previewScroll--
	case "down", "ctrl+n":
		p.previewScroll++
	case "pgup":
		p.previewScroll -= max(budget/2, 1)
	case "pgdown":
		p.previewScroll += max(budget/2, 1)
	case "home", "ctrl+home":
		p.previewScroll = 0
	case "end", "ctrl+end":
		p.previewScroll = len(p.previewLines)
	case "ctrl+o":
		p.previewExpanded = !p.previewExpanded
		p.previewWidth = 0
	case "enter":
		if sel, ok := p.selected(); ok {
			return m.resumeSelected(sel)
		}
		p.previewing = false
		return m, nil
	}
	p.clampPreviewScroll(budget)
	return m, nil
}

func (m FSModel) paletteActive() bool {
	return m.state == stateReady && m.paletteTyping()
}

func (m FSModel) atPickerActive() bool {
	return m.state == stateReady && m.atPickerTyping()
}

func (m FSModel) emojiPickerActive() bool {
	return m.state == stateReady && m.emojiPickerTyping()
}

// typeaheadKey routes a key to an open type-ahead list — the @ file picker or
// the : emoji picker, whose keys are identical — moving the cursor or committing
// the highlighted row, and reports whether it consumed the key.
func typeaheadKey(key string, p *picker, count, maxRows int, insert func()) bool {
	if p.navKey(key, count, maxRows) {
		return true
	}
	if key == "tab" || key == "enter" {
		insert()
		return true
	}
	return false
}
