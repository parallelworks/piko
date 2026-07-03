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
	// full width (not width-1 like the inline renderer) to let the input rules
	// span edge to edge.
	w := max(m.width, 1)
	lines := strings.Split(content, "\n")
	for i, ln := range lines {
		lines[i] = ansi.Truncate(ln, w, "")
	}
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	v.MouseMode = m.mouseMode()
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
	case stateModelSelect:
		b.WriteString(m.modelSelectView())
	case stateAllocationSelect:
		b.WriteString(m.allocationSelectView())
	case stateSessionSelect:
		b.WriteString(m.fsSessionPickerView())
	case stateAskUser:
		b.WriteString(m.fsAskModalView())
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
	case stateConfirm:
		for i, opt := range confirmOptions {
			if i == m.confirmCursor {
				b.WriteString(boldStyle.Render("> "+opt) + "\n")
			} else {
				b.WriteString(dimStyle.Render("  "+opt) + "\n")
			}
		}
	}

	if m.state == stateReady && m.showShortcuts {
		b.WriteString("\n" + shortcutsGrid(fullscreenShortcuts, m.width))
		return b.String()
	}

	if m.state == stateReady || m.state == stateStreaming || m.state == stateToolExec {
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
	header := boldStyle.Render("Select a model") + dimStyle.Render(fmt.Sprintf(" (%d/%d)", m.modelCursor+1, total))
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
	return b.String()
}

func (m FSModel) allocationSelectView() string {
	var b strings.Builder
	b.WriteString(boldStyle.Render("Select an allocation") + "\n")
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
	return b.String()
}

func (m FSModel) fsSessionPickerView() string {
	out := boldStyle.Render("Resume a session") + "\n"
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
	for i := start; i < end; i++ {
		s := m.sessionList[i]
		if i == m.sessionCursor {
			out += boldStyle.Render("> "+s.Title) + dimStyle.Render("  ·  "+s.Subtitle) + "\n"
		} else {
			out += "  " + s.Title + dimStyle.Render("  ·  "+s.Subtitle) + "\n"
		}
	}
	if end < len(m.sessionList) {
		out += dimStyle.Render("  ↓ more below") + "\n"
	}
	return out
}

func (m FSModel) fsAskModalView() string {
	var b strings.Builder
	header := m.askHeader
	if header == "" {
		header = "Question"
	}
	b.WriteString(toolNameStyle.Render(header) + "\n")
	b.WriteString(m.askQuestion + "\n\n")
	if m.askOther {
		b.WriteString(m.inputView() + "\n")
		return b.String()
	}
	for i, opt := range m.askOptions {
		b.WriteString(m.fsAskRow(i, opt.Label, m.askMultiSelect && m.askSelected[i], opt.Description))
	}
	b.WriteString(m.fsAskRow(len(m.askOptions), "Write my own answer…", false, ""))
	return b.String()
}

func (m FSModel) fsAskRow(i int, label string, checked bool, desc string) string {
	cursor := "  "
	if i == m.askCursor {
		cursor = "> "
	}
	box := ""
	if m.askMultiSelect && i < len(m.askOptions) {
		if checked {
			box = "[x] "
		} else {
			box = "[ ] "
		}
	}
	line := cursor + box + label
	if i == m.askCursor {
		line = boldStyle.Render(line)
	} else if i == len(m.askOptions) {
		line = dimStyle.Render(line)
	}
	if desc != "" {
		line += dimStyle.Render("  — " + desc)
	}
	return line + "\n"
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
	return m.inputBoxView(m.width)
}
