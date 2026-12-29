package serverapi

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// PastePlaceholderRe stops at a second [, so a label cut short earlier in the text doesn't take in the whole one after it.
var PastePlaceholderRe = regexp.MustCompile(`\[Pasted text #(\d+)[^\[\]]*\]`)

// PasteGone follows the label of a paste the session can't send again, in a RewindResponse's Typed.
const PasteGone = " (no longer saved; paste it again)"

// NormalizeNewlines converts CR line endings, which terminals such as iTerm2
// send for newlines in a bracketed paste, to LF.
func NormalizeNewlines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// PasteLines counts a paste's lines, not counting a final newline as a new one.
func PasteLines(text string) int {
	return strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1
}

// PastePlaceholder is the "[Pasted text #N ...]" label a paste shows as.
func PastePlaceholder(id int, text string) string {
	if lines := PasteLines(text); lines > 1 {
		return fmt.Sprintf("[Pasted text #%d +%d lines]", id, lines)
	}
	return fmt.Sprintf("[Pasted text #%d %d chars]", id, utf8.RuneCountInString(text))
}
