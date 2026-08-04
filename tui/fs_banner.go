package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

func panelView(title, body, hint string, width int) string {
	var b strings.Builder
	b.WriteString(panelHeader(title, width) + "\n" + body)
	// A hint may span several lines; each gets the same two-space gutter.
	for line := range strings.SplitSeq(hint, "\n") {
		if line != "" {
			b.WriteString(dimStyle.Render("  "+line) + "\n")
		}
	}
	return b.String()
}

// Overlays render as a full-width footer panel while the transcript is frozen;
// panelRule, panelHeader, and searchField are the shared pieces.
func panelRule(width int) string {
	return panelRuleStyle.Render(strings.Repeat("━", max(width, 1)))
}

// panelHeader is the accent rule and bold title; callers append any trailing
// header bits (counts, filters) before the newline.
func panelHeader(title string, width int) string {
	return panelRule(width) + "\n\n" + boldStyle.Render(wrapPanelText(title, width, 0))
}

// wrapPanelText wraps s to the panel width, hanging-indenting continuation lines
// by indent. Panels don't wrap on their own — View clips any line past the width.
func wrapPanelText(s string, width, indent int) string {
	wrapped := ansi.Wrap(s, max(width-indent, 1), "")
	if indent <= 0 {
		return wrapped
	}
	return strings.ReplaceAll(wrapped, "\n", "\n"+strings.Repeat(" ", indent))
}

// wrapUnderlined wraps s like wrapPanelText but underlines each wrapped line's
// text, hanging-indenting continuation lines with plain spaces so the underline
// covers only the content — not the number/checkbox column it hangs under.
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
