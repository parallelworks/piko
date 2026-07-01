package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// maxPaletteRows caps how many commands the slash palette shows at once.
const maxPaletteRows = 8

// isSlashTyping reports whether the input is a slash command still being typed
// (starts with "/", no space yet), which is when the palette should show.
func isSlashTyping(input string) bool {
	return strings.HasPrefix(input, "/") &&
		!strings.ContainsAny(input, " \n\t")
}

// filterCommands returns the commands whose name prefix-matches the partial
// slash command in value (a leading "/" is stripped).
func filterCommands(cmds []SlashCommandInfo, value string) []SlashCommandInfo {
	q := strings.ToLower(strings.TrimPrefix(value, "/"))
	out := make([]SlashCommandInfo, 0, len(cmds))
	for _, c := range cmds {
		if q == "" || strings.HasPrefix(c.Name, q) {
			out = append(out, c)
		}
	}
	return out
}

// paletteActive reports whether the slash palette shows and steers keys; dormant while browsing history.
func (m Model) paletteActive() bool {
	return m.state == stateReady && m.paletteTyping()
}

// paletteView renders the command palette overlay shown above the input box.
func (m Model) paletteView() string {
	return renderPaletteList(m.filteredCommands(), m.paletteCursor)
}

// renderPaletteList renders the slash-command palette for the given filtered
// commands and cursor. Shared by the inline and full-screen renderers.
func renderPaletteList(cmds []SlashCommandInfo, cursor int) string {
	if len(cmds) == 0 {
		return ""
	}
	if cursor >= len(cmds) {
		cursor = len(cmds) - 1
	}

	// Window the list around the cursor so it never exceeds maxPaletteRows.
	start := 0
	if cursor >= maxPaletteRows {
		start = cursor - maxPaletteRows + 1
	}
	end := min(start+maxPaletteRows, len(cmds))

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
