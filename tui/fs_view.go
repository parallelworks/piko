package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func (m FSModel) View() tea.View {
	if m.quitting {
		return tea.NewView("")
	}
	content := m.vp.View()
	if sticky, _ := m.stickyHeader(); sticky != "" {
		if nl := strings.IndexByte(content, '\n'); nl >= 0 {
			content = sticky + content[nl:]
		} else {
			content = sticky
		}
	}
	// relayout renders the footer each frame; fall back only on the first paint
	// before any relayout has run.
	footer := m.footerCache
	if footer == "" {
		footer, _ = m.footerView()
	}
	if footer != "" {
		content += "\n" + footer
	}
	// Guard against any single line exceeding the width, which corrupts the grid.
	// A line exactly equal to the width fits the alt-screen grid, so cap at the
	// full width to let the input rules span edge to edge.
	w := max(m.width, 1)
	lines := strings.Split(content, "\n")
	for i, ln := range lines {
		lines[i] = ansi.Truncate(ln, w, "")
	}
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	v.MouseMode = m.mouseMode()
	v.WindowTitle = "pw code"
	return v
}

// footerView renders everything below the transcript viewport: pickers, the
// input box, the permission indicator, and the status line. The returned int is
// the input box's footer-relative line offset (-1 when not drawn), for relayout.
func (m FSModel) footerView() (string, int) {
	var b strings.Builder
	inputTop := -1

	switch m.state {
	case stateLoadingAllocations:
		b.WriteString(m.spinner.View() + " Fetching allocations...\n")
	case stateLoadingModels:
		b.WriteString(m.spinner.View() + " Fetching models...\n")
	case stateLoadingPrompt:
		b.WriteString(m.spinner.View() + " Running MCP prompt...\n")
	case stateLoadingSkills:
		b.WriteString(m.spinner.View() + " Updating skills...\n")
	case stateModelSelect:
		b.WriteString(m.modelSelectView())
	case stateAllocationSelect:
		b.WriteString(m.allocationSelectView())
	case stateSessionSelect:
		if m.sessionPicker != nil {
			b.WriteString(m.sessionPicker.view(m.width, m.height))
		}
	case stateMCPSelect:
		// Lead with the accent rule so the panel reads like the other footer menus.
		// Clamp the body so a tall view (long tool list/detail) leaves the transcript some room.
		b.WriteString(panelRule(m.width) + "\n\n")
		b.WriteString(clampLines(m.mcp.view(m.lineW()), max(3, m.height-7)) + "\n")
		b.WriteString(dimStyle.Render("  "+m.mcp.hint()) + "\n")
	case stateSettings:
		b.WriteString(m.settingsView(m.width, m.height))
	case stateEffortSelect:
		b.WriteString(m.effortView(m.width))
	case stateAskUser:
		b.WriteString(m.fsAskModalView())
	case stateConfirm:
		b.WriteString(m.confirmView(m.width))
	}

	switch m.state {
	case stateReady, stateStreaming, stateToolExec:
		if m.scrolledUp() {
			b.WriteString(m.jumpToBottomView() + "\n")
		}
		if m.state == stateStreaming || m.state == stateToolExec {
			b.WriteString(m.activityView() + "\n")
		}
		if m.searching {
			b.WriteString(m.searchBarView())
		}
		if m.paletteActive() {
			b.WriteString(renderPaletteList(m.filteredCommands(), &m.palettePicker, m.width))
		} else if m.filePickerActive() {
			b.WriteString(renderFilePickerList(m.fileMatches, &m.filePicker, m.width))
		}
		b.WriteString(m.queuedView())
		if m.clearArmed {
			b.WriteString(escAgainHintView(m.width) + "\n")
		}
		inputTop = strings.Count(b.String(), "\n")
		b.WriteString(m.inputView() + "\n")
		if len(m.sessions) > 1 {
			b.WriteString(m.switcherView())
		}
	case stateShellExec:
		if m.scrolledUp() {
			b.WriteString(m.jumpToBottomView() + "\n")
		}
		b.WriteString(m.shellActivityView() + "\n")
	}

	if m.state == stateReady && m.showShortcuts {
		b.WriteString("\n" + shortcutsGrid(fullscreenShortcuts, m.width))
		return b.String(), inputTop
	}

	switch {
	case m.state == stateReady && isShellPrefix(m.textarea.Value()):
		b.WriteString(shellHintLine() + "\n")
	case m.state == stateReady || m.state == stateStreaming || m.state == stateToolExec:
		b.WriteString(m.permissionLine() + "\n")
	}
	if m.effortCurtainActive() {
		b.WriteString(m.effortWashedStatusLine())
	} else {
		b.WriteString(m.statusLine())
	}
	return b.String(), inputTop
}

const jumpPillLabel = " Jump to bottom (ctrl+end) ↓ "

// scrolledUp reports whether the transcript has left the tail, which shows the
// jump-to-bottom pill.
func (m FSModel) scrolledUp() bool {
	return !m.follow && !m.vp.AtBottom()
}

// stickyHeader returns the line to pin at the top of the transcript and the
// content-line index where its message begins (for click-to-scroll). The pin is
// the user message anchoring the top of the view; it returns ("", -1) at the top
// of the transcript or while that message is still on screen.
func (m FSModel) stickyHeader() (line string, anchor int) {
	off := m.vp.YOffset()
	owners := m.lineOwner
	if off <= 0 || len(owners) == 0 {
		return "", -1
	}
	items := m.cur().items
	// Pin the anchoring message only once its whole block is above the fold;
	// while any of its rows shows, its identity is on screen and no pin is due.
	for i := min(off, len(owners)-1); i >= 0; i-- {
		owner := owners[i]
		if owner < 0 || owner >= len(items) {
			continue
		}
		sh, ok := items[owner].(stickyHeaderer)
		if !ok {
			continue
		}
		last := i
		for last+1 < len(owners) && owners[last+1] == owner {
			last++
		}
		if last >= off {
			return "", -1
		}
		first := i
		for first > 0 && owners[first-1] == owner {
			first--
		}
		return sh.stickyLine(m.contentWidth()), first
	}
	return "", -1
}

func (m FSModel) jumpToBottomView() string {
	return strings.Repeat(" ", m.jumpPillPad()) + jumpPillStyle.Render(jumpPillLabel)
}

// jumpPillPad centers the pill; the mouse handler reuses it to hit-test clicks.
func (m FSModel) jumpPillPad() int {
	return max((m.lineW()-lipgloss.Width(jumpPillLabel))/2, 0)
}

// fsPickerRows caps how many rows a footer picker shows so the transcript above
// keeps some space.
func (m FSModel) fsPickerRows() int {
	return pickerRowBudget(m.height, 10)
}

func (m FSModel) modelSelectView() string {
	var b strings.Builder
	b.WriteString(panelRule(m.width) + "\n\n")
	b.WriteString(m.modelPickerHeader() + "\n")
	b.WriteString(searchField(m.searchFocused, m.modelPicker.filter, "Search models…", m.width) + "\n")
	if len(m.modelList) == 0 {
		if m.modelPicker.filter != "" {
			b.WriteString(dimStyle.Render(fmt.Sprintf("  No models match %q", m.modelPicker.filter)) + "\n")
		} else {
			b.WriteString(dimStyle.Render("  No models available") + "\n")
		}
		return b.String()
	}
	m.modelPicker.writeRows(&b, m.fsPickerRows(), m.width, func(itemIdx int, selected bool) string {
		return m.modelRenderItem(itemIdx, selected && !m.searchFocused)
	}, func(h string) string {
		return slashCmdStyle.Render("  " + h)
	})
	return b.String()
}

// pickerFirstRowY is the absolute screen row of the first drawn window row for a
// picker whose panel is the accent rule (1) + blank (1) + a 1-line header
// (model, allocation, session), then the bordered search box: the footer starts
// just below the viewport, then those rows.
func (m FSModel) pickerFirstRowY() int {
	return m.vp.Height() + 3 + lipgloss.Height(searchField(false, "", "", m.width))
}

func (m FSModel) allocationSelectView() string {
	var b strings.Builder
	b.WriteString(panelRule(m.width) + "\n\n")
	b.WriteString(boldStyle.Render("Select an allocation") + "\n")
	b.WriteString(searchField(m.searchFocused, m.allocationPicker.filter, "Search allocations…", m.width) + "\n")
	if len(m.allocationList) == 0 {
		if m.allocationFilter != "" {
			b.WriteString(dimStyle.Render(fmt.Sprintf("  No allocations match %q", m.allocationFilter)) + "\n")
		} else {
			b.WriteString(dimStyle.Render("  No allocations available") + "\n")
		}
		return b.String()
	}
	m.allocationPicker.writeRows(&b, m.fsPickerRows(), m.width, func(itemIdx int, selected bool) string {
		alloc := m.allocationList[itemIdx]
		usage := ""
		if alloc.Used != nil {
			usage = dimStyle.Render(fmt.Sprintf(" ($%.2f / $%.2f used)", *alloc.Used, alloc.Total))
		}
		if selected && !m.searchFocused {
			return boldStyle.Render(pickerPointer) + boldStyle.Underline(true).Render(alloc.Name) + usage
		}
		return pickerNoPointer + alloc.Name + usage
	}, nil)
	return b.String()
}

const confirmHint = "↑/↓ navigate · enter select · esc deny"

const confirmTitle = "Permission approval required"

// confirmLabelWidth is the column Reason/Command values start at, so wrapped
// lines hang under the value.
const confirmLabelWidth = 16

// confirmView keeps the whole prompt in one footer panel so transcript content
// can't wedge between its details and its options.
func (m FSModel) confirmView(width int) string {
	command := m.confirm.command
	if path, ok := strings.CutPrefix(command, "ReadFile "); ok {
		command = path
	}
	var body strings.Builder
	body.WriteString(dimStyle.Render("  Tool          ") + confirmToolLabel(m.confirm.command) + "\n")
	if m.confirm.agent != "" {
		body.WriteString(dimStyle.Render("  Agent         ") + sanitizeLabel(m.confirm.agent) + "\n")
	}
	// The mode shown must be the REQUESTING agent's (a child may be clamped
	// tighter than the viewed window), not the window the dialog happens to
	// cover. The request carries it, since the child's session row may not
	// have materialized yet.
	mode := m.confirm.mode
	if mode == "" {
		mode = m.agent.PermissionModeString()
		if s := m.sessionByID[m.confirm.session]; s != nil && s.agent != nil {
			mode = s.agent.PermissionModeString()
		}
	}
	body.WriteString(dimStyle.Render("  Mode          ") + mode + "\n")
	body.WriteString(dimStyle.Render("  Reason        ") + wrapPanelText(m.confirm.reason, width, confirmLabelWidth) + "\n")
	body.WriteString(dimStyle.Render("  Command       ") + wrapPanelText(command, width, confirmLabelWidth) + "\n")
	if n := len(m.confirmQueue); n > 0 {
		body.WriteString(dimStyle.Render(fmt.Sprintf("  (%d more request(s) waiting)", n)) + "\n")
	}
	body.WriteString("\n")
	for i, opt := range confirmOptions {
		opt = m.confirmOptionLabel(i, opt)
		if i == m.confirmPicker.cursor {
			body.WriteString(boldStyle.Render("> ") + boldStyle.Underline(true).Render(opt) + "\n")
		} else {
			body.WriteString(dimStyle.Render("  "+opt) + "\n")
		}
	}
	return panelView(confirmTitle, body.String(), confirmHint, width)
}

// confirmOptionLabel specializes the allow-directory option for an outside-
// workspace file confirm: the grant is the whole subtree for the session, so
// the dialog names the directory instead of a vague "this directory". It
// mirrors the agent's approvalRoot narrowing: directly under home (or above
// it) only the file itself is granted, and the label must promise no more.
func (m FSModel) confirmOptionLabel(i int, opt string) string {
	if i != 1 || m.confirm.reason != "file is outside the workspace" {
		return opt
	}
	for _, prefix := range []string{"ReadFile ", "WriteFile ", "EditFile "} {
		if path, ok := strings.CutPrefix(m.confirm.command, prefix); ok {
			dir := filepath.Dir(path)
			if dir == filepath.Dir(dir) {
				return "Yes, and allow " + path + " for the session"
			}
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				if dir == home || strings.HasPrefix(home+string(filepath.Separator), dir+string(filepath.Separator)) {
					return "Yes, and allow " + path + " for the session"
				}
			}
			return "Yes, and allow " + dir + " and everything under it for the session"
		}
	}
	return opt
}

func (m FSModel) fsAskModalView() string {
	return renderAskPrompt(m.askHeader, m.askQuestion, m.askOptions, m.askMultiSelect, m.askPicker.cursor, m.askSelected, m.askOther, m.inputView(), m.width)
}

// askFirstRowY is the screen row of the first ask option. renderAskPrompt writes
// a full-width rule, a blank, the wrapped header, a blank, the wrapped bold
// question, and a blank before the options — so both the header and the question
// can span several lines and the offset must track their wrapped heights.
func (m FSModel) askFirstRowY() int {
	header := m.askHeader
	if header == "" {
		header = "Question"
	}
	hHeader := lipgloss.Height(wrapPanelText(header, m.width, 0))
	hQuestion := lipgloss.Height(wrapPanelText(m.askQuestion, m.width, 0))
	return m.vp.Height() + 4 + hHeader + hQuestion
}

func (m FSModel) searchBarView() string {
	pos := ""
	if len(m.searchMatches) > 0 {
		pos = fmt.Sprintf(" (%d/%d)", m.searchIdx+1, len(m.searchMatches))
	} else if m.searchQuery != "" {
		pos = " (no matches)"
	}
	return slashCmdStyle.Render("search: ") + m.searchQuery + dimStyle.Render(pos+"  ↑/↓ next · esc close") + "\n"
}

func (m FSModel) queuedView() string {
	if len(m.cur().queued) == 0 {
		return ""
	}
	var b strings.Builder
	for _, q := range m.cur().queued {
		preview := strings.ReplaceAll(q, "\n", " ")
		b.WriteString(dimStyle.Render("  ↳ "+preview) + "\n")
	}
	return b.String()
}

// switcherView renders the agent switcher below the input: the root/main agent
// plus every subagent. `●` marks the agent you are currently inside (the active
// window), only ever emphasizing that row. While the list is focused (via ↓), a
// `›` caret marks the browse cursor — moving it does NOT switch windows until
// Enter, so the caret and the ● are distinct.
func (m FSModel) switcherView() string {
	rows := make([]string, 0, len(m.sessions))
	for i, s := range m.sessions {
		caret := " "
		if m.inAgentList && i == m.switcherCursor {
			caret = boldStyle.Render("›")
		}
		dot := toolGutterStyle.Render("○")
		if i == m.active {
			dot = toolDotStyle.Render("●")
		} else if s.taskRunning || s.events != nil {
			dot = m.runningDot()
		}
		if st, ok := agentColorStyle(s.color); ok && !s.taskRunning && s.events == nil {
			glyph := "○"
			if i == m.active {
				glyph = "●"
			}
			dot = st.Render(glyph)
		}
		name := s.name
		if i == m.active {
			name = boldStyle.Render(name) // only the window we're inside is emphasized
		} else {
			name = toolNameStyle.Render(name)
		}
		row := " " + caret + " " + dot + " " + name
		if s.agentType != "" {
			row += dimStyle.Render(" · " + sanitizeLabel(s.agentType))
		}
		if s.activity != "" {
			row += dimStyle.Render("  " + clip(sanitizeLabel(s.activity), 60))
		}
		rows = append(rows, row)
	}
	// Windowed like the pickers: rows accumulate for every child until
	// dismissed, and an unbounded footer would push the status line (and the
	// frame bottom) off-screen.
	var b strings.Builder
	maxRows := pickerRowBudget(m.height, 12)
	start := 0
	if len(rows) > maxRows {
		anchor := m.active
		if m.inAgentList {
			anchor = m.switcherCursor
		}
		start = min(max(anchor-maxRows/2, 0), len(rows)-maxRows)
	}
	end := min(start+maxRows, len(rows))
	if start > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("   ↑ %d more", start)) + "\n")
	}
	for _, row := range rows[start:end] {
		b.WriteString(row + "\n")
	}
	if hidden := len(rows) - end; hidden > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("   ↓ %d more", hidden)) + "\n")
	}
	hint := "↓ for agents"
	if m.inAgentList {
		hint = "↑/↓ select · enter view · esc input · x stop/dismiss · ctrl+x stop & clear all"
	}
	b.WriteString(dimStyle.Render("  "+hint) + "\n")
	return b.String()
}

// runningDot marks a working agent in the switcher; reduce motion swaps the
// animated spinner for the static glyph the activity line uses.
func (m FSModel) runningDot() string {
	if m.reduceMotion {
		return staticActivityGlyph
	}
	return m.spinner.View()
}

func (m FSModel) inputView() string {
	if isShellPrefix(m.textarea.Value()) {
		m.textarea.SetPromptFunc(2, shellPromptFunc)
	}
	body := m.textarea.View()
	if m.selInput && m.selShown {
		body = m.highlightInputSelection(body)
	}
	return inputBoxView(m.width, body)
}

// highlightInputSelection paints the active selection onto the rendered textarea
// rows. The selText re-match drops a stale highlight once the input is edited
// (skipped mid-drag, before selText is set) — the transcript's stale-guard.
func (m FSModel) highlightInputSelection(body string) string {
	a, b := orderCells(m.selAnchor, m.selCursor)
	if !m.selecting && selectionTextLines(m.inputContentLines(), a, b) != m.selText {
		return body
	}
	rows := strings.Split(body, "\n")
	paintSelection(rows, a, b, inputPromptWidth, func(row int) int {
		return ansi.StringWidth(ansi.Strip(rows[row]))
	})
	return strings.Join(rows, "\n")
}
