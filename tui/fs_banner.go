package tui

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Banner heads a session's transcript, styled when drawn so it follows a terminal theme change.
// The platform host sits beside the directory because nothing else on screen names
// it, and a connection that never comes up should.
type Banner struct {
	Version, Workspace, Host string // the header, shown when Version is set
	Note                     string // plain text under the header
}

func (b Banner) render() string {
	var parts []string
	if b.Version != "" {
		title := "  " + accentStyle.Render(">_ ") + boldStyle.Render("piko") + dimStyle.Render(" ("+b.Version+")")
		place := homePath(b.Workspace)
		if b.Host != "" {
			place += " · " + b.Host
		}
		parts = append(parts, "\n"+title+"\n     "+dimStyle.Render(place))
	}
	if b.Note != "" {
		parts = append(parts, b.Note)
	}
	return strings.Join(parts, "\n\n")
}

// homePath abbreviates a path inside the home directory to ~, leaving any other
// path, including a sibling that merely shares the home prefix, as it is.
func homePath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	rel, err := filepath.Rel(home, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	if rel == "." {
		return "~"
	}
	return filepath.Join("~", rel)
}

func panelView(title, body, hint string, width int) string {
	var b strings.Builder
	b.WriteString(panelHeader(title, width) + "\n" + body)
	for line := range strings.SplitSeq(hint, "\n") {
		if line != "" {
			b.WriteString(dimStyle.Render(line) + "\n")
		}
	}
	return b.String()
}

// tabLabels draws a strip's labels, the active one lit.
func tabLabels(labels []string, active int) []string {
	out := make([]string, len(labels))
	for i, label := range labels {
		style := plainStyle
		if i == active {
			style = tabActiveStyle
		}
		out[i] = style.Render(" " + label + " ")
	}
	return out
}

func panelRule(width int) string {
	return panelRuleStyle.Render(strings.Repeat("━", max(width, 1)))
}

// panelHeader is the blank row under the host's rule and the title.
func panelHeader(title string, width int) string {
	return "\n" + panelTitleStyle.Render(wrapPanelText(title, width, 0))
}

// wrapPanelText exists because View clips, not wraps, any panel line past the width.
func wrapPanelText(s string, width, indent int) string {
	wrapped := ansi.Wrap(s, max(width-indent, 1), "")
	if indent <= 0 {
		return wrapped
	}
	return strings.ReplaceAll(wrapped, "\n", "\n"+strings.Repeat(" ", indent))
}
