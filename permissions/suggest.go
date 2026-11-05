package permissions

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const ShellConfirmReason = "shell command"

const notReadOnlySuffix = " is not a known read-only command"

const maxSuggestedRules = 5

// A flag, path or URL ends the prefix.
var subcommandWord = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

var shellKeywords = map[string]bool{
	"if": true, "then": true, "elif": true, "else": true, "fi": true,
	"for": true, "while": true, "until": true, "do": true, "done": true,
	"case": true, "esac": true, "select": true, "function": true, "coproc": true,
}

// A workdir or env suffix means a saved rule would not lift the prompt.
func RuleConfirmReason(reason string) bool {
	if reason == ShellConfirmReason {
		return true
	}
	return strings.HasPrefix(reason, ModeReadOnly.String()+" mode: ") && strings.HasSuffix(reason, notReadOnlySuffix)
}

func SuggestBashRules(command string) []string {
	if hasSubstitution(command) || strings.ContainsFunc(command, unprintable) ||
		strings.Contains(command, "#") || strings.Contains(command, "<<") {
		return nil
	}
	// The matcher splits blind to quotes, so a quoted `&&` would mint a rule for text the shell never runs.
	segments := splitBashSegments(command)
	if len(segments) == 0 || len(segments) > maxSuggestedRules || !slices.Equal(segments, commandSegments(command)) {
		return nil
	}
	var rules []string
	for _, seg := range segments {
		fields := strings.Fields(seg)
		if len(fields) == 0 || !plainWord(fields[0]) || shellKeywords[fields[0]] {
			return nil
		}
		n := 1
		for n < len(fields) && subcommandWord.MatchString(fields[n]) {
			n++
		}
		rule := "Bash(" + strings.Join(fields[:n], " ") + " *)"
		if !slices.Contains(rules, rule) {
			rules = append(rules, rule)
		}
	}
	if CheckRulesForCommand(rules, command) != nil {
		return nil
	}
	return rules
}

// CheckRulesForCommand refuses a set unless every rule is narrow and lifts a stage of command, and the set lifts all of it.
func CheckRulesForCommand(rules []string, command string) error {
	if len(rules) == 0 {
		return errors.New("no rule given")
	}
	segments := splitBashSegments(command)
	for _, rule := range rules {
		e, err := ParseEntry(rule)
		if err != nil {
			return err
		}
		if !e.narrowScope() {
			return errors.New(rule + " is too broad to save")
		}
		if !slices.ContainsFunc(segments, func(seg string) bool { return covers([]string{rule}, seg) }) {
			return errors.New(rule + " does not cover any part of this command")
		}
	}
	if !covers(rules, command) {
		return errors.New("the rules do not cover this command")
	}
	return nil
}

func covers(rules []string, command string) bool {
	a := NewAllowlist(rules)
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.matchesBash(command, false)
}

func plainWord(w string) bool {
	if w == "" || strings.ContainsAny(w, "=\"'`\\*?[](){}$<>,") {
		return false
	}
	c := w[0]
	return c == '.' || c == '/' || c == '~' || c == '_' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

// The loader strips these on read, so the saved rule would no longer say what the row showed.
func unprintable(r rune) bool {
	return (unicode.IsControl(r) && r != '\n') || unicode.Is(unicode.Cf, r)
}
