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

	switch msg.String() {
	case "ctrl+c":
		if m.state == stateStreaming || m.state == stateToolExec {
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
	if m.state == stateReady || m.state == stateStreaming || m.state == stateToolExec {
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
		case "pgup":
			m.vp.ScrollUp(max(m.vp.Height()/2, 1))
			m.follow = false
			return m, nil
		case "pgdown":
			m.vp.ScrollDown(max(m.vp.Height()/2, 1))
			m.follow = m.vp.AtBottom()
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
		m.recordHistory(text)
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

func (m FSModel) handleSearchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.searching = false
		m.searchQuery = ""
		m.searchMatches = nil
		m.searchIdx = 0
		m.applyOverlays()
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

func (m FSModel) handleConfirmKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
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
			m.state = stateAskUser
			m.askQuestion = "Provide feedback for the agent:"
			m.askHeader = ""
			m.askOptions = nil
			m.askMultiSelect = false
			m.askCursor = 0
			m.askSelected = map[int]bool{}
			m.askOther = true
			feedbackCh := make(chan string, 1)
			m.askResponseCh = feedbackCh
			m.textarea.SetValue("")
			m.textarea.Placeholder = "Type feedback for why this was denied..."
			m.textarea.Focus()
			go func() {
				feedback := <-feedbackCh
				if confirmCh != nil {
					confirmCh <- ConfirmResult{Allowed: false, DenyMessage: feedback}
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
	if m.askOther {
		switch msg.String() {
		case "enter":
			answer := strings.TrimSpace(m.textarea.Value())
			if answer == "" {
				return m, nil
			}
			m.submitAsk(answer)
			m.rebuild()
			return m, nil
		case "esc":
			if len(m.askOptions) > 0 {
				m.askOther = false
				m.textarea.Blur()
				return m, nil
			}
			m.submitAsk("")
			m.rebuild()
			return m, nil
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		return m, cmd
	}

	otherIdx := len(m.askOptions)
	switch msg.String() {
	case "up", "k":
		if m.askCursor > 0 {
			m.askCursor--
		}
		return m, nil
	case "down", "j":
		if m.askCursor < otherIdx {
			m.askCursor++
		}
		return m, nil
	case " ", "space":
		if m.askMultiSelect && m.askCursor < otherIdx {
			m.askSelected[m.askCursor] = !m.askSelected[m.askCursor]
		}
		return m, nil
	case "enter":
		if m.askCursor == otherIdx {
			m.askOther = true
			m.textarea.SetValue("")
			m.textarea.Placeholder = "Type your answer..."
			m.textarea.Focus()
			return m, nil
		}
		if m.askMultiSelect {
			var labels []string
			for i, opt := range m.askOptions {
				if m.askSelected[i] {
					labels = append(labels, opt.Label)
				}
			}
			if len(labels) == 0 {
				labels = append(labels, m.askOptions[m.askCursor].Label)
			}
			m.submitAsk(strings.Join(labels, ", "))
			m.rebuild()
			return m, nil
		}
		m.submitAsk(m.askOptions[m.askCursor].Label)
		m.rebuild()
		return m, nil
	case "esc":
		m.submitAsk("")
		m.rebuild()
		return m, nil
	}
	return m, nil
}

func (m *FSModel) submitAsk(answer string) {
	if m.askResponseCh != nil {
		m.askResponseCh <- answer
		m.askResponseCh = nil
	}
	m.textarea.Reset()
	m.textarea.Placeholder = "Type a message (or /help for commands)..."
	m.askOptions = nil
	m.askSelected = nil
	m.askOther = false
	m.state = stateToolExec
	echo := answer
	if echo == "" {
		echo = "(dismissed)"
	}
	m.items = append(m.items, &userItem{text: echo})
}

func (m FSModel) handleModelSelectKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	total := len(m.modelList)
	switch msg.String() {
	case "esc":
		if m.modelFilter != "" {
			m.modelFilter = ""
			m.filterModels()
			return m, nil
		}
		m.state = stateReady
		m.modelList = nil
		m.modelListAll = nil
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
	case "pgup", "ctrl+u":
		m.modelCursor = max(m.modelCursor-10, 0)
		return m, nil
	case "pgdown", "ctrl+f":
		if total == 0 {
			return m, nil
		}
		m.modelCursor = min(m.modelCursor+10, total-1)
		return m, nil
	case "home":
		m.modelCursor = 0
		return m, nil
	case "end":
		if total > 0 {
			m.modelCursor = total - 1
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

func (m FSModel) handleAllocationSelectKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.state = stateReady
		m.allocationList = nil
		// Give the deferred message back instead of dropping it: its echo is
		// already in the transcript and its images left the pending map.
		if m.pendingPrompt != "" {
			m.textarea.SetValue(m.pendingPrompt)
			m.restoreImages(m.pendingImages)
		}
		m.pendingPrompt = ""
		m.pendingImages = nil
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
		return m.drainQueue(nil)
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
