package tui

import "strings"

// panelView assembles a standard footer panel: the accent rule and title, the
// body rows, then a dim hint under it. The trailing newline keeps the status line
// on its own row.
func panelView(title, body, hint string, width int) string {
	out := panelHeader(title, width) + "\n" + body
	if hint != "" {
		out += dimStyle.Render("  "+hint) + "\n"
	}
	return out
}

// The footer "banner" is a pattern, not a single widget: an overlay renders as a
// full-width panel at the bottom while the transcript is frozen (transcriptFrozen
// in fs_app.go). panelRule, panelHeader, and searchField are its shared pieces.

// panelRule is the full-width heavy accent separator marking a panel's top edge,
// so it stands out clearly from the transcript above.
func panelRule(width int) string {
	return panelRuleStyle.Render(strings.Repeat("━", max(width, 1)))
}

// panelHeader renders a panel's top matter: the accent rule, a blank line for
// breathing room, then the bold title. Callers append any trailing header bits
// (counts, filters) to the returned string before adding the newline.
func panelHeader(title string, width int) string {
	return panelRule(width) + "\n\n" + boldStyle.Render(title)
}

// searchField renders the full-width bordered search box — the settings panel's
// only border. Focused shows an accent border and a block caret; blurred dims to
// signal focus has moved to the row list. An empty filter shows a placeholder.
func searchField(focused bool, filter string, width int) string {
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
		content = glyph + caret + dimStyle.Render("Search settings…")
	case filter == "":
		content = glyph + dimStyle.Render("Search settings…")
	case focused:
		content = glyph + filter + caret
	default:
		content = glyph + dimStyle.Render(filter)
	}
	return style.Width(width).Render(content)
}
