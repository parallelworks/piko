package templates

import (
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/russross/blackfriday/v2"
)

const Indentation = `  `

// LongDesc normalizes a command's long description to follow the conventions.
func LongDesc(s string) string {
	if len(s) == 0 {
		return s
	}
	return normalizer{s}.heredoc().markdown().trim().string
}

// Examples normalizes a command's examples to follow the conventions.
func Examples(s string) string {
	if len(s) == 0 {
		return s
	}
	return normalizer{s}.trim().indent().string
}

type normalizer struct {
	string
}

// generatingDocs is set with -X by the docs generator, as commands normalize their help as their packages initialize,
// before any program could say so at run time. ldflags can't set bools.
var generatingDocs = "false"

func (s normalizer) markdown() normalizer {
	if generatingDocs == "true" {
		// Keep raw markdown for docs: converting here produces malformed HTML that breaks the MDX pipeline.
		return s
	}
	bytes := []byte(s.string)
	formatted := blackfriday.Run(bytes,
		// NoIntraEmphasis keeps underscores inside words (PW_API_KEY) from being
		// parsed as emphasis and silently dropped.
		blackfriday.WithExtensions(blackfriday.NoIntraEmphasis),
		blackfriday.WithRenderer(&ASCIIRenderer{Indentation: Indentation}),
	)
	s.string = string(formatted)
	return s
}

func (s normalizer) heredoc() normalizer {
	s.string = heredoc.Doc(s.string)
	return s
}

func (s normalizer) trim() normalizer {
	s.string = strings.TrimSpace(s.string)
	return s
}

func (s normalizer) indent() normalizer {
	indentedLines := []string{}
	for line := range strings.SplitSeq(s.string, "\n") {
		trimmed := strings.TrimSpace(line)
		indented := Indentation + trimmed
		indentedLines = append(indentedLines, indented)
	}
	s.string = strings.Join(indentedLines, "\n")
	return s
}
