// Package reviewargs resolves /code-review arguments without loading or saving settings.
package reviewargs

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

var levels = []string{"low", "medium", "high", "xhigh", "max"}

const (
	defaultLevel     = "medium"
	maxFindingsFlag  = "--max-findings"
	forgetFindingCap = "default"
)

type Defaults struct {
	Level       string
	MaxFindings string
}

// Choice is what a typed /code-review asks to remember: an empty field was
// left out, and a maxFindings of "default" forgets the saved cap.
type Choice struct {
	level       string
	maxFindings string
}

func (c Choice) ApplyTo(s Defaults) Defaults {
	if c.level != "" {
		s.Level = c.level
	}
	switch c.maxFindings {
	case "":
	case forgetFindingCap:
		s.MaxFindings = ""
	default:
		s.MaxFindings = c.maxFindings
	}
	return s
}

type argSpan struct{ start, end int }

func whitespaceSpans(s string) []argSpan {
	var spans []argSpan
	start := -1
	for i, r := range s {
		switch {
		case unicode.IsSpace(r) && start >= 0:
			spans = append(spans, argSpan{start, i})
			start = -1
		case !unicode.IsSpace(r) && start < 0:
			start = i
		}
	}
	if start >= 0 {
		spans = append(spans, argSpan{start, len(s)})
	}
	return spans
}

// wordSpans is whitespaceSpans with each match of pasteLabel a word of its own, even against another word.
func wordSpans(s string, pasteLabel *regexp.Regexp) []argSpan {
	var spans []argSpan
	pos := 0
	add := func(end int) {
		for _, sp := range whitespaceSpans(s[pos:end]) {
			spans = append(spans, argSpan{pos + sp.start, pos + sp.end})
		}
	}
	for _, label := range pasteLabel.FindAllStringIndex(s, -1) {
		add(label[0])
		spans, pos = append(spans, argSpan{label[0], label[1]}), label[1]
	}
	add(len(s))
	return spans
}

// withoutSpans cuts the dropped tokens and the whitespace after each, keeping
// the rest of the text, newlines included, as typed.
func withoutSpans(s string, spans []argSpan, drop []bool) string {
	var b strings.Builder
	pos := 0
	for i, sp := range spans {
		if !drop[i] {
			continue
		}
		b.WriteString(s[pos:sp.start])
		pos = sp.end
		if i+1 < len(spans) {
			pos = spans[i+1].start
		}
	}
	b.WriteString(s[pos:])
	return strings.TrimSpace(b.String())
}

func parseLevel(word string) (string, bool) {
	word = strings.ToLower(word)
	if word == "med" {
		return "medium", true
	}
	return word, slices.Contains(levels, word)
}

// parseFindingCap normalizes a --max-findings value: a whole number above
// zero, "all", or "default".
func parseFindingCap(value string) (string, bool) {
	value = strings.ToLower(value)
	if value == "all" || value == forgetFindingCap {
		return value, true
	}
	if value == "" || strings.Trim(value, "0123456789") != "" {
		return "", false
	}
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 {
		return "", false
	}
	return strconv.Itoa(n), true
}

// Resolve returns the expanded arguments, the typed choice and the reviewer
// effort override. The last --max-findings wins. An omitted level falls back
// to the saved level, then session effort, then medium. Session effort and
// medium fallback leave the reviewer's effort alone (an empty override).
// pasteLabel matches the label that stands for a paste, which no flag takes.
func Resolve(args string, pasteLabel *regexp.Regexp, saved Defaults, sessionEffort string) (string, Choice, string) {
	args = strings.TrimSpace(args)
	spans := wordSpans(args, pasteLabel)
	drop := make([]bool, len(spans))
	word := func(i int) string { return args[spans[i].start:spans[i].end] }

	var typed Choice
	capIgnored := false
	for i := 0; i < len(spans); i++ {
		value, flagged := "", false
		switch tok := word(i); {
		case tok == maxFindingsFlag:
			flagged = true
			if i+1 < len(spans) && !strings.HasPrefix(word(i+1), "--") && !pasteLabel.MatchString(word(i+1)) {
				drop[i] = true
				i++
				value = word(i)
			}
		case strings.HasPrefix(tok, maxFindingsFlag+"="):
			flagged = true
			value = strings.TrimPrefix(tok, maxFindingsFlag+"=")
		}
		if !flagged {
			continue
		}
		drop[i] = true
		typed.maxFindings, capIgnored = "", true
		if v, ok := parseFindingCap(value); ok {
			typed.maxFindings, capIgnored = v, false
		}
	}

	level, ultra := "", false
	for i := range spans {
		tok := strings.ToLower(word(i))
		if drop[i] || tok == "--fix" || tok == "--comment" {
			continue
		}
		if l, ok := parseLevel(tok); ok {
			level = l
			drop[i] = true
		} else if tok == "ultra" {
			level, ultra = "max", true
			drop[i] = true
		}
		break
	}
	rest := withoutSpans(args, spans, drop)

	var notes []string
	if ultra {
		notes = append(notes, "piko has no cloud review, so `ultra` runs at `max` here.")
	} else if level != "" {
		typed.level = level
	}
	effort := level
	if level == "" {
		savedLevel, savedOK := parseLevel(saved.Level)
		sessionLevel, sessionOK := parseLevel(sessionEffort)
		switch {
		case savedOK:
			level, effort = savedLevel, savedLevel
			notes = append(notes, "No effort level given: reusing `"+level+"`, the level the user typed last time; a level like `/code-review high` changes it.")
		case sessionOK:
			level = sessionLevel
		default:
			level = defaultLevel
		}
	}

	findingCap, reused := typed.maxFindings, false
	if findingCap == "" {
		if v, ok := parseFindingCap(saved.MaxFindings); ok && v != forgetFindingCap {
			findingCap, reused = v, true
		}
	}
	if findingCap == forgetFindingCap {
		findingCap = ""
	}
	if capIgnored {
		note := "`--max-findings` had no effect: follow it with a positive whole number, `all`, or `default`."
		if !reused {
			note += " Using the usual limit."
		}
		notes = append(notes, note)
	}
	if reused {
		if findingCap == "all" {
			notes = append(notes, "Reporting every finding, as the user chose last time with `--max-findings all`.")
		} else {
			notes = append(notes, "Reporting up to "+findingCap+" findings, the limit the user set last time with `--max-findings`.")
		}
	}

	out := level
	if rest != "" {
		out += " " + rest
	}
	if findingCap != "" {
		out += " " + maxFindingsFlag + " " + findingCap
	}
	if len(notes) > 0 {
		tell := "Open your report with one short line telling the user this"
		if reused {
			tell += ", and that passing `--max-findings default` goes back to the usual limit"
		}
		out += "\n\n(piko: " + strings.Join(notes, " ") + " " + tell + ".)"
	}
	return out, typed, effort
}
