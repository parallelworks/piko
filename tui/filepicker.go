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

// renderFilePickerList renders the @ file picker for the given matches and cursor.
func renderFilePickerList(matches []string, cursor int) string {
	if len(matches) == 0 {
		return ""
	}
	if cursor >= len(matches) {
		cursor = len(matches) - 1
	}
	if cursor < 0 {
		cursor = 0
	}
	start := 0
	if cursor >= maxFileRows {
		start = cursor - maxFileRows + 1
	}
	end := min(start+maxFileRows, len(matches))

	pathStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	selStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))

	var b strings.Builder
	for i := start; i < end; i++ {
		if i == cursor {
			b.WriteString("  " + selStyle.Render("› "+matches[i]))
		} else {
			b.WriteString("    " + pathStyle.Render(matches[i]))
		}
		b.WriteString("\n")
	}
	return b.String()
}
