package tui

import (
	"cmp"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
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
	m.keyNote = ""

	if m.host.owner() != nil {
		if !key.Matches(msg, globalKeys.interrupt) {
			return m.updateOwner(msg)
		}
		if res, cmd, ok := m.host.interrupt(); ok {
			return m.applySurfaceResult(res, cmd)
		}
	}

	if m.transcript.searching {
		m.transcript.handleSearchKey(msg)
		return m, nil
	}

	if m.composerActive() && key.Matches(msg, m.openAgents) {
		return m.openAgentCenter()
	}

	if m.switcher.focused {
		if intent, handled := m.switcher.handleKey(msg, m.sessions, m.active, m.shellsPillShown()); handled {
			if intent == nil {
				return m, nil
			}
			return m.update(intent)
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
		return m.requestExit()
	}

	if m.composerFocused() && (msg.String() == "left" || msg.String() == "right") && m.composer.collapseSelection(msg.String() == "right") {
		return m, nil
	}

	dismissArgument := msg.String() == "esc" && m.composer.completingArgument() && m.composer.paletteEnabled()
	if m.paletteActive() || dismissArgument {
		cmds := m.composer.filteredCommands()
		measurePalette(&m.composer.palettePicker, cmds, m.width)
		if m.composer.palettePicker.navKey(msg.String(), len(cmds), maxPaletteRows) {
			return m, nil
		}
		switch msg.String() {
		case "tab", "enter":
			if m.composer.chooseCommand(cmds[m.composer.palettePicker.cursor].Name, msg.String() == "tab") {
				return m, nil
			}
		case "esc":
			// Keeps the draft (the palette reopens when it changes) and skips the clear arming.
			m.composer.paletteDismissedFor = m.composer.textarea.Value()
			m.composer.palettePicker.resetTop()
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

	if m.transcript.page(msg.String()) {
		return m, nil
	}
	switch {
	case key.Matches(msg, globalKeys.follow):
		if m.transcript.follow {
			m.transcript.setFollow(false)
		} else {
			m.transcript.jumpToBottom()
		}
		return m, nil
	case key.Matches(msg, globalKeys.verbose):
		m.setVerbose(!m.transcript.verbose)
		m.rebuildAnchored()
		return m, nil
	case key.Matches(msg, globalKeys.undoRewind) && m.canUndoRewind():
		return m.update(*m.rewindUndo)
	case key.Matches(msg, globalKeys.images) && m.nextDraftImage != "":
		m.composer.imageFocus = m.nextDraftImage
		return m, nil
	case key.Matches(msg, globalKeys.todos):
		m.todosHidden = !m.todosHidden
		return m, nil
	case key.Matches(msg, globalKeys.search):
		m.transcript.openSearch()
		return m, nil
	case key.Matches(msg, globalKeys.raiseEffort):
		m.shiftEffort(1)
		return m, nil
	case key.Matches(msg, globalKeys.lowerEffort):
		m.shiftEffort(-1)
		return m, nil
	case key.Matches(msg, globalKeys.jumpBottom):
		// At the tail the textarea keeps its input-end binding.
		if m.transcript.scrolledUp() {
			m.transcript.jumpToBottom()
			return m, nil
		}
	case key.Matches(msg, globalKeys.jumpTop):
		// At the top the textarea keeps its input-begin binding.
		if m.transcript.jumpToTop() {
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
			return m.requestExit()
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
		// An archived session has no mode to change until it is restored, and the row shows none.
		if !m.archived {
			m.agent.CyclePermissionMode(m.ctx)
		}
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
		if !m.composer.textarea.HasSelection() && m.composer.leaveShellMode() {
			// The text is a message now, so it attaches the images it names by path.
			m.absorbDroppedImages(false)
			m.composer.textarea.MoveToBegin()
			return m, nil
		}
	case "up":
		if !m.composer.textarea.HasSelection() && (m.recallQueuedToInput() || m.composer.historyPrev()) {
			return m, nil
		}
	case "down":
		if !m.composer.textarea.HasSelection() && (m.composer.historyNext() || m.enterAgentList()) {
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
		m.composer.historyDraft = inputDraft{}
	}
	if msg.Text == ":" {
		m.composer.completeEmojiShortcode()
	}
	m.absorbDroppedImages(false)
	m.refreshCompletions()
	if nm, c := m.maybeStartAuthPromptFromInput(); c != nil {
		return nm, c
	}
	return m, cmd
}

// shiftEffort steps effort a stop; the session says a level it saves in the transcript.
func (m *FSModel) shiftEffort(delta int) {
	if level, moved := stepEffort(m.agent, delta); !moved {
		m.keyNote = "Effort already at " + level.Label
	}
}

// submitComposer sends what is typed: a turn when idle, else steered into the running turn or queued behind it.
func (m FSModel) submitComposer() (tea.Model, tea.Cmd) {
	if strings.TrimSpace(m.composer.textarea.Value()) == "" {
		return m, nil
	}
	// The last chance for an image whose upload failed.
	m.absorbDroppedImages(true)
	text := strings.TrimSpace(m.composer.value())
	if ph, uploading := m.composer.uploadingPaste(text); uploading {
		m.composer.pasteSendWaiting = true
		m.addNotice("(waiting for "+ph+" to finish)", dimStyle)
		m.rebuild()
		return m, nil
	}
	if m.archived && !m.leavesArchived(text) {
		return m.restoreThenSend()
	}
	if target, body, ok := m.mentionedSession(text); ok {
		if body == "" {
			return m, nil
		}
		m.composer.recordHistory(m.agent, text)
		m.composer.clearDraft()
		return m.sendToSubagent(target, body)
	}
	typed := inputDraft{text, m.composer.droppedPaths}
	if isShellPrefix(text) {
		text = m.composer.shellCommand(text)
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
		// /fork copies the conversation up to the last reply, which the turn no longer changes.
		if cmdName, cmdArgs, ok := serverapi.SplitSlashInvocation(text); ok {
			cmdName = m.composer.canonicalCommand(cmdName)
			switch cmdName {
			case "approve":
				return m.handleApproveCommand()
			case "goal":
				return m.handleGoalCommand(cmdArgs)
			case "remote-control":
				return m.handleRemoteCommand(cmdArgs)
			case "branch":
				return m.fork(cmdName, cmdArgs)
			case "fork":
				// A `!` command or compaction holds main's turn slot, which the daemon's copy still waits for.
				if root := m.sessions[0]; root.shell == nil && root.compaction == nil {
					return m.fork(cmdName, cmdArgs)
				}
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
		// Steering would put this message ahead of anything waiting for its own turn.
		s := m.cur()
		if len(s.queued) == 0 && s.phase() != phaseShell && s.command == nil && s.compaction == nil && !s.stopping() && !strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "!") {
			return m.steerCurrent(text)
		}
		s.queued = append(s.queued, text)
		if isShellPrefix(text) {
			m.composer.typedCommands = append(m.composer.typedCommands, typedCommand{text, typed})
		}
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
	m.transcript.page(res.page)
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
	m.composer.sel.clear()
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
	return m.returnToDraft(s, m.composer.takeTyped(texts...))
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

// enterAgentList keeps a draft so ↓ is never dead; a multi-row draft moves to its last row first.
func (m *FSModel) enterAgentList() bool {
	return m.composer.cursorOnLastRow() && m.switcher.enter(m.sessions, m.active, m.shellsPillShown())
}

func (m *FSModel) stopAllAgents() {
	// Ahead of the stop, as for one session. The children are dismissed below, so what waited on them
	// or was typed into them comes back in main's input too.
	m.switchSession(0)
	back := m.composer.takeTyped(m.takeBackPending(m.sessions[0])...)
	for _, s := range m.sessions[1:] {
		back = append(back, m.composer.takeTyped(m.takeBackPending(s)...)...)
		if strings.TrimSpace(s.draft.text) != "" {
			back = append(back, s.draft)
			s.draft = inputDraft{}
		}
	}
	m.returnToDraft(m.cur(), back)
	m.stopAllSessions(true)
}

// stopSession stops a turn and a child's initial task; a finished child's row is dismissed.
func (m *FSModel) stopSession(idx int) {
	if idx < 0 || idx >= len(m.sessions) {
		return
	}
	s := m.sessions[idx]
	s.abortCompaction()
	if s.dismissable() {
		// Dropped here whatever the daemon says: one that predates dismissal still lists it elsewhere.
		_ = m.sessions[0].agent.DismissSubagent(s.id)
		m.dismissSession(idx)
		return
	}
	m.dropPrompts(func(p prompt) bool { return p.session() == s.id })
	// Ahead of the stop, whose batch boundary would otherwise hand the model what goes back to the composer.
	pending := m.takeBackPending(s)
	unread := s.stopTurn(false)
	s.endShell()
	if s.id == rootSessionID {
		m.markSubagentsInterrupted(false)
	} else {
		// A child's initial task cancels apart from a user-prompted turn, so stop it regardless.
		m.sessions[0].agent.StopSubagent(s.id)
		// stopTurn already judged a turn, and a `!` or a command is the user's, so only a task is marked stopped here.
		if s.taskRunning {
			m.markSubagentInterrupted(s)
		}
	}
	// Viewed or not: an open streaming item would splice the next reply onto the interrupted one. A stopped turn's end event closes it.
	if !s.stopping() {
		m.finalizeStreamingFor(s)
	}
	m.handBack(s, unread, pending)
	m.rebuild()
}

// dismissSession drops only the row: the child stays registered for task_id follow-ups and reruns.
func (m *FSModel) dismissSession(idx int) {
	s := m.sessions[idx]
	m.dropPrompts(func(p prompt) bool { return p.session() == s.id })
	if idx == m.active {
		m.switchSession(0)
	}
	m.composer.takeTyped(s.queued...)
	delete(m.sessionByID, s.id)
	m.sessions = append(m.sessions[:idx:idx], m.sessions[idx+1:]...)
	if idx < m.active {
		m.active--
	}
	m.switcher.removed(m.sessions, m.active, idx)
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
	m.composer.typedCommands = nil
	if stopChildren {
		m.sessions[0].agent.StopAllSubagents()
		m.markSubagentsInterrupted(true)
	}
	// An explicit stop-all means the user is done with these children.
	for i := len(m.sessions) - 1; i > 0; i-- {
		m.dismissSession(i)
	}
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
	label := markStyle.Render(mark) + " " + who + " " + verdict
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
	command := resultGutter() + dimStyle.Render(textutil.Clip(sanitizeLabel(d.command), 70))
	return label + "\n" + command
}

// openSurface gives a surface the footer, taking it from the composer and the agent list.
func (m *FSModel) openSurface(s surface) {
	if m.switcher.focused {
		m.switcher.leave()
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
		err = root.DeleteSavedSession(d.sel.Id, d.worktreeRoot)
	}
	if err != nil {
		m.addNotice("Could not "+d.action+" task: "+err.Error(), errorStyle)
	}
	if !d.stay {
		m.rebuild()
		return m.openAgentCenter()
	}
	if err == nil {
		archived := "the session"
		if d.sel.Name != "" {
			archived = "“" + d.sel.Name + "”"
		}
		m.addNotice("Archived "+archived+". Open it from /resume to restore it.", dimStyle)
	}
	m.rebuild()
	return m.drainQueue(nil)
}

// archiveCurrent archives the root's session from the chat, leaving the window on a blank one in its project.
func (m FSModel) archiveCurrent() (tea.Model, tea.Cmd) {
	root := m.sessions[0].agent
	if len(root.ConversationHistory()) == 0 {
		m.addNotice("Nothing to archive yet.", dimStyle)
		m.rebuild()
		return m, nil
	}
	sel := SessionInfo{Id: root.SessionId(), Name: root.SessionLabel(), Workspace: m.sessionWorkspace}
	return m.update(agentCenterDetachMsg{action: "archive", sel: sel, stay: true})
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
	c := newAgentCenterSurface(root, m.workspace, m.banner, m.hiddenSessions)
	m.openSurface(c)
	return m, c.init()
}

// openSettings opens the Settings panel on one of its tabs, whose work it returns.
func (m *FSModel) openSettings(tab int) tea.Cmd {
	return m.openSettingsAs(tab, tabShownMsg{})
}

func (m *FSModel) openSettingsAs(tab int, shown tabShownMsg) tea.Cmd {
	s := newSettingsSurface(m.ctx, m.client, m.agent, m.sessions[0].agent, m.catalog, m.mouseOn)
	m.openSurface(s)
	return s.showAs(tab, shown)
}

func (m *FSModel) openPermissions() tea.Cmd {
	denials := m.agent.ReviewDenials()
	p := newPermissionsSurface(m.ctx, m.agent, denials, m.activeID() == rootSessionID)
	m.openSurface(p)
	if len(denials) > 0 {
		return p.show(permissionsDenied)
	}
	return p.show(permissionsAllow)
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
	// A turn that started under the picker keeps running, and the prompt goes back to the input.
	if name != "" && m.pendingPrompt.text != "" && m.cur().turnInFlight() {
		m.returnPendingPrompt()
		m.addNotice(stillWorking(m.cur()), dimStyle)
	}
	if name == "" || m.pendingPrompt.text == "" {
		m.returnPendingPrompt()
		m.rebuild()
		// Pushed from settings, the picker closes back onto it.
		if m.host.owner() != nil {
			return m, nil
		}
		return m.drainQueue(nil)
	}
	prompt, images, echo := m.pendingPrompt, m.pendingImages, m.pendingEcho
	m.pendingPrompt = promptSpec{}
	m.pendingImages = nil
	m.pendingEcho = nil
	s := m.cur()
	s.unread = echo
	turnCtx := s.beginOwnTurn(m.ctx)
	m.rebuild()
	return m, tea.Batch(m.spinner.Tick, runAgentTurn(m.agent, turnCtx, prompt, m.composer.pasteRefs(prompt.text), images, s.id))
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
		m.noteKeptSession()
		m.rebuild()
		model, cmd := m.leaveSessionPicker()
		return model, tea.Batch(clearStrayWrites(), cmd)
	}
	if err := m.handOffQueued(root); err != nil {
		m.addNotice("Failed to switch sessions: "+err.Error(), errorStyle)
		m.noteKeptSession()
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
	m.noteKeptSession()
	m.rebuild()
	model, cmd := m.leaveSessionPicker()
	return model, cmd, true
}

func (m *FSModel) noteKeptSession() {
	if branch := m.branchPick; branch != nil {
		m.addNotice("The copy was kept. Open it: "+m.resumeCommand(branch.Id), dimStyle)
		m.branchPick = nil
		return
	}
	if m.worktreePick.Id == "" {
		return
	}
	m.addNotice("The new session in "+cmp.Or(m.worktreePick.Worktree, "its worktree")+" was kept; open it with `"+host.Current().PikoCommand()+" -r "+m.worktreePick.Id+"`.", dimStyle)
	m.worktreePick = SessionInfo{}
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
		if err := root.agent.QueueMessage(root.queued[0], m.composer.pasteRefs(root.queued[0])); err != nil {
			return err
		}
		root.queued = root.queued[1:]
	}
	return nil
}

type heldSessionMsg struct {
	from    *spinnerSurface
	started bool
	err     error
}

// leaveSessionPicker starts the session a launch into the agents list or the resume picker held
// back, and opens the model picker if none is set: startup opened the resume picker instead.
func (m FSModel) leaveSessionPicker() (tea.Model, tea.Cmd) {
	// Off the update loop: creating a session takes round trips to the daemon, and the daemon's to the platform.
	if root := m.sessions[0].agent; root.HoldsSession() {
		s := newSpinnerSurface("Starting session...")
		m.openSurface(s)
		return m, s.start(func() tea.Msg {
			started, err := root.StartSession()
			return heldSessionMsg{from: s, started: started, err: err}
		})
	}
	if m.agent.Model() == "" {
		return m.openModelPicker(sessionModel)
	}
	return m.drainQueue(nil)
}

// heldSessionLanded returns to the composer once the held session started, or was refused.
func (m FSModel) heldSessionLanded(msg heldSessionMsg) (tea.Model, tea.Cmd) {
	if !m.host.close(msg.from) {
		return m, nil
	}
	if msg.err != nil {
		// The launch has its model, so the model picker has nothing to ask; the next prompt tries again.
		m.addNotice("Failed to start a session: "+msg.err.Error(), errorStyle)
		m.rebuild()
		return m.drainQueue(nil)
	}
	model, cmd := m.drainQueue(nil)
	if msg.started {
		// Init ran before the session had a model to look up.
		cmd = tea.Batch(m.sessionModelCmd(), cmd)
	}
	return model, cmd
}

func (m FSModel) paletteActive() bool {
	return m.composerActive() && m.composer.paletteTyping()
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
