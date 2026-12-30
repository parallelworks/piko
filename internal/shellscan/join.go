package shellscan

import (
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Join quotes words back into a command bash reads as those words.
func Join(words []string) (string, error) {
	quoted := make([]string, len(words))
	for i, word := range words {
		q, err := syntax.Quote(word, syntax.LangBash)
		if err != nil {
			return "", fmt.Errorf("can't quote %q for bash: %w", word, err)
		}
		quoted[i] = q
	}
	return strings.Join(quoted, " "), nil
}
