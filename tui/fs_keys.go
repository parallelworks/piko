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
		switch msg.String() {
		case "up", "ctrl+p":
			if m.paletteCursor > 0 {
				m.paletteCursor--
			}
			return m, nil
		case "down", "ctrl+n":
			if m.paletteCursor < len(cmds)-1 {
				m.paletteCursor++
			}
			return m, nil
		case "tab":
			if m.paletteCursor < len(cmds) {
				m.textarea.SetValue("/" + cmds[m.paletteCursor].Name + " ")
				m.paletteCursor = 0
			}
			return m, nil
		case "enter":
			if m.paletteCursor < len(cmds) {
				m.textarea.SetValue("/" + cmds[m.paletteCursor].Name)
				m.paletteCursor = 0
			}
		}
	}

	if m.filePickerActive() {
		switch msg.String() {
		case "up", "ctrl+p":
			if m.fileCursor > 0 {
				m.fileCursor--
			}
			return m, nil
		case "down", "ctrl+n":
			if m.fileCursor < len(m.fileMatches)-1 {
				m.fileCursor++
			}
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
		m.paletteCursor = 0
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
		if m.confirmCursor > 0 {
			m.confirmCursor--
		}
		return m, nil
	case "down", "j":
		if m.confirmCursor < len(confirmOptions)-1 {
			m.confirmCursor++
		}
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
		switch m.confirmCursor {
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
	case "esc":
		m.replyConfirm(ConfirmResult{Allowed: false})
		m.state = stateToolExec
		m.addNotice("  Denied.", dimStyle)
		m.rebuild()
		return m, nil
	}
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

	switch ev, answer := applyAskListKey(msg.String(), m.askOptions, m.askMultiSelect, &m.askCursor, m.askSelected); ev {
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
	m.askCursor = 0
	m.askOther = false
	m.askChat = false
	m.askFeedback = false
	m.textarea.Placeholder = "Type a message (or /help for commands)..."
}

func (m FSModel) handleModelSelectKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.pageTranscript(msg.String()) {
		return m, nil
	}
	total := len(m.modelList)
	switch msg.String() {
	case "esc":
		if m.modelFilter != "" {
			m.modelFilter = ""
			m.filterModels()
			return m, nil
		}
		m.modelList = nil
		m.modelListAll = nil
		if m.pickerReturn == stateSettings {
			m.enterSettings()
			return m, nil
		}
		m.state = stateReady
		m.textarea.Focus()
		return m.drainQueue(nil)
	case "up":
		if m.modelCursor > 0 {
			m.modelCursor--
		}
		return m, nil
	case "down":
		if m.modelCursor < total-1 {
			m.modelCursor++
		}
		return m, nil
	case "enter":
		if len(m.modelList) > 0 {
			selected := m.modelList[m.modelCursor]
			m.agent.SetModel(selected.ID)
			m.agent.SaveModelPreference(selected.ID)
			m.modelList = nil
			m.modelListAll = nil
			m.modelFilter = ""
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
		return m, nil
	case "backspace":
		if len(m.modelFilter) > 0 {
			m.modelFilter = m.modelFilter[:len(m.modelFilter)-1]
			m.filterModels()
		}
		return m, nil
	}

	if len(msg.String()) == 1 {
		ch := msg.String()[0]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '/' || ch == ':' || ch == '.' {
			m.modelFilter += string(ch)
			m.filterModels()
			return m, nil
		}
	}
	return m, nil
}

func (m FSModel) handleSettingsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.pageTranscript(msg.String()) {
		return m, nil
	}
	rows := m.filteredSettings()
	switch msg.String() {
	case "esc":
		if m.settingsFilter != "" {
			m.settingsFilter = ""
			m.searchFocused = true
			m.clampSettingsCursor()
			return m, nil
		}
		m.state = stateReady
		m.textarea.Focus()
		return m.drainQueue(nil)
	case "up":
		// From the top row, focus returns to the search box.
		if !m.searchFocused {
			if m.settingsCursor == 0 {
				m.searchFocused = true
			} else {
				m.settingsCursor--
			}
		}
		return m, nil
	case "down":
		if m.searchFocused {
			m.searchFocused = false
			m.settingsCursor = 0
		} else if m.settingsCursor < len(rows)-1 {
			m.settingsCursor++
		}
		return m, nil
	case "enter":
		if m.searchFocused {
			m.searchFocused = false
			m.settingsCursor = 0
			return m, nil
		}
		return m.activateSettingsRow(rows)
	case " ", "space":
		// A space types into the focused search box; on a row it toggles.
		if m.searchFocused {
			m.settingsFilter += " "
			m.clampSettingsCursor()
			return m, nil
		}
		return m.activateSettingsRow(rows)
	case "backspace":
		if m.searchFocused && m.settingsFilter != "" {
			m.settingsFilter = trimLastRune(m.settingsFilter)
			m.clampSettingsCursor()
		}
		return m, nil
	}

	// Printable runes only edit the filter while the search box has focus.
	if m.searchFocused {
		if t := typedRune(msg); t != "" {
			m.settingsFilter += t
			m.clampSettingsCursor()
		}
	}
	return m, nil
}

// activateSettingsRow applies the row under the cursor, opening a picker when the
// row is a launcher.
func (m FSModel) activateSettingsRow(rows []settingRow) (tea.Model, tea.Cmd) {
	if len(rows) == 0 || m.settingsCursor >= len(rows) {
		return m, nil
	}
	switch m.settingsActivate(rows[m.settingsCursor]) {
	case settingsOpenModel:
		return m.openModelPicker()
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
	m.settingsCursor = 0
	m.searchFocused = true
	m.state = stateSettings
	m.textarea.Blur()
}

// openModelPicker blurs the input and fetches the model list.
func (m FSModel) openModelPicker() (tea.Model, tea.Cmd) {
	m.textarea.Blur()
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
	if m.pageTranscript(msg.String()) {
		return m, nil
	}
	switch msg.String() {
	case "esc":
		m.allocationList = nil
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
	case "up", "k":
		if m.allocationCursor > 0 {
			m.allocationCursor--
		}
		return m, nil
	case "down", "j":
		if m.allocationCursor < len(m.allocationList)-1 {
			m.allocationCursor++
		}
		return m, nil
	case "enter":
		if len(m.allocationList) > 0 {
			selected := m.allocationList[m.allocationCursor]
			m.agent.SetAllocation(selected.Name)
			m.agent.SaveAllocationPreference(selected.Name)
			m.allocationList = nil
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
		return m, nil
	}
	return m, nil
}

func (m FSModel) handleSessionSelectKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.pageTranscript(msg.String()) {
		return m, nil
	}
	switch msg.String() {
	case "esc":
		m.sessionList = nil
		m.sessionCursor = 0
		return m.leaveSessionPicker()
	case "up", "k":
		if m.sessionCursor > 0 {
			m.sessionCursor--
		}
		return m, nil
	case "down", "j":
		if m.sessionCursor < len(m.sessionList)-1 {
			m.sessionCursor++
		}
		return m, nil
	case "enter":
		if len(m.sessionList) == 0 {
			return m.leaveSessionPicker()
		}
		sel := m.sessionList[m.sessionCursor]
		m.sessionList = nil
		m.sessionCursor = 0
		m.state = stateReady
		m.textarea.Focus()
		if err := m.agent.ResumeSession(sel.Id); err != nil {
			m.addNotice("Failed to resume session: "+err.Error(), errorStyle)
			m.rebuild()
			return m.drainQueue(nil)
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
		m.addNotice("⏷ Resumed session — "+sel.Title, dimStyle)
		m.seedHistory(m.agent.ConversationHistory())
		m.follow = true
		m.rebuild()
		model, cmd := m.drainQueue(nil)
		return model, tea.Batch(clearStrayWrites(), cmd)
	}
	return m, nil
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

func (m FSModel) paletteActive() bool {
	return m.state == stateReady && m.paletteTyping()
}

func (m FSModel) filePickerActive() bool {
	return m.state == stateReady && m.filePickerTyping()
}
