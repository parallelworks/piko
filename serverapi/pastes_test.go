package serverapi

import (
	"slices"
	"strings"
	"testing"
)

func TestPastePlaceholderReFindsALabelAfterAPieceOfOne(t *testing.T) {
	for _, text := range []string{"", "[", "one line [with] brackets", "a\n[b]\n", strings.Repeat("line\n", 12000)} {
		label := PastePlaceholder(12, text)
		if got := PastePlaceholderRe.FindString(label); got != label {
			t.Errorf("FindString(%q) = %q, want the whole label", label, got)
		}
		for end := range len(label) {
			prompt := "Fix " + label[:end] + ".\n\nARGUMENTS: " + label + " today"
			if got := PastePlaceholderRe.FindAllString(prompt, -1); !slices.Equal(got, []string{label}) {
				t.Errorf("FindAllString(%q) = %q, want only the whole label", prompt, got)
			}
		}
	}
}
