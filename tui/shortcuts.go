package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// shortcutHint is the single collapsed keybinding hint shown at an empty prompt;
// pressing ? expands the full grid.
const shortcutHint = "? for shortcuts"

// shortcut is one key → action row in the ? shortcuts grid.
type shortcut struct {
	keys string
	desc string
}

// inlineShortcuts lists the keys the inline renderer binds. Slash commands are
// left out — / for commands and the input placeholder already cover them.
var inlineShortcuts = []shortcut{
	{"/", "for commands"},
	{"@", "for file paths"},
	{"shift+enter", "for newline"},
	{"↑/↓", "for history"},
	{"shift+tab", "to cycle mode"},
	{"ctrl+l", "to clear screen"},
	{"esc", "to clear input"},
	{"ctrl+v", "to paste images"},
}

// fullscreenShortcuts adds the scrollback controls only the full-screen renderer binds.
var fullscreenShortcuts = []shortcut{
	{"/", "for commands"},
	{"@", "for file paths"},
	{"shift+enter", "for newline"},
	{"↑/↓", "for history"},
	{"shift+tab", "to cycle mode"},
	{"ctrl+l", "to clear screen"},
	{"esc", "to clear input"},
	{"ctrl+o", "to expand tools"},
	{"ctrl+r", "to follow output"},
	{"ctrl+f", "to search"},
	{"ctrl+v", "to paste images"},
}

// shortcutsGrid lays the shortcuts out column-major into up to three columns that
// fit width, each column snug to its widest entry.
func shortcutsGrid(list []shortcut, width int) string {
	if len(list) == 0 {
		return ""
	}
	keyStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("7"))
	cells := make([]string, len(list))
	widths := make([]int, len(list))
	maxCell := 0
	for i, s := range list {
		cells[i] = keyStyle.Render(s.keys) + " " + dimStyle.Render(s.desc)
		widths[i] = lipgloss.Width(cells[i])
		maxCell = max(maxCell, widths[i])
	}

	const gutter = 3
	cols := max(min((width+gutter)/(maxCell+gutter), 3), 1)
	cols = min(cols, len(list))
	rows := (len(list) + cols - 1) / cols

	colW := make([]int, cols)
	for c := range cols {
		for r := range rows {
			if idx := c*rows + r; idx < len(list) {
				colW[c] = max(colW[c], widths[idx])
			}
		}
	}

	var b strings.Builder
	for r := range rows {
		for c := range cols {
			idx := c*rows + r
			if idx >= len(list) {
				break
			}
			b.WriteString(cells[idx])
			if (c+1)*rows+r < len(list) { // another column follows on this row
				b.WriteString(strings.Repeat(" ", colW[c]-widths[idx]+gutter))
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
