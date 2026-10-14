package tui

import (
	"slices"
	"strings"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
)

func (m FSModel) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if !key.Matches(msg, globalKeys.interrupt) {
		m.exitArmed = false
	}
	sendNowArmed := m.sendNowArmed
	m.sendNowArmed = false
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
			m.leaveAgentList()
		} else if model, cmd, handled := m.handleAgentListKey(msg); handled {
			return model, cmd
		} else {
			m.leaveAgentList() // any other key leaves the list and is handled normally
		}
	}

	if key.Matches(msg, globalKeys.interrupt) {
		if phase := m.cur().phase(); m.host.shownPrompt() == nil && (phase == phaseTurn || phase == phaseShell) {
			return m.askAboutRunningTask()
		}
		// A compaction runs with the composer live, so ctrl+c stops it ahead of clearing the draft or arming exit.
		if m.cur().compaction != nil {
			m.cancelCompaction()
			return m.drainQueue(nil)
		}
		if m.host.shownPrompt() == nil && m.cur().phase() == phaseIdle {
			// The composer is hidden under a surface, so keep its draft and arm exit.
			if m.host.owner() == nil && strings.TrimSpace(m.composer.value()) != "" {
				m.composer.clearDraft()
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

	if m.paletteActive() {
		cmds := m.composer.filteredCommands(m.agent)
		measurePalette(&m.composer.palettePicker, cmds, m.width)
		if m.composer.palettePicker.navKey(msg.String(), len(cmds), maxPaletteRows) {
			return m, nil
		}
		switch msg.String() {
		case "tab":
			if m.composer.palettePicker.cursor < len(cmds) {
				m.composer.insertPaletteSelection(cmds[m.composer.palettePicker.cursor].Name, " ")
				m.composer.palettePicker.cursor = 0
			}
			return m, nil
		case "enter":
			if m.composer.palettePicker.cursor < len(cmds) {
				m.composer.insertPaletteSelection(cmds[m.composer.palettePicker.cursor].Name, "")
				m.composer.palettePicker.cursor = 0
			}
		case "esc":
			// Keeps the draft (the palette reopens when it changes) and skips the clear arming.
			m.composer.paletteDismissedFor = m.composer.textarea.Value()
			m.composer.palettePicker.cursor = 0
			return m, nil
		}
	}

	// Shell paths list unasked, so enter runs the command unless the list was moved through.
	runs := msg.String() == "enter" && m.composer.shell && !m.composer.atPicker.moved
	if m.atPickerActive() && !runs && typeaheadKey(msg.String(), &m.composer.atPicker, len(m.composer.mentionMatches)+len(m.composer.fileMatches), maxAtRows, func() {
		if m.composer.insertAtSelection() {
			m.refreshCompletions()
		}
	}) {
		return m, nil
	}

	if m.emojiPickerActive() && typeaheadKey(msg.String(), &m.composer.emojiPicker, len(m.composer.emojiMatches), maxEmojiRows, m.composer.insertEmojiSelection) {
		return m, nil
	}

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

	switch {
	case key.Matches(msg, globalKeys.escape):
		if m.composer.showShortcuts {
			m.composer.showShortcuts = false
			return m, nil
		}
		// An empty shell command leaves shell mode before esc reaches what runs.
		if m.composer.shell && m.composer.textarea.Value() == "" {
			m.composer.shell = false
			return m, nil
		}
		if m.escStopsViewedChild() {
			m.stopSession(m.active)
			m.rebuild()
			return m, nil
		}
		switch m.cur().phase() {
		case phaseIdle:
			// Interrupting the compaction wins over the draft, as with a streaming turn typed over.
			if m.cur().compaction != nil {
				m.cancelCompaction()
				return m.drainQueue(nil)
			}
			if strings.TrimSpace(m.composer.value()) != "" {
				if !m.clearArmed {
					m.clearArmed = true
					m.clearArmGen++
					return m, disarmClearCmd(m.clearArmGen)
				}
				m.composer.clearDraft()
				m.clearArmed = false
				return m, nil
			}
			if m.rewindArmed {
				m.rewindArmed = false
				m.openSurface(newRewindSurface(m.agent.RewindCheckpoints()))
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
		if m.cur().phase() != phaseIdle {
			return m, nil
		}
		if m.composer.value() == "" {
			m.quitting = true
			return m, tea.Quit
		}
		cmd := m.typeIntoComposer(msg)
		m.refreshCompletions()
		return m, cmd

	case key.Matches(msg, globalKeys.clearScreen):
		return m, tea.ClearScreen

	case key.Matches(msg, globalKeys.paste):
		// Takes the textarea's paste binding for images; pasteImageCmd falls back to text itself.
		return m, pasteImageCmd(m.ctx)

	case key.Matches(msg, globalKeys.cycleMode):
		// New mode applies to the next tool decision, not the in-flight tool.
		m.agent.CyclePermissionMode(m.ctx)
		return m, nil

	case key.Matches(msg, globalKeys.shortcuts):
		// With text in the box, ? is a literal character and falls through to the textarea.
		if m.cur().phase() == phaseIdle && strings.TrimSpace(m.composer.value()) == "" {
			m.composer.showShortcuts = !m.composer.showShortcuts
			return m, nil
		}

	case sendNowArmed && key.Matches(msg, sendNowKeys.chord), key.Matches(msg, sendNowKeys.now):
		return m.sendNow()

	case key.Matches(msg, sendNowKeys.lead):
		m.sendNowArmed = true
		return m, nil

	// Otherwise ctrl+b moves the input's cursor back.
	case key.Matches(msg, globalKeys.background) && m.cur().runningCommand():
		if err := m.cur().agent.BackgroundCommands(m.ctx); err != nil {
			m.addNotice("Could not move the command to the background: "+err.Error(), errorStyle)
			m.rebuild()
		}
		return m, nil

	case key.Matches(msg, globalKeys.submit):
		return m.submitComposer()
	}

	if !m.composerActive() {
		return m, nil
	}
	m.composer.showShortcuts = false
	// historyPrev/Next gate on the cursor; gating on empty input jams ↓ after the first ↑.
	switch msg.String() {
	case "left":
		if m.composer.value() == "" {
			return m.openAgentCenter()
		}
	case "backspace":
		if m.composer.leaveShellMode() {
			return m, nil
		}
	case "up":
		if m.recallQueuedToInput() || m.composer.historyPrev() {
			return m, nil
		}
	case "down":
		if m.composer.historyNext() || m.enterAgentList() {
			return m, nil
		}
	}
	m.composer.palettePicker.resetTop()
	browsing := m.composer.browsingHistory()
	before := ""
	if browsing {
		before = m.composer.value()
	}
	cmd := m.typeIntoComposer(msg)
	if browsing && m.composer.value() != before {
		m.composer.historyIdx = len(m.composer.inputHistory)
		m.composer.historyDraft = ""
	}
	m.composer.absorbDroppedImages(m.agent)
	m.refreshCompletions()
	if nm, c := m.maybeStartAuthPromptFromInput(); c != nil {
		return nm, c
	}
	return m, cmd
}

// submitComposer sends what is typed: a turn when idle, else steered into the running turn or queued behind it.
func (m FSModel) submitComposer() (tea.Model, tea.Cmd) {
	if strings.TrimSpace(m.composer.textarea.Value()) == "" {
		return m, nil
	}
	text := strings.TrimSpace(m.composer.value())
	if ph, uploading := m.composer.uploadingPaste(text); uploading {
		m.composer.pasteSendWaiting = true
		m.addNotice("  (waiting for "+ph+" to upload)", dimStyle)
		m.rebuild()
		return m, nil
	}
	if target, body, ok := m.mentionedSession(text); ok {
		if body == "" {
			return m, nil
		}
		m.composer.recordHistory(m.agent, text)
		m.composer.clearDraft()
		return m.sendToSubagent(target, body)
	}
	if !isAuthSlashCommand(text) {
		m.composer.recordHistory(m.agent, text)
	}
	m.composer.clearDraft()
	// A viewed child stays idle while its task runs; its input still waits for the turn.
	if m.cur().phase() == phaseShell || m.cur().turnInFlight() {
		// /goal is how the user stops a loop, so it must not queue behind that loop's turn.
		// /remote-control only flips a session-wide switch, so it need not wait either.
		// /approve answers a denial from the turn in flight, whose retry it is meant for.
		if cmdName, cmdArgs, ok := serverapi.SplitSlashInvocation(text); ok {
			cmdName = m.composer.canonicalCommand(m.agent, cmdName)
			switch cmdName {
			case "approve":
				return m.handleApproveCommand()
			case "goal":
				return m.handleGoalCommand(cmdArgs)
			case "remote-control":
				return m.handleRemoteCommand(cmdArgs)
			}
			// /rewind replaces the conversation, so it waits for the turn.
			if model, cmd, ok := m.openOverlay(cmdName, cmdArgs); ok {
				return model, cmd
			}
			if midTurnSlashCommands[cmdName] {
				return m.runInlineCommand(cmdName, cmdArgs)
			}
			// A viewed child's read-only command still queues, so it records into that child.
			if readOnlySlashCommands[cmdName] && m.cur().phase() != phaseIdle {
				return m.runInlineCommand(cmdName, cmdArgs)
			}
		}
		// Plain text steers the turn in flight at its next boundary; other slash and `!`
		// commands queue behind it, and everything queues behind a `!`, which no model reads.
		if m.cur().phase() != phaseShell && !strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "!") {
			return m.steerCurrent(text)
		}
		m.cur().queued = append(m.cur().queued, text)
		return m, nil
	}
	if m.cur().phase() != phaseIdle {
		return m, nil
	}
	return m.submitMessage(text)
}

func (m FSModel) updateOwner(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	res, cmd := m.host.update(msg)
	return m.applySurfaceResult(res, cmd)
}

// applySurfaceResult applies what a surface left; closing the last one runs what queued behind it.
func (m FSModel) applySurfaceResult(res surfaceResult, cmd tea.Cmd) (tea.Model, tea.Cmd) {
	m.pageTranscript(res.page)
	if res.intent != nil {
		next, intentCmd := m.update(res.intent)
		return next, tea.Batch(cmd, intentCmd)
	}
	if m.host.owner() != nil {
		return m, cmd
	}
	return m.drainQueue([]tea.Cmd{cmd})
}

// typeIntoComposer focuses first, as a key that just left the agent list is typed in the same update.
func (m *FSModel) typeIntoComposer(msg tea.Msg) tea.Cmd {
	m.composer.setFocus(m.composerFocused())
	var cmd tea.Cmd
	m.composer.textarea, cmd = m.composer.textarea.Update(msg)
	m.composer.enterShellMode()
	return cmd
}

// recallQueuedToInput takes back every pending message into an empty input; one the model already has shows as sent.
func (m *FSModel) recallQueuedToInput() bool {
	if strings.TrimSpace(m.composer.value()) != "" {
		return false
	}
	s := m.cur()
	texts, read := m.withdrawPending(s)
	// The turn runs on, so the user_note already on its way draws these; drawing them here too shows them twice.
	s.steered = read
	return m.returnToDraft(s, texts)
}

// escStopsViewedChild leaves Esc to a `!` shell and to a typed draft's clear.
func (m FSModel) escStopsViewedChild() bool {
	if !m.viewedChildWorking() {
		return false
	}
	switch m.cur().phase() {
	case phaseTurn:
		return true
	case phaseIdle:
		return strings.TrimSpace(m.composer.value()) == ""
	}
	return false
}

// switcherFocusable is false under a prompt, which takes the keys, or once neither the list nor the shells count shows.
func (m FSModel) switcherFocusable() bool {
	return m.host.shownPrompt() == nil && (m.switcherVisible() || m.shellsPillShown())
}

// enterAgentList keeps a draft so ↓ is never dead; a multi-row draft moves to its last row first.
func (m *FSModel) enterAgentList() bool {
	if !m.composer.cursorOnLastRow() {
		return false
	}
	switch {
	case m.switcherVisible():
		m.switcherCursor = rowIndexOf(m.switcherRows(), m.active)
		m.switcherAnchor = m.sessions[m.active].id
	case m.shellsPillShown():
		m.switcherAnchor = shellsAnchor
	default:
		return false
	}
	m.inAgentList = true
	return true
}

// handleAgentListKey returns handled=false for keys it does not own, so typing leaves the list.
func (m FSModel) handleAgentListKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	if m.switcherAnchor == shellsAnchor {
		return m.handleShellsPillKey(msg)
	}
	rows := m.switcherRows()
	// relayout's clamp hasn't seen this keystroke's fold yet, and a stale caret panics on rows.
	m.switcherCursor = min(max(m.switcherCursor, 0), len(rows)-1)
	switch msg.String() {
	case "down", "ctrl+n":
		if m.switcherCursor < len(rows)-1 {
			m.switcherCursor++
			m.setSwitcherAnchor(rows)
		} else if m.shellsPillShown() {
			m.switcherAnchor = shellsAnchor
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
		return m, nil, true
	case "ctrl+x":
		// Ahead of the stop, as for one session. The children are dismissed below, so what waited on them
		// or was typed into them comes back in main's input too.
		m.switchSession(0)
		texts := m.takeBackPending(m.sessions[0])
		for _, s := range m.sessions[1:] {
			texts = append(texts, m.takeBackPending(s)...)
			if strings.TrimSpace(s.draft) != "" {
				texts = append(texts, s.draft)
				s.draft = ""
			}
		}
		if len(texts) > 0 {
			m.composer.setValue(joinDraft(texts, m.composer.value()))
		}
		m.stopAllSessions(true)
		m.leaveAgentList()
		return m, nil, true
	}
	return m, nil, false
}

func (m FSModel) handleShellsPillKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	switch {
	case key.Matches(msg, shellsPillKeys.open):
		model, cmd, _ := m.openOverlay("tasks", "")
		return model, cmd, true
	case key.Matches(msg, shellsPillKeys.up):
		m.leaveShellsPill()
		return m, nil, true
	case key.Matches(msg, shellsPillKeys.leave):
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
	m.dropPrompts(func(p prompt) bool { return p.session() == s.id })
	// Ahead of the stop, whose batch boundary would otherwise hand the model what goes back to the composer.
	pending := m.takeBackPending(s)
	unread := s.stopTurn()
	s.endShell()
	if s.id == rootSessionID {
		m.markSubagentsInterrupted(false)
	} else {
		// A child's initial task cancels apart from a user-prompted turn, so stop it regardless.
		m.sessions[0].agent.StopSubagent(s.id)
		s.taskRunning = false
		s.activity = "interrupted"
		m.markSubagentBlockInterrupted(s)
	}
	// Viewed or not: an open streaming item would splice the next reply onto the interrupted one.
	m.finalizeStreamingFor(s)
	if unread != nil {
		m.takeBackPrompt(s, unread)
	}
	m.returnToDraft(s, pending)
	m.rebuild()
}

// dismissSession drops only the row: the child stays registered for task_id follow-ups and reruns.
func (m *FSModel) dismissSession(idx int) {
	s := m.sessions[idx]
	m.dropPrompts(func(p prompt) bool { return p.session() == s.id })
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
	m.dropPrompts(func(prompt) bool { return true })
	for _, s := range m.sessions {
		s.abortCompaction()
		s.endTurn()
		s.endShell()
		// Viewed or not: open streaming splices the next reply onto the interrupted one,
		// and a stranded queue auto-submits out of order later.
		m.finalizeStreamingFor(s)
		s.queued, s.steered = nil, nil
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

// confirmDecisionLabel says who decided what on a permission prompt; render it with plainStyle.
func (m *FSModel) confirmDecisionLabel(d confirmDecisionMsg) string {
	who := m.agent.Username()
	if who == "" {
		who = "You"
	}
	verdict, mark, markStyle := "denied", "✗", dimStyle
	if d.approved {
		verdict, mark, markStyle = "approved", "✓", successStyle
	}
	label := "  " + markStyle.Render(mark) + " " + who + " " + verdict
	if d.agent != "" {
		color := ""
		if s := m.sessionByID[d.session]; s != nil {
			color = s.color
		}
		label += " for " + styledAgentName(d.agent, d.agent, color)
	}
	if d.suffix != "" {
		label += " " + d.suffix
	}
	// A multi-line command would render its later lines flush-left, outside the gutter.
	command := "    " + toolGutterStyle.Render("⎿") + " " + dimStyle.Render(textutil.Clip(sanitizeLabel(d.command), 70))
	return label + "\n" + command
}

// openSurface gives a surface the footer, taking it from the composer and the agent list.
func (m *FSModel) openSurface(s surface) {
	if m.inAgentList {
		m.leaveAgentList()
	}
	m.host.open(s)
}

// finishDetach archives or deletes the session just left, then reopens the agents list the action began in.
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

func (m FSModel) handleAuthCommand(args string) (tea.Model, tea.Cmd) {
	return m.startSignIn(strings.TrimSpace(args) != "")
}

// maybeStartAuthPromptFromInput diverts typed or pasted "/auth " before a secret is sent or saved.
func (m FSModel) maybeStartAuthPromptFromInput() (tea.Model, tea.Cmd) {
	v := m.composer.value()
	if len(v) < 6 || v[:6] != "/auth " {
		return m, nil
	}
	m.composer.clearDraft()
	return m.startSignIn(strings.TrimSpace(v[6:]) != "")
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
		return m.drainQueue(nil)
	}
	// A turn that started under the picker keeps running, and the prompt goes back to the input.
	if m.pendingPrompt.text != "" && m.cur().turnInFlight() {
		m.returnPendingPrompt()
		m.addNotice(stillWorking(m.cur()), dimStyle)
	}
	prompt, images, echo := m.pendingPrompt, m.pendingImages, m.pendingEcho
	m.pendingPrompt = promptSpec{}
	m.pendingImages = nil
	m.pendingEcho = nil
	if prompt.text == "" {
		return m.update(settingMsg{text: "Allocation: " + name})
	}
	m.addNotice("Allocation: "+name, dimStyle)
	s := m.cur()
	s.unread = echo
	turnCtx := s.beginOwnTurn(m.ctx)
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runAgentTurn(m.agent, turnCtx, prompt, images, s.id))
}

// returnPendingPrompt puts a prompt that waited on an allocation back in the input: its echo stays.
func (m *FSModel) returnPendingPrompt() {
	if m.pendingPrompt.text != "" {
		m.composer.setValue(m.pendingPrompt.text)
		m.composer.restoreImages(m.pendingImages)
	}
	m.pendingPrompt = promptSpec{}
	m.pendingImages = nil
	m.pendingEcho = nil
}

// resumeSelected leaves the destructive reset to resumeSessionResultMsg, once the claim holds.
func (m FSModel) resumeSelected(sel SessionInfo, moveHere bool) (tea.Model, tea.Cmd) {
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
	return m, s.start(runResumeSessionCmd(m.ctx, root.agent, sel, moveHere, prevMode, s))
}

// refuseSwitchWithQueuedCommands refuses while root's turn has a command queued, which only this window can run.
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

// noteKeptWorktree names the checkout a failed switch to a new worktree's session left behind.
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

// handOffQueued moves root's queue behind its running turn to the session's own, to run after the switch.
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
	return m.drainQueue(nil)
}

func (m FSModel) paletteActive() bool {
	return m.composerActive() && m.composer.paletteTyping(m.agent)
}

func (m FSModel) atPickerActive() bool {
	return m.composerActive() && m.composer.atPickerTyping()
}

func (m FSModel) emojiPickerActive() bool {
	return m.composerActive() && m.composer.emojiPickerTyping()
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
