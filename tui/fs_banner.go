package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

func panelView(title, body, hint string, width int) string {
	out := panelHeader(title, width) + "\n" + body
	if hint != "" {
		out += dimStyle.Render("  "+hint) + "\n"
	}
	return out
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

// searchField renders the full-width bordered search box shared by the footer
// pickers. Focused shows an accent border and a block caret; blurred dims to
// signal focus has moved to the row list. An empty filter shows the placeholder.
func searchField(focused bool, filter, placeholder string, width int) string {
	style := searchBoxStyle
	caret := ""
	if focused {
		style = searchBoxFocusedStyle
		caret = caretStyle.Render(" ")
	}
	glyph := "⌕ "
	var content string
	switch {
	case filter == "" && focused:
		content = glyph + caret + dimStyle.Render(placeholder)
	case filter == "":
		content = glyph + dimStyle.Render(placeholder)
	case focused:
		content = glyph + filter + caret
	default:
		content = glyph + dimStyle.Render(filter)
	}
	return style.Width(width).Render(content)
}
