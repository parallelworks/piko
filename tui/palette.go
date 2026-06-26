package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// maxPaletteRows caps how many commands the slash palette shows at once.
const maxPaletteRows = 8

// isSlashTyping reports whether the input is a slash command still being typed
// (starts with "/", no space yet), which is when the palette should show.
func isSlashTyping(input string) bool {
	return strings.HasPrefix(input, "/") &&
		!strings.ContainsAny(input, " \n\t")
}

// filteredCommands returns the commands whose name prefix-matches the partial
// slash command currently typed.
func (m Model) filteredCommands() []SlashCommandInfo {
	q := strings.ToLower(strings.TrimPrefix(m.textarea.Value(), "/"))
	out := make([]SlashCommandInfo, 0, len(m.commands))
	for _, c := range m.commands {
		if q == "" || strings.HasPrefix(c.Name, q) {
			out = append(out, c)
		}
	}
	return out
}

// paletteActive reports whether the slash palette shows and steers keys; dormant while browsing history.
func (m Model) paletteActive() bool {
	return !m.browsingHistory() && m.state == stateReady && isSlashTyping(m.textarea.Value()) && len(m.filteredCommands()) > 0
}

// paletteView renders the command palette overlay shown above the input box.
func (m Model) paletteView() string {
	cmds := m.filteredCommands()
	if len(cmds) == 0 {
		return ""
	}
	cursor := m.paletteCursor
	if cursor >= len(cmds) {
		cursor = len(cmds) - 1
	}

	// Window the list around the cursor so it never exceeds maxPaletteRows.
	start := 0
	if cursor >= maxPaletteRows {
		start = cursor - maxPaletteRows + 1
	}
	end := start + maxPaletteRows
	if end > len(cmds) {
		end = len(cmds)
	}

	nameStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("12"))
	selStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))

	var b strings.Builder
	for i := start; i < end; i++ {
		c := cmds[i]
		name := "/" + c.Name
		if i == cursor {
			b.WriteString("  " + selStyle.Render("› "+name))
		} else {
			b.WriteString("    " + nameStyle.Render(name))
		}
		b.WriteString(dimStyle.Render("  " + c.Description))
		b.WriteString("\n")
	}
	return b.String()
}
