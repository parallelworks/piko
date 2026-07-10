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
		footer = m.footerView()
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
// input box, the permission indicator, and the status line.
func (m FSModel) footerView() string {
	var b strings.Builder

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
		b.WriteString(m.settingsView(m.settingsCursor, m.width, m.height))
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
			b.WriteString(renderPaletteList(m.filteredCommands(), m.paletteCursor))
		} else if m.filePickerActive() {
			b.WriteString(renderFilePickerList(m.fileMatches, m.fileCursor))
		}
		b.WriteString(m.queuedView())
		if m.clearArmed {
			b.WriteString(escAgainHintView(m.width) + "\n")
		}
		b.WriteString(m.inputView() + "\n")
	case stateShellExec:
		if m.scrolledUp() {
			b.WriteString(m.jumpToBottomView() + "\n")
		}
		b.WriteString(m.shellActivityView() + "\n")
	}

	if m.state == stateReady && m.showShortcuts {
		b.WriteString("\n" + shortcutsGrid(fullscreenShortcuts, m.width))
		return b.String()
	}

	switch {
	case m.state == stateReady && isShellPrefix(m.textarea.Value()):
		b.WriteString(shellHintLine() + "\n")
	case m.state == stateReady || m.state == stateStreaming || m.state == stateToolExec:
		b.WriteString(m.permissionLine() + "\n")
	}
	b.WriteString(m.statusLine())
	return b.String()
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
	total := len(m.modelList)
	header := panelHeader("Select a model", m.width) + dimStyle.Render(fmt.Sprintf(" (%d/%d)", m.modelCursor+1, total))
	if m.modelFilter != "" {
		header += "  " + slashCmdStyle.Render("filter: "+m.modelFilter)
	}
	var b strings.Builder
	b.WriteString(header + "\n")

	maxVisible := m.fsPickerRows()
	start := max(m.modelCursor-maxVisible/2, 0)
	end := start + maxVisible
	if end > total {
		end = total
		start = max(end-maxVisible, 0)
	}
	if start > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("  ↑ %d more above", start)) + "\n")
	}
	for i := start; i < end; i++ {
		model := m.modelList[i]
		name := model.ID
		if model.Name != nil && *model.Name != "" && *model.Name != model.ID {
			name = *model.Name + dimStyle.Render(" ("+model.ID+")")
		}
		if i == m.modelCursor {
			b.WriteString(boldStyle.Render("> "+name) + "\n")
		} else {
			b.WriteString("  " + name + "\n")
		}
	}
	if end < total {
		b.WriteString(dimStyle.Render(fmt.Sprintf("  ↓ %d more below", total-end)) + "\n")
	}
	b.WriteString(dimStyle.Render("  type to filter · ↑/↓ select · enter · esc") + "\n")
	return b.String()
}

func (m FSModel) allocationSelectView() string {
	var b strings.Builder
	b.WriteString(panelHeader("Select an allocation", m.width) + "\n")
	for i, alloc := range m.allocationList {
		usage := ""
		if alloc.Used != nil {
			usage = dimStyle.Render(fmt.Sprintf(" ($%.2f / $%.2f used)", *alloc.Used, alloc.Total))
		}
		name := alloc.Name + usage
		if i == m.allocationCursor {
			b.WriteString(boldStyle.Render("> "+name) + "\n")
		} else {
			b.WriteString("  " + name + "\n")
		}
	}
	b.WriteString(dimStyle.Render("  ↑/↓ navigate · enter select · esc cancel") + "\n")
	return b.String()
}

func (m FSModel) fsSessionPickerView() string {
	out := panelHeader("Resume a session", m.width) + "\n"
	if len(m.sessionList) == 0 {
		return out + dimStyle.Render("  No saved sessions. Press esc to go back.") + "\n"
	}
	maxVisible := m.fsPickerRows()
	start := max(m.sessionCursor-maxVisible/2, 0)
	end := start + maxVisible
	if end > len(m.sessionList) {
		end = len(m.sessionList)
		start = max(end-maxVisible, 0)
	}
	if start > 0 {
		out += dimStyle.Render("  ↑ more above") + "\n"
	}
	var sb strings.Builder
	for i := start; i < end; i++ {
		s := m.sessionList[i]
		if i == m.sessionCursor {
			sb.WriteString(boldStyle.Render("> "+s.Title) + dimStyle.Render("  ·  "+s.Subtitle) + "\n")
		} else {
			sb.WriteString("  " + s.Title + dimStyle.Render("  ·  "+s.Subtitle) + "\n")
		}
	}
	out += sb.String()
	if end < len(m.sessionList) {
		out += dimStyle.Render("  ↓ more below") + "\n"
	}
	out += dimStyle.Render("  ↑/↓ navigate · enter resume · esc cancel") + "\n"
	return out
}

const confirmHint = "↑/↓ navigate · enter select · esc deny"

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
	body.WriteString(dimStyle.Render("  Reason        ") + m.confirmReason + "\n")
	body.WriteString(dimStyle.Render("  Command       ") + command + "\n")
	body.WriteString("\n")
	for i, opt := range confirmOptions {
		if i == m.confirmCursor {
			body.WriteString(boldStyle.Render("> "+opt) + "\n")
		} else {
			body.WriteString(dimStyle.Render("  "+opt) + "\n")
		}
	}
	return panelView("Permission approval required", body.String(), confirmHint, width)
}

func (m FSModel) fsAskModalView() string {
	return renderAskPrompt(m.askHeader, m.askQuestion, m.askOptions, m.askMultiSelect, m.askCursor, m.askSelected, m.askOther, m.inputView(), m.width)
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
	return m.inputBoxView(m.width)
}
