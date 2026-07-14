package tui

import (
	"sort"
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

// mergeMCPPromptCommands replaces the palette's MCP prompt entries (names
// prefixed mcp__) with the current set, keeping the list sorted by name.
func mergeMCPPromptCommands(cmds, prompts []SlashCommandInfo) []SlashCommandInfo {
	out := make([]SlashCommandInfo, 0, len(cmds)+len(prompts))
	for _, c := range cmds {
		if !strings.HasPrefix(c.Name, "mcp__") {
			out = append(out, c)
		}
	}
	out = append(out, prompts...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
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

// renderPaletteList renders the slash-command palette for the given filtered
// commands, windowed and hinted via the shared picker.
func renderPaletteList(cmds []SlashCommandInfo, p *picker, width int) string {
	if len(cmds) == 0 {
		return ""
	}
	p.setRows(len(cmds), func(int) string { return "" })

	nameStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("12"))
	selStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))

	var b strings.Builder
	p.writeRows(&b, maxPaletteRows, width, func(itemIdx int, selected bool) string {
		c := cmds[itemIdx]
		name := "/" + c.Name
		if selected {
			return "  " + selStyle.Render("› "+name) + dimStyle.Render("  "+c.Description)
		}
		return "    " + nameStyle.Render(name) + dimStyle.Render("  "+c.Description)
	}, nil)
	return b.String()
}
