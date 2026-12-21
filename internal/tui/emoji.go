package tui

import (
	"slices"
	"strings"
	"sync"

	"charm.land/lipgloss/v2"
)

//go:generate go run emoji_data_gen.go

// maxEmojiRows caps how many shortcodes the : emoji picker shows at once.
const maxEmojiRows = 8

// minEmojiQuery is how much of a shortcode must be typed before the picker
// opens, so an ordinary ":" in prose doesn't pop it up.
const minEmojiQuery = 2

// emojiEntry is one shortcode and the glyph it inserts.
type emojiEntry struct {
	name  string
	glyph string
}

var emojiTable = sync.OnceValue(func() []emojiEntry {
	lines := strings.Split(emojiShortcodes, "\n")
	out := make([]emojiEntry, 0, len(lines))
	for _, line := range lines {
		name, glyph, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		out = append(out, emojiEntry{name: name, glyph: glyph})
	}
	return out
})

// colonQuery returns the :shortcode token being typed: the trailing
// whitespace-delimited word when it starts with ":" and holds at least
// minEmojiQuery more characters, or ok=false. A closing ":" ends the token, so
// an already-written ":shortcode:" doesn't reopen the picker.
func colonQuery(input string) (string, bool) {
	word := input[strings.LastIndexAny(input, " \t\n")+1:]
	if !strings.HasPrefix(word, ":") {
		return "", false
	}
	q := word[1:]
	if len(q) < minEmojiQuery || strings.Contains(q, ":") {
		return "", false
	}
	return q, true
}

// searchEmoji returns the shortcodes matching q, prefix matches first and
// shortest first within each group, so ":ey" leads with ":eye:" rather than a
// long name that merely contains it.
func searchEmoji(q string) []emojiEntry {
	q = strings.ToLower(q)
	var prefix, contains []emojiEntry
	for _, e := range emojiTable() {
		switch {
		case strings.HasPrefix(e.name, q):
			prefix = append(prefix, e)
		case strings.Contains(e.name, q):
			contains = append(contains, e)
		}
	}
	shorterFirst := func(a, b emojiEntry) int { return len(a.name) - len(b.name) }
	slices.SortStableFunc(prefix, shorterFirst)
	slices.SortStableFunc(contains, shorterFirst)
	return append(prefix, contains...)
}

// emojiCell pads a glyph to two columns so the shortcodes beside them line up
// across single- and double-width emoji.
func emojiCell(glyph string) string {
	if w := lipgloss.Width(glyph); w < 2 {
		return glyph + strings.Repeat(" ", 2-w)
	}
	return glyph
}

// renderEmojiList renders the : emoji picker for the given matches, windowed
// and hinted via the shared picker.
func renderEmojiList(matches []emojiEntry, p *picker, width int) string {
	return typeaheadRows(len(matches), p, maxEmojiRows, width, func(itemIdx int, selected bool) string {
		e := matches[itemIdx]
		// Plain text, not an accent color: the glyphs carry the color in this list.
		style := typeaheadStyle(selected, "")
		return typeaheadMarker(selected, style) + emojiCell(e.glyph) + " " + style.Render(":"+e.name+":")
	})
}
