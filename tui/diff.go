package tui

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var (
	diffAddStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("2")) // green
	diffDelStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("1")) // red
)

const maxDiffLines = 40

// renderEditDiff renders a colored +/- diff block for EditFile/WriteFile tool
// calls, indented under the ⎿ gutter. Returns "" when the tool is not a file
// edit or the args do not parse. width bounds each line so it does not wrap in
// scrollback.
func renderEditDiff(toolName, argsJSON string, width int) string {
	var del, add string
	switch toolName {
	case "EditFile":
		var a struct {
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
		}
		if json.Unmarshal([]byte(argsJSON), &a) != nil {
			return ""
		}
		del, add = a.OldString, a.NewString
	case "WriteFile":
		var a struct {
			Content string `json:"content"`
		}
		if json.Unmarshal([]byte(argsJSON), &a) != nil {
			return ""
		}
		add = a.Content
	default:
		return ""
	}

	const indent = "      "
	limit := width - len(indent)
	if limit < 8 {
		limit = 8
	}

	var lines []string
	for _, l := range splitLines(del) {
		lines = append(lines, indent+diffDelStyle.Render(ansi.Truncate("- "+l, limit, "…")))
	}
	for _, l := range splitLines(add) {
		lines = append(lines, indent+diffAddStyle.Render(ansi.Truncate("+ "+l, limit, "…")))
	}
	if len(lines) == 0 {
		return ""
	}

	more := 0
	if len(lines) > maxDiffLines {
		more = len(lines) - maxDiffLines
		lines = lines[:maxDiffLines]
	}
	out := strings.Join(lines, "\n")
	if more > 0 {
		out += "\n" + indent + dimStyle.Render(fmt.Sprintf("… +%d more lines", more))
	}
	return out
}

func splitLines(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
