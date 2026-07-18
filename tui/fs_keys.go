package tui

import (
	"context"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/ai/chats"
)

func (m FSModel) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.String() != "ctrl+c" {
		m.exitArmed = false
	}
	if msg.String() != "esc" {
		m.clearArmed = false
	}
	m.copyNote = "" // a transient copy confirmation clears on the next keystroke

	if m.searching {
		return m.handleSearchKey(msg)
	}

	// Esc or ctrl+c cancels an in-flight MCP prompt fetch; the generation bump
	// makes the late result a no-op.
	if m.state == stateLoadingPrompt && (msg.String() == "esc" || msg.String() == "ctrl+c") {
		m.mcpPromptGen++
		m.state = stateReady
		m.textarea.Focus()
		m.addNotice("  (mcp prompt cancelled)", dimStyle)
		m.rebuild()
		return m.drainQueue(nil)
	}

	switch msg.String() {
	case "ctrl+c":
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
			m.replyConfirm(ConfirmResult{Allowed: false})
			return m.interruptTurn()
		}
		if m.state == stateReady {
			if strings.TrimSpace(m.textarea.Value()) != "" {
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
		m.releaseTurn()
		m.quitting = true
		return m, tea.Quit
	}

	if m.state == stateConfirm {
		return m.handleConfirmKey(msg)
	}
	if m.state == stateModelSelect {
		return m.handleModelSelectKey(msg)
	}
	if m.state == stateAllocationSelect {
		return m.handleAllocationSelectKey(msg)
	}
	if m.state == stateSessionSelect {
		return m.handleSessionSelectKey(msg)
	}
	if m.state == stateMCPSelect {
		return m.handleMCPSelectKey(msg)
	}
	if m.state == stateSettings {
		return m.handleSettingsKey(msg)
	}
	if m.state == stateAskUser {
		return m.handleAskKey(msg)
	}

	if m.paletteActive() {
		cmds := m.filteredCommands()
		m.palettePicker.setRows(len(cmds), func(int) string { return "" })
		switch msg.String() {
		case "up", "ctrl+p":
			m.palettePicker.moveUp()
			m.palettePicker.followCursor(maxPaletteRows)
			return m, nil
		case "down", "ctrl+n":
			m.palettePicker.moveDown()
			m.palettePicker.followCursor(maxPaletteRows)
			return m, nil
		case "pgup", "pgdown":
			m.palettePicker.page(msg.String(), maxPaletteRows)
			return m, nil
		case "tab":
			if m.palettePicker.cursor < len(cmds) {
				m.textarea.SetValue("/" + cmds[m.palettePicker.cursor].Name + " ")
				m.palettePicker.cursor = 0
			}
			return m, nil
		case "enter":
			if m.palettePicker.cursor < len(cmds) {
				m.textarea.SetValue("/" + cmds[m.palettePicker.cursor].Name)
				m.palettePicker.cursor = 0
			}
		}
	}

	if m.filePickerActive() {
		m.filePicker.setRows(len(m.fileMatches), func(int) string { return "" })
		switch msg.String() {
		case "up", "ctrl+p":
			m.filePicker.moveUp()
			m.filePicker.followCursor(maxFileRows)
			return m, nil
		case "down", "ctrl+n":
			m.filePicker.moveDown()
			m.filePicker.followCursor(maxFileRows)
			return m, nil
		case "pgup", "pgdown":
			m.filePicker.page(msg.String(), maxFileRows)
			return m, nil
		case "tab", "enter":
			m.insertFileSelection()
			return m, nil
		}
	}

	// Full-screen transcript controls, only in the interactive states.
	if m.state == stateReady || m.state == stateStreaming || m.state == stateToolExec || m.state == stateShellExec {
		if m.pageTranscript(msg.String()) {
			return m, nil
		}
		switch msg.String() {
		case "ctrl+r":
			m.follow = !m.follow
			if m.follow {
				m.vp.GotoBottom()
			}
			return m, nil
		case "ctrl+o":
			if m.lastTool != nil {
				m.lastTool.collapsed = !m.lastTool.collapsed
				m.rebuild()
			}
			return m, nil
		case "ctrl+f":
			m.searching = true
			m.searchQuery = ""
			m.searchMatches = nil
			m.searchIdx = 0
			return m, nil
		case "ctrl+end":
			// Only while scrolled up; at the tail the textarea keeps its
			// input-end binding.
			if m.scrolledUp() {
				m.follow = true
				m.vp.GotoBottom()
				return m, nil
			}
		case "ctrl+home":
			// Mirror of ctrl+end: at the top the textarea keeps its
			// input-begin binding.
			if !m.vp.AtTop() {
				m.follow = false
				m.vp.GotoTop()
				return m, nil
			}
		}
	}

	switch msg.String() {
	case "esc":
		if m.showShortcuts {
			m.showShortcuts = false
			return m, nil
		}
		switch m.state {
		case stateReady:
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

	case "ctrl+d":
		if m.state != stateReady {
			return m, nil
		}
		if m.textarea.Value() == "" {
			m.quitting = true
			return m, tea.Quit
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		m.refreshFileMatches()
		return m, cmd

	case "ctrl+l":
		return m, tea.ClearScreen

	case "ctrl+v":
		// Intercepts the textarea's text-paste binding to also handle images;
		// pasteImageCmd falls back to the text clipboard itself.
		switch m.state {
		case stateReady, stateStreaming, stateToolExec:
			return m, pasteImageCmd()
		}
		return m, nil

	case "shift+tab":
		// New mode applies to the next tool decision, not the in-flight tool.
		switch m.state {
		case stateReady, stateStreaming, stateToolExec:
			m.agent.CyclePermissionMode()
		}
		return m, nil

	case "?":
		// At an empty prompt ? opens the shortcuts grid; with text it's a literal
		// character, so fall through to the textarea.
		if m.state == stateReady && strings.TrimSpace(m.textarea.Value()) == "" {
			m.showShortcuts = !m.showShortcuts
			return m, nil
		}

	case "enter":
		text := strings.TrimSpace(m.textarea.Value())
		if text == "" {
			return m, nil
		}
		if !isAuthSlashCommand(text) {
			m.recordHistory(text)
		}
		m.textarea.Reset()
		if m.state == stateStreaming || m.state == stateToolExec {
			m.queued = append(m.queued, text)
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
		}
		m.palettePicker.setFilter("")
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
		m.refreshFileMatches()
		if nm, c := m.maybeStartAuthPromptFromInput(); c != nil {
			return nm, c
		}
		return m, cmd
	case stateStreaming, stateToolExec:
		if msg.String() == "up" && len(m.queued) > 0 && strings.TrimSpace(m.textarea.Value()) == "" {
			m.textarea.SetValue(m.queued[len(m.queued)-1])
			m.queued = m.queued[:len(m.queued)-1]
			return m, nil
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		return m, cmd
	}

	return m, nil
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
		return m.confirmSelection()
	case "esc":
		m.replyConfirm(ConfirmResult{Allowed: false})
		m.state = stateToolExec
		m.addNotice("  Denied.", dimStyle)
		m.rebuild()
		return m, nil
	}
	return m, nil
}

// confirmSelection applies the permission option at the picker cursor, shared by
// the Enter key and a picker click.
func (m FSModel) confirmSelection() (tea.Model, tea.Cmd) {
	switch m.confirmPicker.cursor {
	case 0:
		m.replyConfirm(ConfirmResult{Allowed: true})
		m.state = stateToolExec
		m.addNotice("  Approved.", successStyle)
	case 1:
		m.replyConfirm(ConfirmResult{Allowed: true, AllowDir: true})
		m.state = stateToolExec
		m.addNotice("  Approved (directory whitelisted for session).", successStyle)
	case 2:
		m.replyConfirm(ConfirmResult{Allowed: false})
		m.state = stateToolExec
		m.addNotice("  Denied.", dimStyle)
	case 3:
		confirmCh := m.confirmCh
		m.confirmCh = nil
		m.resetAsk()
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
	}
	m.rebuild()
	return m, nil
}

func (m *FSModel) replyConfirm(r ConfirmResult) {
	if m.confirmCh != nil {
		m.confirmCh <- r
		m.confirmCh = nil
	}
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
			return m, nil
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
		return m, nil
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
		return m, nil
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
		return m, nil
	}
	if m.askOther {
		// Discard the partial answer; a draft typed before the question appeared
		// only exists in list mode, where the box is untouched.
		m.textarea.Reset()
	}
	m.resetAsk()
	return m.interruptTurn()
}

func (m *FSModel) submitAsk(answer AskAnswer) {
	if m.askResponseCh != nil {
		m.askResponseCh <- answer
		m.askResponseCh = nil
	}
	feedback := m.askFeedback
	question := m.askQuestion
	m.textarea.Reset()
	m.resetAsk()
	m.state = stateToolExec
	// Feedback and free-text "discuss" replies read as ordinary user turns; only a
	// direct answer to a structured question gets the question→answer block.
	if feedback || answer.Chat {
		echo := answer.Text
		if echo == "" {
			echo = "(dismissed)"
		}
		m.items = append(m.items, &userItem{text: echo})
		return
	}
	m.items = append(m.items, &askAnswerItem{question: question, answer: answer.Text})
}

func (m *FSModel) resetAsk() {
	m.askResponseCh = nil
	m.askOptions = nil
	m.askSelected = nil
	m.askPicker = picker{}
	m.askOther = false
	m.askChat = false
	m.askFeedback = false
	m.textarea.Placeholder = "Type a message (or /help for commands)..."
}

func (m FSModel) handleModelSelectKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.modelPicker.page(msg.String(), m.fsPickerRows()) {
		m.searchFocused = false
		return m, nil
	}
	switch msg.String() {
	case "esc":
		if m.modelPicker.filter != "" {
			return m.applyModelFilter(""), nil
		}
		m.modelList = nil
		m.modelListAll = nil
		m.modelPicker = picker{}
		if m.pickerReturn == stateSettings {
			m.enterSettings()
			return m, nil
		}
		m.state = stateReady
		m.textarea.Focus()
		return m.drainQueue(nil)
	case "ctrl+r":
		return m.openModelPicker(true)
	case "up":
		if m.searchFocused {
			return m, nil
		}
		if m.modelPicker.cursor == 0 {
			m.searchFocused = true
		} else {
			m.modelPicker.moveUp()
			m.modelPicker.followCursor(m.fsPickerRows())
		}
		return m, nil
	case "down":
		if m.searchFocused {
			m.searchFocused = false
			return m, nil
		}
		m.modelPicker.moveDown()
		m.modelPicker.followCursor(m.fsPickerRows())
		return m, nil
	case "enter":
		if m.searchFocused {
			m.searchFocused = false
			return m, nil
		}
		return m.confirmModelSelectionFS()
	case "backspace":
		if m.modelPicker.filter != "" {
			return m.applyModelFilter(trimLastRune(m.modelPicker.filter)), nil
		}
		return m, nil
	}

	if t := typedRune(msg); t != "" {
		return m.applyModelFilter(m.modelPicker.filter + t), nil
	}
	return m, nil
}

// applyModelFilter sets the type-ahead text, re-runs the filter, and resets the
// picker to the top of the narrowed list so the best matches are in view.
func (m FSModel) applyModelFilter(filter string) FSModel {
	m.modelPicker.setFilter(filter)
	m.filterModels()
	return m
}

// confirmModelSelectionFS applies the model at the picker cursor and advances,
// shared by the Enter key and a picker click so both select and confirm identically.
func (m FSModel) confirmModelSelectionFS() (tea.Model, tea.Cmd) {
	if m.modelPicker.cursor < 0 || m.modelPicker.cursor >= len(m.modelList) {
		return m, nil
	}
	selected := m.modelList[m.modelPicker.cursor]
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

func (m FSModel) handleSettingsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.settingsPicker.page(msg.String(), settingsMaxRows(m.height)) {
		m.searchFocused = false
		return m, nil
	}
	rows := m.filteredSettings()
	switch msg.String() {
	case "esc":
		if m.settingsFilter != "" {
			m.settingsFilter = ""
			m.refreshSettingsRows()
			return m, nil
		}
		m.state = stateReady
		m.textarea.Focus()
		return m.drainQueue(nil)
	case "up":
		if m.searchFocused {
			return m, nil
		}
		if m.settingsPicker.cursor == 0 {
			m.searchFocused = true
		} else {
			m.settingsPicker.moveUp()
			m.settingsPicker.followCursor(settingsMaxRows(m.height))
		}
		return m, nil
	case "down":
		if m.searchFocused {
			m.searchFocused = false
			return m, nil
		}
		m.settingsPicker.moveDown()
		m.settingsPicker.followCursor(settingsMaxRows(m.height))
		return m, nil
	case "enter":
		if m.searchFocused {
			m.searchFocused = false
			return m, nil
		}
		return m.activateSettingsRow(rows)
	case "backspace":
		if m.settingsFilter != "" {
			m.settingsFilter = trimLastRune(m.settingsFilter)
			m.refreshSettingsRows()
		}
		return m, nil
	}

	if t := typedRune(msg); t != "" {
		m.settingsFilter += t
		m.refreshSettingsRows()
	}
	return m, nil
}

// activateSettingsRow applies the row under the cursor, opening a picker when the
// row is a launcher.
func (m FSModel) activateSettingsRow(rows []settingRow) (tea.Model, tea.Cmd) {
	if len(rows) == 0 || m.settingsPicker.cursor >= len(rows) {
		return m, nil
	}
	switch m.settingsActivate(rows[m.settingsPicker.cursor]) {
	case settingsOpenModel:
		return m.openModelPicker(false)
	case settingsOpenAllocation:
		return m.openAllocationPicker()
	case settingsSyncFollow:
		m.follow = m.agent.AutoScrollEnabled()
		if m.follow {
			m.vp.GotoBottom()
		}
	}
	// Toggling attribution rebuilds the system prompt, which shells out to git.
	return m, clearStrayWrites()
}

// enterSettings opens the settings menu with a fresh, unfiltered view.
func (m *FSModel) enterSettings() {
	m.pickerReturn = stateReady
	m.settingsFilter = ""
	m.settingsPicker = picker{}
	m.refreshSettingsRows()
	m.searchFocused = false
	m.state = stateSettings
	m.textarea.Blur()
}

// openModelPicker blurs the input and shows the model list. A cached list (from a
// prior fetch this session) is reused to avoid a refetch; pass force to bypass.
func (m FSModel) openModelPicker(force bool) (tea.Model, tea.Cmd) {
	m.textarea.Blur()
	if !force && m.modelsCache != nil {
		m.modelListAll = sortModelsByProvider(m.modelsCache)
		m.modelPicker = picker{}
		m.filterModels()
		m.searchFocused = false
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
	return m, authPromptCmd(m.agent)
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
	return m, authPromptCmd(m.agent)
}

func isAuthSlashCommand(text string) bool {
	text = strings.TrimSpace(text)
	return text == "/auth" || strings.HasPrefix(text, "/auth ")
}

func (m FSModel) handleAllocationSelectKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.allocationPicker.page(msg.String(), m.fsPickerRows()) {
		m.searchFocused = false
		return m, nil
	}
	switch msg.String() {
	case "esc":
		if m.allocationFilter != "" {
			return m.applyAllocationFilter(""), nil
		}
		m.allocationList = nil
		m.allocationListAll = nil
		// Give the deferred message back instead of dropping it: its echo is
		// already in the transcript and its images left the pending map.
		if m.pendingPrompt != "" {
			m.textarea.SetValue(m.pendingPrompt)
			m.restoreImages(m.pendingImages)
		}
		m.pendingPrompt = ""
		m.pendingImages = nil
		if m.pickerReturn == stateSettings {
			m.enterSettings()
			return m, nil
		}
		m.state = stateReady
		m.textarea.Focus()
		return m.drainQueue(nil)
	case "up":
		if m.searchFocused {
			return m, nil
		}
		if m.allocationPicker.cursor == 0 {
			m.searchFocused = true
		} else {
			m.allocationPicker.moveUp()
			m.allocationPicker.followCursor(m.fsPickerRows())
		}
		return m, nil
	case "down":
		if m.searchFocused {
			m.searchFocused = false
			return m, nil
		}
		m.allocationPicker.moveDown()
		m.allocationPicker.followCursor(m.fsPickerRows())
		return m, nil
	case "enter":
		if m.searchFocused {
			m.searchFocused = false
			return m, nil
		}
		return m.confirmAllocationSelection()
	case "backspace":
		if m.allocationFilter != "" {
			return m.applyAllocationFilter(trimLastRune(m.allocationFilter)), nil
		}
		return m, nil
	}
	if t := typedRune(msg); t != "" {
		return m.applyAllocationFilter(m.allocationFilter + t), nil
	}
	return m, nil
}

// applyAllocationFilter sets the filter text and re-runs the allocation filter.
func (m FSModel) applyAllocationFilter(filter string) FSModel {
	m.allocationFilter = filter
	m.allocationPicker.setFilter(filter)
	m.filterAllocations()
	return m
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

	if m.pendingPrompt != "" {
		prompt := m.pendingPrompt
		images := m.pendingImages
		m.pendingPrompt = ""
		m.pendingImages = nil
		m.textarea.Blur()
		m.state = stateStreaming
		turnCtx, cancel := context.WithCancel(m.ctx)
		m.cancelTurn = cancel
		m.rebuild()
		return m, tea.Batch(m.spinner.Tick, runAgentTurn(m.agent, turnCtx, prompt, images))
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

func (m FSModel) handleSessionSelectKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	p := m.sessionPicker
	if p == nil {
		return m.leaveSessionPicker()
	}
	// The preview peek owns every key (including scroll) while it is open.
	if p.previewing {
		return m.handleSessionPreviewKey(msg)
	}
	if p.page(msg.String(), m.fsPickerRows()) {
		m.searchFocused = false
		return m, nil
	}
	budget := p.rowBudget(m.height)
	switch msg.String() {
	case "esc":
		// First esc clears an active query; a second (empty) esc leaves the picker.
		if p.filter != "" {
			p.clearSearch()
			return m, nil
		}
		return m.leaveSessionPicker()
	case "up", "ctrl+p":
		p.focusUp()
		p.followCursor(budget)
		return m, nil
	case "down", "ctrl+n":
		p.focusDown()
		p.followCursor(budget)
		return m, nil
	case "tab":
		p.cycleFocus(false)
		return m, nil
	case "shift+tab":
		p.cycleFocus(true)
		return m, nil
	case "ctrl+o":
		p.toggleDensity()
		p.followCursor(budget)
		return m, nil
	case "ctrl+e":
		p.expanded = !p.expanded
		p.followCursor(budget)
		return m, nil
	case "ctrl+t":
		return m.openSessionPreview()
	case "enter":
		sel, ok := p.selected()
		if !ok {
			return m.leaveSessionPicker()
		}
		return m.resumeSelected(sel)
	}
	if p.focus == focusSearch {
		switch msg.String() {
		case "backspace":
			p.backspaceQuery()
		default:
			if r := typedRune(msg); r != "" {
				p.editQuery(r)
			}
		}
		return m, nil
	}
	switch msg.String() {
	case "left", "right":
		p.changeOption()
		return m, nil
	case "backspace":
		p.backspaceQuery()
		return m, nil
	}
	// Typing filters in place without moving focus to the search box.
	if r := typedRune(msg); r != "" {
		p.editQuery(r)
	}
	return m, nil
}

// resumeSelected loads the chosen session into the agent and redraws the transcript.
func (m FSModel) resumeSelected(sel SessionInfo) (tea.Model, tea.Cmd) {
	m.sessionPicker = nil
	m.state = stateReady
	m.textarea.Focus()
	if err := m.agent.ResumeSession(sel.Id); err != nil {
		m.addNotice("Failed to resume session: "+err.Error(), errorStyle)
		m.rebuild()
		model, cmd := m.drainQueue(nil)
		return model, tea.Batch(clearStrayWrites(), cmd)
	}
	m.inputHistory = seedFromConversation(m.inputHistory, m.agent.ConversationHistory())
	m.historyIdx = len(m.inputHistory)
	// Pending pastes belong to the previous session; drop them so recalled
	// prompts can't attach them into this one.
	m.resetImages()
	m.seedImageCounter(m.agent.ConversationHistory())
	m.clearSelection()
	m.items = nil
	if m.banner != "" {
		m.items = append(m.items, &bannerItem{text: m.banner})
	}
	m.addNotice("⏷ Resumed session — "+sel.Title(), dimStyle)
	m.seedHistory(m.agent.ConversationHistory())
	m.follow = true
	m.rebuild()
	return m.drainQueue(nil)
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
	items, err := m.agent.SessionHistory(sel.Id)
	p.previewItems = items
	p.previewErr = err != nil
	p.previewBanner = m.banner
	p.previewModel = sel.Model
	if p.previewModel == "" {
		// A resume keeps the current model when the session stored none; match it.
		p.previewModel = m.agent.Model()
	}
	p.previewLines = nil
	p.previewWidth = 0
	p.previewTitle = sel.Title()
	p.previewScroll = 0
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

func (m FSModel) filePickerActive() bool {
	return m.state == stateReady && m.filePickerTyping()
}
