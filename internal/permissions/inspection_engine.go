package permissions

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// optionValue is what an option a table lists takes after it; the zero value means the table doesn't list it.
type optionValue int

const (
	noValue optionValue = iota + 1
	textValue
	countValue
	// inlineValue takes a value only when attached with =, as git's --stat[=<width>] does; bare, it takes none.
	inlineValue
)

// tableFamily is a group of tools that share option spellings; the zero value is none.
type tableFamily int

const (
	// gitFamily reads -<digits> as a count, and lets --sort take a key with a leading -.
	gitFamily tableFamily = iota + 1
	// grepFamily reads -X<digits> as -X with that value.
	grepFamily
)

type optionTable struct {
	flags                 map[string]optionValue
	optionsPastDoubleDash bool
	refuses               func(args []string) bool
	family                tableFamily
}

func optionSets(sets ...map[string]optionValue) map[string]optionValue {
	out := map[string]optionValue{}
	for _, set := range sets {
		maps.Copy(out, set)
	}
	return out
}

func options(kind optionValue, names ...string) map[string]optionValue {
	out := make(map[string]optionValue, len(names))
	for _, name := range names {
		out[name] = kind
	}
	return out
}

func nameSet(names ...string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, name := range names {
		out[name] = true
	}
	return out
}

func isOption(word string) bool {
	return len(word) > 1 && word[0] == '-'
}

var tildeExpansion = regexp.MustCompile(`(?:^|[=:])~`)

var (
	countDigits    = regexp.MustCompile(`^[0-9]+$`)
	dashDigits     = regexp.MustCompile(`^-[0-9]+$`)
	attachedCount  = regexp.MustCompile(`^(-[A-Za-z])[0-9]+$`)
	descendingSort = regexp.MustCompile(`^-[A-Za-z]`)
)

var readTables = func() map[string]optionTable {
	out := map[string]optionTable{}
	for _, tables := range []map[string]optionTable{toolReaders, gitReaders, ghReaders} {
		maps.Copy(out, tables)
	}
	return out
}()

// tableAccepts reports a call a table covers, keyed by its first three, two or one words, whose every word the table reads as an inspection.
func tableAccepts(call shellCall) bool {
	if slices.Contains(call.open, true) {
		return false
	}
	words := call.words
	for n := min(3, len(words)); n > 0; n-- {
		if slices.ContainsFunc(words[:n], hasBlank) {
			continue
		}
		if table, ok := readTables[strings.Join(words[:n], " ")]; ok {
			return table.accepts(words[n:])
		}
	}
	return false
}

func hasBlank(word string) bool {
	return strings.ContainsAny(word, " \t\n")
}

func (t optionTable) accepts(args []string) bool {
	if _, ok := t.operands(args); !ok {
		return false
	}
	return t.refuses == nil || !t.refuses(args)
}

// operands checks every option in args against the table and returns the words that aren't options or their values.
func (t optionTable) operands(args []string) ([]string, bool) {
	var operands []string
	optionsDone := false
	for i := 0; i < len(args); i++ {
		word := args[i]
		if optionsDone || !isOption(word) {
			operands = append(operands, word)
			continue
		}
		if word == "--" {
			optionsDone = !t.optionsPastDoubleDash
			continue
		}
		name, value, inline := strings.Cut(word, "=")
		kind := t.flags[name]
		if kind == 0 {
			if inline || !t.unlisted(word) {
				return nil, false
			}
			continue
		}
		switch kind {
		case noValue:
			if inline {
				return nil, false
			}
		case inlineValue:
			if inline && !t.validValue(name, textValue, value) {
				return nil, false
			}
		default:
			if !inline {
				if i++; i == len(args) {
					return nil, false
				}
				value = args[i]
				if isOption(value) && !t.signedSort(name, value) {
					return nil, false
				}
			}
			if !t.validValue(name, kind, value) {
				return nil, false
			}
		}
	}
	return operands, true
}

// unlisted accepts a word the table doesn't name outright: git's -<digits> count, grep's -X<digits>, or a cluster of single-letter switches.
func (t optionTable) unlisted(word string) bool {
	if t.family == gitFamily && dashDigits.MatchString(word) {
		return true
	}
	if t.family == grepFamily {
		if m := attachedCount.FindStringSubmatch(word); m != nil {
			if kind := t.flags[m[1]]; kind == countValue || kind == textValue {
				return true
			}
		}
	}
	if len(word) < 3 || word[1] == '-' {
		return false
	}
	for _, letter := range word[1:] {
		if t.flags["-"+string(letter)] != noValue {
			return false
		}
	}
	return true
}

func (t optionTable) validValue(name string, kind optionValue, value string) bool {
	if kind == countValue {
		return countDigits.MatchString(value)
	}
	return !strings.HasPrefix(value, "-") || t.signedSort(name, value)
}

func (t optionTable) signedSort(name, value string) bool {
	return t.family == gitFamily && name == "--sort" && descendingSort.MatchString(value)
}
