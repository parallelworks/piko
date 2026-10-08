package tui

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

func (m FSModel) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if !key.Matches(msg, globalKeys.interrupt) {
		m.exitArmed = false
	}
	if !key.Matches(msg, globalKeys.escape) {
		m.clearArmed = false
		m.rewindArmed = false
	}
	m.copyNote = "" // a transient copy confirmation clears on the next keystroke

	if m.host.owner() != nil {
		if !key.Matches(msg, globalKeys.interrupt) {
			return m.updateOwner(msg)
		}
		if res, cmd, ok := m.host.interrupt(); ok {
			return m.applySurfaceResult(res, cmd)
		}
	}

	if m.searching {
		return m.handleSearchKey(msg)
	}

	if m.composerActive() && key.Matches(msg, m.openAgents) {
		return m.openAgentCenter()
	}

	if m.inAgentList {
		if !m.switcherFocusable() {
			// A modal opened over the switcher, or the list emptied under the caret.
			m.leaveAgentList()
		} else if model, cmd, handled := m.handleAgentListKey(msg); handled {
			return model, cmd
		} else {
			m.leaveAgentList() // any other key leaves the list and is handled normally
		}
	}

	if key.Matches(msg, globalKeys.interrupt) {
		if m.footerFree() && m.cur().phase() == phaseTurn {
			return m.interruptTurn()
		}
		if m.footerFree() && m.cur().phase() == phaseShell {
			return m.interruptShell()
		}
		// A question or permission prompt belongs to a running turn: stop it, not the session.
		if m.state == stateAskUser {
			return m.cancelAsk()
		}
		if m.state == stateConfirm {
			owner := m.confirm.session
			m.replyConfirm(ConfirmResult{Allowed: false})
			// Stop the prompt's owner, not the viewed window: interruptTurn fits only the root
			// owning it on screen, and stopSession also reaches a child's initial task.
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
			// The plan prompt belongs to the root's turn: stop that turn, not the session,
			// and not the child whose window it was answered over.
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
		// After the modal cases, which own the key first: a compaction runs with the composer live.
		if m.cur().compaction != nil {
			m.cancelCompaction()
			return m.drainQueue(nil)
		}
		if m.footerFree() && m.cur().phase() == phaseIdle {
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
		m.cur().endTurn()
		m.quitting = true
		return m, tea.Quit
	}

	switch m.state {
	case stateConfirm:
		return m.handleConfirmKey(msg)
	case statePlanApprove:
		return m.handlePlanKey(msg)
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
			// Keeps the draft (the palette reopens when it changes) and skips the clear arming.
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

	if m.footerFree() {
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
			// At the tail the textarea keeps its input-end binding.
			if m.scrolledUp() {
				m.follow = true
				m.vp.GotoBottom()
				return m, nil
			}
		case key.Matches(msg, globalKeys.jumpTop):
			// At the top the textarea keeps its input-begin binding.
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
		if !m.footerFree() {
			return m, nil
		}
		switch m.cur().phase() {
		case phaseIdle:
			// Interrupting the compaction wins over the draft, as with a streaming turn typed over.
			if m.cur().compaction != nil {
				m.cancelCompaction()
				return m.drainQueue(nil)
			}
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
				return m, nil
			}
			if m.rewindArmed {
				m.rewindArmed = false
				m.host.open(newRewindSurface(m.agent.RewindCheckpoints()))
				m.textarea.Blur()
				return m, nil
			}
			m.rewindArmed = true
			m.clearArmGen++
			return m, disarmClearCmd(m.clearArmGen)
		case phaseTurn:
			return m.interruptTurn()
		case phaseShell:
			return m.interruptShell()
		}
		return m, nil

	case key.Matches(msg, globalKeys.quit):
		if !m.footerFree() || m.cur().phase() != phaseIdle {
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
		// Takes the textarea's paste binding for images; pasteImageCmd falls back to text itself.
		if m.footerFree() && m.cur().phase() != phaseShell {
			return m, pasteImageCmd(m.ctx)
		}
		return m, nil

	case key.Matches(msg, globalKeys.cycleMode):
		// New mode applies to the next tool decision, not the in-flight tool.
		if m.footerFree() && m.cur().phase() != phaseShell {
			m.agent.CyclePermissionMode(m.ctx)
		}
		return m, nil

	case key.Matches(msg, globalKeys.shortcuts):
		// With text in the box, ? is a literal character and falls through to the textarea.
		if m.footerFree() && m.cur().phase() == phaseIdle && strings.TrimSpace(m.textarea.Value()) == "" {
			m.showShortcuts = !m.showShortcuts
			return m, nil
		}

	case msg.String() == "enter":
		text := strings.TrimSpace(m.textarea.Value())
		if text == "" {
			return m, nil
		}
		if ph, uploading := m.uploadingPaste(text); uploading {
			m.pasteSendWaiting = true
			m.addNotice("  (waiting for "+ph+" to upload)", dimStyle)
			m.rebuild()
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
		// A viewed child stays idle while its task runs; its input still waits for the turn.
		if m.footerFree() && m.cur().phase() != phaseShell && m.cur().turnInFlight() {
			// /goal is how the user stops a loop, so it must not queue behind that loop's turn.
			// /rc only flips a session-wide switch, so it need not wait either.
			if cmdName, cmdArgs, ok := SplitSlashInvocation(text); ok {
				switch cmdName {
				case "goal":
					return m.handleGoalCommand(cmdArgs)
				case "remote-control", "rc":
					return m.handleRemoteCommand(cmdArgs)
				}
				// /resume and /rewind replace the conversation, so they wait for the turn.
				if model, cmd, ok := m.openOverlay(cmdName, cmdArgs); ok {
					return model, cmd
				}
				// A viewed child's read-only command still queues, so it records into that child.
				if readOnlySlashCommands[cmdName] && m.cur().phase() != phaseIdle {
					return m.runReadOnlyCommand(cmdName, cmdArgs)
				}
			}
			// Plain text steers the turn in flight at its next boundary; other slash and `!`
			// commands queue behind it.
			if !strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "!") {
				return m.steerCurrent(text)
			}
			m.cur().queued = append(m.cur().queued, text)
			return m, nil
		}
		if !m.footerFree() || m.cur().phase() != phaseIdle {
			return m, nil
		}
		return m.submitMessage(text)
	}

	if !m.composerActive() {
		return m, nil
	}
	m.showShortcuts = false
	// historyPrev/Next gate on the cursor; gating on empty input jams ↓ after the first ↑.
	switch msg.String() {
	case "left":
		if m.textarea.Value() == "" {
			return m.openAgentCenter()
		}
	case "up":
		if m.recallQueuedToInput() || m.historyPrev() {
			return m, nil
		}
	case "down":
		if m.historyNext() || m.enterAgentList() {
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
}

func (m FSModel) updateOwner(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	res, cmd := m.host.update(msg)
	return m.applySurfaceResult(res, cmd)
}

// applySurfaceResult applies what a surface left; closing the last one hands input back.
func (m FSModel) applySurfaceResult(res surfaceResult, cmd tea.Cmd) (tea.Model, tea.Cmd) {
	m.pageTranscript(res.page)
	if res.intent != nil {
		next, intentCmd := m.update(res.intent)
		return next, tea.Batch(cmd, intentCmd)
	}
	if m.host.owner() != nil {
		return m, cmd
	}
	return m.handBack(cmd)
}

// handBack gives input back to the composer and runs what queued behind the footer.
func (m FSModel) handBack(cmd tea.Cmd) (tea.Model, tea.Cmd) {
	m.textarea.Focus()
	return m.drainQueue([]tea.Cmd{cmd})
}

// recallQueuedToInput is the only unqueue: Esc leaves the queue, so an interrupt still sends it.
func (m *FSModel) recallQueuedToInput() bool {
	s := m.cur()
	if strings.TrimSpace(m.textarea.Value()) != "" || len(s.queued) == 0 {
		return false
	}
	m.textarea.SetValue(s.queued[len(s.queued)-1])
	s.queued = s.queued[:len(s.queued)-1]
	return true
}

// escStopsViewedChild leaves Esc to a `!` shell, picker or menu, and to a typed draft's clear.
func (m FSModel) escStopsViewedChild() bool {
	if !m.viewedChildWorking() || !m.footerFree() {
		return false
	}
	switch m.cur().phase() {
	case phaseTurn:
		return true
	case phaseIdle:
		return strings.TrimSpace(m.textarea.Value()) == ""
	}
	return false
}

// switcherFocusable is false under a modal, which takes the keys back from the list behind.
func (m FSModel) switcherFocusable() bool {
	return m.footerFree() && m.cur().phase() != phaseShell && m.switcherVisible()
}

// enterAgentList keeps a draft so ↓ is never dead; a multi-row draft moves to its last row first.
func (m *FSModel) enterAgentList() bool {
	if !m.switcherVisible() || !m.cursorOnLastRow() {
		return false
	}
	m.inAgentList = true
	m.switcherCursor = rowIndexOf(m.switcherRows(), m.active)
	m.switcherAnchor = m.sessions[m.active].id
	// Hiding the composer cursor shows where keys will land.
	m.textarea.Blur()
	return true
}

// handleAgentListKey returns handled=false for keys it does not own, so typing leaves the list.
func (m FSModel) handleAgentListKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	rows := m.switcherRows()
	// relayout's clamp hasn't seen this keystroke's fold yet, and a stale caret panics on rows.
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
			m.leaveAgentList()
		}
		return m, nil, true
	case "enter":
		if rows[m.switcherCursor].session < 0 {
			m.idleRowsExpanded = true
			// The summary row the anchor named is gone; re-anchor on the agent now in its place.
			m.setSwitcherAnchor(m.switcherRows())
			return m, nil, true
		}
		m.switchSession(rows[m.switcherCursor].session)
		if m.cur().phase() == phaseShell {
			m.leaveAgentList() // this window's `!` owns ↑/↓/enter now
		} else {
			m.textarea.Blur() // switchSession focuses; the caret is still in the list
		}
		return m, nil, true
	case "esc":
		// With nothing to refold, the first esc would silently do nothing.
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

// leaveAgentList refolds: an expansion is for browsing, not a mode carried back to the input.
func (m *FSModel) leaveAgentList() {
	m.inAgentList = false
	m.idleRowsExpanded = false
	m.switcherAnchor = ""
	m.textarea.Focus()
}

// stopSession stops a turn and a child's initial task; a finished child's row is dismissed.
func (m *FSModel) stopSession(idx int) {
	if idx < 0 || idx >= len(m.sessions) {
		return
	}
	s := m.sessions[idx]
	s.abortCompaction()
	if s.id != rootSessionID && !s.taskRunning && s.phase() == phaseIdle {
		m.dismissSession(idx)
		return
	}
	m.denyQueuedConfirms(s.id)
	s.endTurn()
	s.endShell()
	if s.id == rootSessionID {
		m.markSubagentsInterrupted(false)
		m.pendingAsk = nil // a question deferred behind a dialog belongs to this root turn
		m.pendingPlan = nil
	} else {
		// A child's initial task cancels apart from a user-prompted turn, so stop it regardless.
		m.sessions[0].agent.StopSubagent(s.id)
		s.taskRunning = false
		s.activity = "interrupted"
		m.markSubagentBlockInterrupted(s)
	}
	// Viewed or not: an open streaming item would splice the next reply onto the interrupted one.
	m.finalizeStreamingFor(s)
	if idx == m.active {
		m.textarea.Focus()
	}
	// Nothing drains a stopped session's queue; it would sit under the composer and never send.
	if len(s.queued) > 0 {
		s.queued = nil
		if idx == m.active {
			m.addNotice("  (stopped — discarded queued messages)", dimStyle)
		}
	}
	m.rebuild()
}

// dismissSession drops only the row: the child stays registered for task_id follow-ups and reruns.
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
	// By identity: a dissolving fold re-inserts rows above, so an index lands on an unseen agent.
	if len(m.sessions) > 1 {
		m.switcherAnchor = m.sessions[min(idx, len(m.sessions)-1)].id
	}
	if !m.switcherVisible() {
		m.leaveAgentList()
	}
	m.rebuild()
}

// stopAllSessions takes stopChildren=false on resume, whose rehydrated children must survive.
func (m *FSModel) stopAllSessions(stopChildren bool) {
	m.denyQueuedConfirms("")
	// The root turn owning any deferred question or plan is being stopped.
	m.pendingAsk, m.pendingPlan = nil, nil
	// An aborted prompt leaves on its resolved event; resetting the footer here wedges later prompts.
	if m.footerFree() && m.host.owner() == nil {
		m.textarea.Focus()
	}
	for _, s := range m.sessions {
		s.abortCompaction()
		s.endTurn()
		s.endShell()
		// Viewed or not: open streaming splices the next reply onto the interrupted one,
		// and a stranded queue auto-submits out of order later.
		m.finalizeStreamingFor(s)
		s.queued = nil
	}
	if stopChildren {
		m.sessions[0].agent.StopAllSubagents()
		m.markSubagentsInterrupted(true)
	}
	// An explicit stop-all means the user is done with these children.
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
	// Synthetic key events leave Text empty, so fall back to a single-rune key string.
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

// refreshSearch collects match lines and highlight ranges in one pass so the two never diverge.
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

// pageTranscript keeps the chat scrollable behind an overlay, whose arrows drive its own list.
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
	// On the rule row every key but navigation types into the field, so j/k edit there.
	editing := m.onRuleRow()
	switch key := msg.String(); {
	case key == "up" || (key == "k" && !editing):
		m.confirmPicker.moveUp()
	case key == "down" || (key == "j" && !editing):
		m.confirmPicker.moveDown()
	case key == "enter":
		if inKeyGrace(m.confirm.shownAt) {
			return m, nil
		}
		return m.confirmSelection()
	case key == "esc":
		if inKeyGrace(m.confirm.shownAt) {
			return m, nil
		}
		decision := m.confirmDecisionLabel("denied", "", "✗", dimStyle)
		m.replyConfirm(ConfirmResult{Allowed: false})
		m.restoreTurnView()
		m.addNotice(decision, plainStyle)
		m.rebuild()
		return m.nextConfirm()
	case editing:
		m.confirm.rules, _ = m.confirm.rules.Update(normalizeRuneKey(msg))
		m.confirm.ruleErr = ""
	}
	return m, nil
}

// confirmKeyGrace keeps a keystroke already in flight from answering a dialog that just appeared.
var confirmKeyGrace = 350 * time.Millisecond

// graceNow is the clock the key grace reads, so a test moves time instead of a prompt's stamp.
var graceNow = time.Now

func inKeyGrace(shownAt time.Time) bool { return graceNow().Sub(shownAt) < confirmKeyGrace }

// confirmDecisionLabel says who decided what on a permission prompt; render it with plainStyle.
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
	// A multi-line command would render its later lines flush-left, outside the gutter.
	command := "    " + toolGutterStyle.Render("⎿") + " " + dimStyle.Render(clip(sanitizeLabel(m.confirm.command), 70))
	return label + "\n" + command
}

// confirmSelection is Enter-only: a permission approval never comes from a click.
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
	case confirmAllowRules:
		rules := confirmRulesTyped(m.confirm.rules.Value())
		suffix := "(rules saved for this repository)"
		if len(rules) == 0 {
			suffix = ""
		} else if err := permissions.CheckRulesForCommand(rules, m.confirm.command); err != nil {
			m.confirm.ruleErr = err.Error()
			m.rebuild()
			return m, nil
		}
		decision := m.confirmDecisionLabel("approved", suffix, "✓", successStyle)
		m.replyConfirm(ConfirmResult{Allowed: true, AllowRules: rules})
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
		// Unanswered until the feedback lands, so keep watching for a peer answering first.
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
		// No nextConfirm: queued confirms replay once the feedback is submitted or abandoned.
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

// restoreTurnView hands the footer back; the turn under the prompt keeps its own phase.
func (m *FSModel) restoreTurnView() {
	// A modal answered from the switcher leaves a blurred composer dropping keys.
	m.textarea.Focus()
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

// confirmAskSelection is a click on an ask option, answered as Enter would be.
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

// cancelAsk interrupts the turn, since answering "dismissed" invites the model to re-ask at once.
func (m FSModel) cancelAsk() (tea.Model, tea.Cmd) {
	// The denial already stands; only its explanation is abandoned.
	if m.askFeedback {
		m.submitAsk(AskAnswer{})
		m.rebuild()
		return m.nextConfirm()
	}
	if m.askOther {
		// A partial answer only: list mode leaves the box, and a pre-question draft, untouched.
		m.textarea.Reset()
	}
	owner := m.askSession
	m.resetAsk()
	if owner == "" || owner == m.activeID() {
		return m.interruptTurn()
	}
	// Stop the asking session, not the viewed one, or its parked ask callback stays wedged forever.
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
	// Record on the asker: the root can ask over a child, whose transcript reseeds from history.
	owner := m.session(m.askSession)
	if owner == nil {
		owner = m.cur()
	}
	m.textarea.Reset()
	m.resetAsk()
	m.restoreTurnView()
	// Feedback and "discuss" replies read as user turns; only a direct answer gets a Q&A block.
	if feedback || answer.Chat {
		echo := answer.Text
		if echo == "" {
			echo = "(dismissed)"
		}
		owner.items = append(owner.items, &userItem{text: echo, who: m.agent.Username()})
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

// openSurface gives a surface the footer, taking it from the composer and the agent list.
func (m *FSModel) openSurface(s surface) {
	if m.inAgentList {
		m.leaveAgentList()
	}
	m.host.open(s)
	m.textarea.Blur()
}

// finishDetach archives or deletes the session the window just left for a
// blank one, then shows the agents list over it, as the action began there.
func (m FSModel) finishDetach(d agentCenterDetachMsg) (tea.Model, tea.Cmd) {
	root := m.sessions[0].agent
	var err error
	switch d.action {
	case "archive":
		err = root.ArchiveSession(d.sel.Id)
	case "delete":
		err = root.DeleteSavedSession(d.sel.Id)
	}
	if err != nil {
		m.addNotice("Could not "+d.action+" task: "+err.Error(), errorStyle)
	}
	m.rebuild()
	return m.openAgentCenter()
}

func openAgentsBinding(keymap map[string][]string) key.Binding {
	keys := keymap[openAgentsAction]
	b := key.NewBinding(key.WithKeys(keys...))
	b.SetEnabled(len(keys) > 0)
	return b
}

// openAgentCenter lists the root's sessions: a child adopting one would append to its file.
func (m FSModel) openAgentCenter() (tea.Model, tea.Cmd) {
	root := m.sessions[0].agent
	c := newAgentCenterSurface(root, m.workspace, m.banner, root.Model(), m.hiddenSessions)
	m.openSurface(c)
	return m, c.init()
}

func (m *FSModel) openSettings() {
	m.openSurface(newSettingsSurface(m.ctx, m.client, m.agent, m.catalog, m.mouseOn))
}

func (m FSModel) openModelPicker(target modelTarget) (tea.Model, tea.Cmd) {
	p := newModelPickerSurface(m.ctx, m.client, m.agent, target, m.mouseOn && m.mouseClicks)
	m.openSurface(p)
	return m, p.start(m.catalog)
}

func (m FSModel) openAllocationPicker() (tea.Model, tea.Cmd) {
	p := newAllocationPickerSurface(m.ctx, m.client, m.agent)
	m.openSurface(p)
	return m, p.refresh()
}

// handleAuthCommand ignores inline credentials so secrets never reach chat history or recall.
func (m FSModel) handleAuthCommand(args string) (tea.Model, tea.Cmd) {
	if strings.TrimSpace(args) != "" {
		m.addNotice("Inline credentials are not supported; opening secure authentication prompt.", dimStyle)
	}
	m.follow = true
	m.rebuild()
	return m, authPromptCmd(m.ctx, m.agent)
}

// maybeStartAuthPromptFromInput diverts typed or pasted "/auth " before a secret is sent or saved.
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

// allocationPicked runs the prompt that waited on an allocation, or returns it to the input if none was picked.
func (m FSModel) allocationPicked(name string) (tea.Model, tea.Cmd) {
	if name == "" {
		m.returnPendingPrompt()
		// Pushed from settings, the picker closes back onto it.
		if m.host.owner() != nil {
			return m, nil
		}
		return m.handBack(nil)
	}
	// A turn that started under the picker keeps running, and the prompt goes back to the input.
	if m.pendingPrompt.text != "" && m.cur().turnInFlight() {
		m.returnPendingPrompt()
		m.addNotice(stillWorking(m.cur()), dimStyle)
	}
	prompt, images := m.pendingPrompt, m.pendingImages
	m.pendingPrompt = promptSpec{}
	m.pendingImages = nil
	if prompt.text == "" {
		return m.update(settingMsg{text: "Allocation: " + name})
	}
	m.addNotice("Allocation: "+name, dimStyle)
	m.textarea.Blur()
	turnCtx, cancel := context.WithCancel(m.ctx)
	s := m.cur()
	s.beginTurn(cancel)
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runAgentTurn(m.agent, turnCtx, prompt, images, s.id))
}

// returnPendingPrompt puts a prompt that waited on an allocation back in the input: its echo stays.
func (m *FSModel) returnPendingPrompt() {
	if m.pendingPrompt.text != "" {
		m.textarea.SetValue(m.pendingPrompt.text)
		m.restoreImages(m.pendingImages)
	}
	m.pendingPrompt = promptSpec{}
	m.pendingImages = nil
}

// resumeSelected leaves the destructive reset to resumeSessionResultMsg, once the claim holds.
func (m FSModel) resumeSelected(sel SessionInfo) (tea.Model, tea.Cmd) {
	// Root even with a child viewed: a child adopting a saved session would append to its file.
	root := m.sessions[0]
	// A refusal keeps the window in the session a pending detach would archive
	// or delete, so the detach rides only on a resume that actually starts.
	detach := m.detach
	m.detach = nil
	if model, cmd, refused := m.refuseSwitchWithQueuedCommands(); refused {
		return model, cmd
	}
	// A cheap early refusal (live in another process); the claim in ResumeSession decides.
	if err := root.agent.CanResumeSession(sel.Id); err != nil {
		m.addNotice("Failed to resume session: "+err.Error(), errorStyle)
		m.noteKeptWorktree()
		m.rebuild()
		model, cmd := m.leaveSessionPicker()
		return model, tea.Batch(clearStrayWrites(), cmd)
	}
	if err := m.handOffQueued(root); err != nil {
		m.addNotice("Failed to switch sessions: "+err.Error(), errorStyle)
		m.noteKeptWorktree()
		m.rebuild()
		return m.leaveSessionPicker()
	}
	m.detach = detach
	prevMode := root.agent.PermissionModeString()
	// The outgoing turn keeps running in its session: the daemon hosts it, and
	// the window lets go of it only once the resume has moved the runner on.
	s := newSwitchSpinner()
	m.openSurface(s)
	return m, s.start(runResumeSessionCmd(m.ctx, root.agent, sel, prevMode, s))
}

// refuseSwitchWithQueuedCommands keeps the window where it is while the
// root's running turn has a command queued behind it: only this window can run
// one, and a switch would drop it. It reports whether it refused.
func (m FSModel) refuseSwitchWithQueuedCommands() (tea.Model, tea.Cmd, bool) {
	root := m.sessions[0]
	if !root.turnInFlight() || !slices.ContainsFunc(root.queued, isLocalCommand) {
		return m, nil, false
	}
	m.addNotice(root.name+" has a command queued; let its turn finish first.", dimStyle)
	m.noteKeptWorktree()
	m.rebuild()
	model, cmd := m.leaveSessionPicker()
	return model, cmd, true
}

// noteKeptWorktree names the checkout a failed switch to a new worktree's
// session left behind.
func (m *FSModel) noteKeptWorktree() {
	if m.worktree == "" {
		return
	}
	m.addNotice("A checkout was kept at "+m.worktree+"; remove it with `git worktree remove` from the source repository if it is no longer needed.", dimStyle)
	m.worktree = ""
}

func isLocalCommand(text string) bool {
	return strings.HasPrefix(text, "/") || strings.HasPrefix(text, "!")
}

// handOffQueued moves the messages queued behind root's running turn to the
// session's own queue, so they run there after the window switches away.
func (m *FSModel) handOffQueued(root *agentSession) error {
	if !root.turnInFlight() {
		return nil
	}
	for len(root.queued) > 0 {
		if err := root.agent.QueueMessage(root.queued[0]); err != nil {
			return err
		}
		root.queued = root.queued[1:]
	}
	return nil
}

// leaveSessionPicker opens the model picker if none is set: startup opened the resume picker instead.
func (m FSModel) leaveSessionPicker() (tea.Model, tea.Cmd) {
	if m.agent.Model() == "" {
		return m.openModelPicker(sessionModel)
	}
	return m.handBack(nil)
}

func (m FSModel) paletteActive() bool {
	return m.composerActive() && m.paletteTyping()
}

func (m FSModel) atPickerActive() bool {
	return m.composerActive() && m.atPickerTyping()
}

func (m FSModel) emojiPickerActive() bool {
	return m.composerActive() && m.emojiPickerTyping()
}

// typeaheadKey drives the @ file and : emoji pickers, whose keys are identical.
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
