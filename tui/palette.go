package tui

import (
	"slices"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"
)

// maxPaletteRows caps how many screen lines the slash palette's commands take.
const maxPaletteRows = 8

// slashQuery returns the slash-command token being typed: the trailing
// whitespace-delimited word when it starts with "/", or ok=false.
func slashQuery(input string) (string, bool) {
	word := input[strings.LastIndexAny(input, " \t\n")+1:]
	if !strings.HasPrefix(word, "/") {
		return "", false
	}
	return word[1:], true
}

// isSlashTyping reports whether a slash command is still being typed, which is
// when the palette should show.
func isSlashTyping(input string) bool {
	_, ok := slashQuery(input)
	return ok
}

// mergeMCPPromptCommands replaces the palette's MCP prompt entries with the
// current set, keeping the list sorted by name. Dispatch prefers user prompt
// commands over MCP prompts, so a prompt colliding with an existing entry is
// dropped — the palette must only advertise the command that would run.
func mergeMCPPromptCommands(cmds, prompts []SlashCommandInfo) []SlashCommandInfo {
	out := make([]SlashCommandInfo, 0, len(cmds)+len(prompts))
	taken := make(map[string]bool, len(cmds))
	for _, c := range cmds {
		if !c.MCP {
			out = append(out, c)
			taken[c.Name] = true
		}
	}
	for _, p := range prompts {
		if !taken[p.Name] {
			p.MCP = true
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// filterCommands returns the commands whose name or an alias prefix-matches
// the partial slash command being typed in value.
func filterCommands(cmds []SlashCommandInfo, value string) []SlashCommandInfo {
	query, ok := slashQuery(value)
	if !ok {
		return nil
	}
	q := strings.ToLower(query)
	matches := func(name string) bool { return strings.HasPrefix(name, q) }
	out := make([]SlashCommandInfo, 0, len(cmds))
	for _, c := range cmds {
		if matches(c.Name) || slices.ContainsFunc(c.Aliases, matches) {
			out = append(out, c)
		}
	}
	return out
}

// renderPaletteList renders the slash-command palette for the given filtered
// commands, windowed and hinted via the shared picker.
func renderPaletteList(cmds []SlashCommandInfo, p *picker, width int) string {
	measurePalette(p, cmds, width)
	column := paletteLabelColumn(cmds, width)
	return typeaheadRows(len(cmds), p, maxPaletteRows, width, func(itemIdx int, selected bool) string {
		return paletteRow(cmds[itemIdx], selected, column, width)
	})
}

// measurePalette gives the picker each command's wrapped height, measured only when asked, so scrolling keeps the cursor row on screen.
func measurePalette(p *picker, cmds []SlashCommandInfo, width int) {
	column := paletteLabelColumn(cmds, width)
	heights := make([]int, len(cmds))
	p.rowHeight = func(itemIdx int) int {
		if heights[itemIdx] == 0 {
			heights[itemIdx] = lipgloss.Height(paletteRow(cmds[itemIdx], false, column, width))
		}
		return heights[itemIdx]
	}
}

// paletteLabelColumn fits the widest label that takes at most 40% of the width; a longer one goes on its own line.
func paletteLabelColumn(cmds []SlashCommandInfo, width int) int {
	column := 0
	for _, c := range cmds {
		if w := lipgloss.Width(c.Label()); width <= 0 || w <= width*2/5 {
			column = max(column, w)
		}
	}
	return column
}

// paletteRow draws a command's label padded to the label column, with its description wrapped in the column after it.
func paletteRow(c SlashCommandInfo, selected bool, column, width int) string {
	style := typeaheadStyle(selected, "12")
	label := typeaheadMarker(selected, style) + style.Render(c.Label())
	pad := column - lipgloss.Width(c.Label())
	if width <= 0 || c.Description == "" {
		return label + strings.Repeat(" ", max(pad, 0)) + dimStyle.Render("  "+c.Description)
	}
	indent := lipgloss.Width(label) + pad + 2
	descWidth := width - indent
	lines := strings.Split(wrapText(c.Description, descWidth), "\n")
	// A row takes at most half the palette, so a long skill description can't crowd out the other commands.
	maxLines := maxPaletteRows / 2
	if pad < 0 {
		// A label wider than the column takes its own line rather than being cut.
		desc := dimStyle.Render(clipWrapped(lines, maxLines-1, descWidth))
		return label + "\n" + indentLines(desc, strings.Repeat(" ", indent))
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, label+strings.Repeat(" ", pad+2), dimStyle.Render(clipWrapped(lines, maxLines, descWidth)))
}

// clipWrapped keeps the first n wrapped lines, the last ending in an ellipsis when it drops any.
func clipWrapped(lines []string, n, width int) string {
	if len(lines) > n {
		lines = append(lines[:n-1], truncateLine(strings.Join(lines[n-1:], " "), max(width, 1)))
	}
	return strings.Join(lines, "\n")
}
