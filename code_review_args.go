package code

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/parallelworks/core/cmd/cli/settings"
)

const codeReviewSkillName = "code-review"

var codeReviewLevels = []string{"low", "medium", "high", "xhigh", "max"}

const (
	codeReviewDefaultLevel     = "medium"
	codeReviewMaxFindingsFlag  = "--max-findings"
	codeReviewForgetFindingCap = "default"
)

// codeReviewChoice is what a typed /code-review asks to remember: an empty
// field was left out, and a maxFindings of "default" forgets the saved cap.
type codeReviewChoice struct {
	level       string
	maxFindings string
}

func (c codeReviewChoice) applyTo(s settings.CodeReviewSettings) settings.CodeReviewSettings {
	if c.level != "" {
		s.Level = c.level
	}
	switch c.maxFindings {
	case "":
	case codeReviewForgetFindingCap:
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

func codeReviewLevel(word string) (string, bool) {
	word = strings.ToLower(word)
	if word == "med" {
		return "medium", true
	}
	return word, slices.Contains(codeReviewLevels, word)
}

// codeReviewFindingCap normalizes a --max-findings value: a whole number above
// zero, "all", or "default".
func codeReviewFindingCap(value string) (string, bool) {
	value = strings.ToLower(value)
	if value == "all" || value == codeReviewForgetFindingCap {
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

// applyCodeReviewDefaults resolves a /code-review invocation the way Claude
// Code does: the level is the first word that is not a flag, the last
// --max-findings wins, and what was left out comes from the saved choice, then
// the session's effort, then medium. The result leads with the level and
// carries a note for the user when a saved choice was reused. effort is the
// level typed or saved, which Claude Code runs the review at; "" leaves the
// reviewer's effort alone.
func applyCodeReviewDefaults(args string, saved settings.CodeReviewSettings, sessionEffort string) (string, codeReviewChoice, string) {
	args = strings.TrimSpace(args)
	spans := whitespaceSpans(args)
	drop := make([]bool, len(spans))
	word := func(i int) string { return args[spans[i].start:spans[i].end] }

	var typed codeReviewChoice
	capIgnored := false
	for i := 0; i < len(spans); i++ {
		value, flagged := "", false
		switch tok := word(i); {
		case tok == codeReviewMaxFindingsFlag:
			flagged = true
			if i+1 < len(spans) && !strings.HasPrefix(word(i+1), "--") {
				drop[i] = true
				i++
				value = word(i)
			}
		case strings.HasPrefix(tok, codeReviewMaxFindingsFlag+"="):
			flagged = true
			value = strings.TrimPrefix(tok, codeReviewMaxFindingsFlag+"=")
		}
		if !flagged {
			continue
		}
		drop[i] = true
		typed.maxFindings, capIgnored = "", true
		if v, ok := codeReviewFindingCap(value); ok {
			typed.maxFindings, capIgnored = v, false
		}
	}

	level, ultra := "", false
	for i := range spans {
		tok := strings.ToLower(word(i))
		if drop[i] || tok == "--fix" || tok == "--comment" {
			continue
		}
		if l, ok := codeReviewLevel(tok); ok {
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
		notes = append(notes, "pw code has no cloud review, so `ultra` runs at `max` here.")
	} else if level != "" {
		typed.level = level
	}
	effort := level
	if level == "" {
		savedLevel, savedOK := codeReviewLevel(saved.Level)
		sessionLevel, sessionOK := codeReviewLevel(sessionEffort)
		switch {
		case savedOK:
			level, effort = savedLevel, savedLevel
			notes = append(notes, "No effort level given: reusing `"+level+"`, the level the user typed last time; a level like `/code-review high` changes it.")
		case sessionOK:
			level = sessionLevel
		default:
			level = codeReviewDefaultLevel
		}
	}

	findingCap, reused := typed.maxFindings, false
	if findingCap == "" {
		if v, ok := codeReviewFindingCap(saved.MaxFindings); ok && v != codeReviewForgetFindingCap {
			findingCap, reused = v, true
		}
	}
	if findingCap == codeReviewForgetFindingCap {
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
		out += " " + codeReviewMaxFindingsFlag + " " + findingCap
	}
	if len(notes) > 0 {
		tell := "Open your report with one short line telling the user this"
		if reused {
			tell += ", and that passing `--max-findings default` goes back to the usual limit"
		}
		out += "\n\n(pw code: " + strings.Join(notes, " ") + " " + tell + ".)"
	}
	return out, typed, effort
}

// withCodeReviewDefaults is applyCodeReviewDefaults for the built-in
// code-review skill, returning the skill set to run at the review's effort and
// what the invocation changes in the saved defaults, or nil when it changes
// nothing; any other skill passes through.
func withCodeReviewDefaults(skill Skill, args, sessionEffort string) (Skill, string, *codeReviewChoice) {
	if skill.Source != SkillSourceBuiltin || skill.Name != codeReviewSkillName {
		return skill, args, nil
	}
	saved := settings.CodeReviewSettings{}
	if c := settings.LoadCode().CodeReview; c != nil {
		saved = *c
	}
	args, typed, effort := applyCodeReviewDefaults(args, saved, sessionEffort)
	if effort != "" {
		skill.Effort = effort
	}
	if typed.applyTo(saved) == saved {
		return skill, args, nil
	}
	return skill, args, &typed
}
