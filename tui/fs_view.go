package tui

import (
	"fmt"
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
	case stateModelSelect:
		b.WriteString(m.modelSelectView())
	case stateAllocationSelect:
		b.WriteString(m.allocationSelectView())
	case stateSessionSelect:
		b.WriteString(m.fsSessionPickerView())
	case stateMCPSelect:
		// Lead with the accent rule so the panel reads like the other footer menus.
		// Clamp the body so a tall view (long tool list/detail) leaves the transcript some room.
		b.WriteString(panelRule(m.width) + "\n\n")
		b.WriteString(clampLines(m.mcp.view(m.lineW()), max(3, m.height-7)) + "\n")
		b.WriteString(dimStyle.Render("  "+m.mcp.hint()) + "\n")
	case stateSettings:
		b.WriteString(m.settingsView(m.width, m.height))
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
	b.WriteString(m.statusLine())
	return b.String(), inputTop
}

const jumpPillLabel = " Jump to bottom (ctrl+end) ↓ "

// scrolledUp reports whether the transcript has left the tail, which shows the
// jump-to-bottom pill.
func (m FSModel) scrolledUp() bool {
	return !m.follow && !m.vp.AtBottom()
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
	if m.height <= 0 {
		return 12
	}
	return max(min(m.height-10, 15), 3)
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

// sessionTitleWidth caps the session preview so the model and timestamp
// subtitle stays visible on the same row.
const sessionTitleWidth = 40

func (m FSModel) fsSessionPickerView() string {
	var b strings.Builder
	b.WriteString(panelRule(m.width) + "\n\n")
	b.WriteString(boldStyle.Render("Resume a session") + "\n")
	b.WriteString(searchField(m.searchFocused, m.sessionPicker.filter, "Search sessions…", m.width) + "\n")
	if len(m.sessionList) == 0 {
		if m.sessionFilter != "" {
			b.WriteString(dimStyle.Render(fmt.Sprintf("  No sessions match %q", m.sessionFilter)) + "\n")
		} else {
			b.WriteString(dimStyle.Render("  No saved sessions. Press esc to go back.") + "\n")
		}
		return b.String()
	}
	m.sessionPicker.writeRows(&b, m.fsPickerRows(), m.width, func(itemIdx int, selected bool) string {
		s := m.sessionList[itemIdx]
		title := ansi.Truncate(s.Title, sessionTitleWidth, "…")
		if selected && !m.searchFocused {
			return boldStyle.Render(pickerPointer) + boldStyle.Underline(true).Render(title) + dimStyle.Render("  ·  "+s.Subtitle)
		}
		return pickerNoPointer + title + dimStyle.Render("  ·  "+s.Subtitle)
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
	command := m.confirmCommand
	if path, ok := strings.CutPrefix(command, "ReadFile "); ok {
		command = path
	}
	var body strings.Builder
	body.WriteString(dimStyle.Render("  Tool          ") + confirmToolLabel(m.confirmCommand) + "\n")
	body.WriteString(dimStyle.Render("  Mode          ") + m.agent.PermissionModeString() + "\n")
	body.WriteString(dimStyle.Render("  Reason        ") + wrapPanelText(m.confirmReason, width, confirmLabelWidth) + "\n")
	body.WriteString(dimStyle.Render("  Command       ") + wrapPanelText(command, width, confirmLabelWidth) + "\n")
	body.WriteString("\n")
	for i, opt := range confirmOptions {
		if i == m.confirmPicker.cursor {
			body.WriteString(boldStyle.Render("> ") + boldStyle.Underline(true).Render(opt) + "\n")
		} else {
			body.WriteString(dimStyle.Render("  "+opt) + "\n")
		}
	}
	return panelView(confirmTitle, body.String(), confirmHint, width)
}

// confirmFirstRowY is the screen row of the first confirm option: panelHeader
// (rule + blank + the wrapped title), the Tool and Mode lines, the wrapped
// Reason and Command, then a blank spacer — Reason and Command wrap, so the
// offset must track their heights, not a fixed count.
func (m FSModel) confirmFirstRowY() int {
	command := m.confirmCommand
	if path, ok := strings.CutPrefix(command, "ReadFile "); ok {
		command = path
	}
	hTitle := lipgloss.Height(wrapPanelText(confirmTitle, m.width, 0))
	hReason := lipgloss.Height(wrapPanelText(m.confirmReason, m.width, confirmLabelWidth))
	hCommand := lipgloss.Height(wrapPanelText(command, m.width, confirmLabelWidth))
	return m.vp.Height() + 2 + hTitle + 2 + hReason + hCommand + 1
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
	if len(m.queued) == 0 {
		return ""
	}
	var b strings.Builder
	for _, q := range m.queued {
		preview := strings.ReplaceAll(q, "\n", " ")
		b.WriteString(dimStyle.Render("  ↳ "+preview) + "\n")
	}
	return b.String()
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
