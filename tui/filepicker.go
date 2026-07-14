package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// maxFileRows caps how many file matches the @ picker shows at once.
const maxFileRows = 8

// atQuery returns the @file token being typed: the trailing whitespace-delimited
// word when it starts with "@", or ok=false. Keying off the whole word (not the
// last "@") means a "@" inside the token — e.g. a directory named "cache@2" —
// doesn't defeat detection.
func atQuery(input string) (string, bool) {
	word := input[strings.LastIndexAny(input, " \t\n")+1:]
	if !strings.HasPrefix(word, "@") {
		return "", false
	}
	return word[1:], true
}

// renderFilePickerList renders the @ file picker for the given matches, windowed
// and hinted via the shared picker.
func renderFilePickerList(matches []string, p *picker, width int) string {
	if len(matches) == 0 {
		return ""
	}
	p.setRows(len(matches), func(int) string { return "" })

	pathStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	selStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))

	var b strings.Builder
	p.writeRows(&b, maxFileRows, width, func(itemIdx int, selected bool) string {
		if selected {
			return "  " + selStyle.Render("› "+matches[itemIdx])
		}
		return "    " + pathStyle.Render(matches[itemIdx])
	}, nil)
	return b.String()
}
