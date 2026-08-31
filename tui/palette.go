package tui

import (
	"sort"
	"strings"
)

// maxPaletteRows caps how many commands the slash palette shows at once.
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

// filterCommands returns the commands whose name prefix-matches the partial
// slash command being typed in value.
func filterCommands(cmds []SlashCommandInfo, value string) []SlashCommandInfo {
	query, ok := slashQuery(value)
	if !ok {
		return nil
	}
	q := strings.ToLower(query)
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
	return typeaheadRows(len(cmds), p, maxPaletteRows, width, func(itemIdx int, selected bool) string {
		c := cmds[itemIdx]
		// Usage carries the argument hint ("/deploy <env>"); fall back to the name.
		name := c.Usage
		if name == "" {
			name = "/" + c.Name
		}
		style := typeaheadStyle(selected, "12")
		return typeaheadMarker(selected, style) + style.Render(name) + dimStyle.Render("  "+c.Description)
	})
}
