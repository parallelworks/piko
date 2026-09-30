package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

func panelView(title, body, hint string, width int) string {
	var b strings.Builder
	b.WriteString(panelHeader(title, width) + "\n" + body)
	for line := range strings.SplitSeq(hint, "\n") {
		if line != "" {
			b.WriteString(dimStyle.Render("  "+line) + "\n")
		}
	}
	return b.String()
}

func panelRule(width int) string {
	return panelRuleStyle.Render(strings.Repeat("━", max(width, 1)))
}

// panelHeader ends without a newline so callers can append counts or filters to the title line.
func panelHeader(title string, width int) string {
	return panelRule(width) + "\n\n" + boldStyle.Render(wrapPanelText(title, width, 0))
}

// wrapPanelText exists because View clips, not wraps, any panel line past the width.
func wrapPanelText(s string, width, indent int) string {
	wrapped := ansi.Wrap(s, max(width-indent, 1), "")
	if indent <= 0 {
		return wrapped
	}
	return strings.ReplaceAll(wrapped, "\n", "\n"+strings.Repeat(" ", indent))
}

// wrapUnderlined indents with plain spaces so the underline skips the column it hangs under.
func wrapUnderlined(s string, width, indent int) string {
	segs := strings.Split(ansi.Wrap(s, max(width-indent, 1), ""), "\n")
	pad := strings.Repeat(" ", max(indent, 0))
	for j, seg := range segs {
		u := boldStyle.Underline(true).Render(seg)
		if j == 0 {
			segs[j] = u
		} else {
			segs[j] = pad + u
		}
	}
	return strings.Join(segs, "\n")
}
