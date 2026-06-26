package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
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

// refreshFileMatches recomputes file matches only when the query changes, so the walk runs at most once per distinct query.
func (m *Model) refreshFileMatches() {
	q, ok := atQuery(m.textarea.Value())
	if !ok {
		m.fileMatches = nil
		m.fileQuery = ""
		m.fileCursor = 0
		return
	}
	if q != m.fileQuery || m.fileMatches == nil {
		m.fileQuery = q
		m.fileMatches = m.agent.SearchFiles(q)
		m.fileCursor = 0
	}
}

// filePickerActive reports whether the @ file picker shows and steers keys; dormant while browsing history.
func (m Model) filePickerActive() bool {
	_, ok := atQuery(m.textarea.Value())
	return !m.browsingHistory() && m.state == stateReady && ok && len(m.fileMatches) > 0
}

// insertFileSelection replaces the trailing @query with the chosen path.
func (m *Model) insertFileSelection() {
	if m.fileCursor >= len(m.fileMatches) {
		return
	}
	val := m.textarea.Value()
	i := strings.LastIndex(val, "@")
	if i < 0 {
		return
	}
	m.textarea.SetValue(val[:i] + "@" + m.fileMatches[m.fileCursor] + " ")
	m.fileMatches = nil
	m.fileQuery = ""
	m.fileCursor = 0
}

// filePickerView renders the @ file picker overlay shown above the input box.
func (m Model) filePickerView() string {
	if len(m.fileMatches) == 0 {
		return ""
	}
	cursor := m.fileCursor
	if cursor >= len(m.fileMatches) {
		cursor = len(m.fileMatches) - 1
	}
	start := 0
	if cursor >= maxFileRows {
		start = cursor - maxFileRows + 1
	}
	end := start + maxFileRows
	if end > len(m.fileMatches) {
		end = len(m.fileMatches)
	}

	pathStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	selStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))

	var b strings.Builder
	for i := start; i < end; i++ {
		if i == cursor {
			b.WriteString("  " + selStyle.Render("› "+m.fileMatches[i]))
		} else {
			b.WriteString("    " + pathStyle.Render(m.fileMatches[i]))
		}
		b.WriteString("\n")
	}
	return b.String()
}
