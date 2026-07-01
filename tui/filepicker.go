package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// maxFileRows caps how many file matches the @ picker shows at once.
const maxFileRows = 8

// atQuery returns the @file token being typed (non-space run after the last "@" preceded by whitespace), or ok=false.
func atQuery(input string) (string, bool) {
	i := strings.LastIndex(input, "@")
	if i < 0 {
		return "", false
	}
	if i > 0 {
		if prev := input[i-1]; prev != ' ' && prev != '\t' && prev != '\n' {
			return "", false
		}
	}
	q := input[i+1:]
	if strings.ContainsAny(q, " \t\n") {
		return "", false
	}
	return q, true
}

// filePickerActive reports whether the @ file picker shows and steers keys; dormant while browsing history.
func (m Model) filePickerActive() bool {
	return m.state == stateReady && m.filePickerTyping()
}

// filePickerView renders the @ file picker overlay shown above the input box.
func (m Model) filePickerView() string {
	return renderFilePickerList(m.fileMatches, m.fileCursor)
}

// renderFilePickerList renders the @ file picker for the given matches and
// cursor. Shared by the inline and full-screen renderers.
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
