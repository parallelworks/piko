package permissions

import (
	"regexp"
	"slices"
	"strings"
)

var (
	sedLinePrint    = regexp.MustCompile(`^(?:[0-9]+(?:,[0-9]+)?)?p$`)
	sedSubstitution = regexp.MustCompile(`^s/([^/;]*)/([^/;]*)/([gpimIM1-9]*)$`)
)

// sedReads accepts only two scripts: quiet printing of numbered lines, and one substitution of piped input.
func sedReads(args []string) bool {
	var flags, operands []string
	optionsDone := false
	for _, word := range args {
		switch {
		case optionsDone || !isOption(word):
			operands = append(operands, word)
		case word == "--":
			optionsDone = true
		default:
			flags = append(flags, word)
		}
	}
	if len(operands) == 0 || !printableASCII(operands[0]) {
		return false
	}
	if sedQuiet(flags) {
		return sedOnly(flags, "nErz", "--quiet", "--silent", "--regexp-extended", "--null-data", "--posix") && sedPrintsLines(operands[0])
	}
	return len(operands) == 1 && sedOnly(flags, "Er", "--regexp-extended", "--posix") && sedSubstitutes(operands[0])
}

func sedQuiet(flags []string) bool {
	for _, flag := range flags {
		if flag == "-n" || flag == "--quiet" || flag == "--silent" || !strings.HasPrefix(flag, "--") && strings.Contains(flag, "n") {
			return true
		}
	}
	return false
}

// sedOnly reports flags that are each one of longs or a short cluster of letters.
func sedOnly(flags []string, letters string, longs ...string) bool {
	for _, flag := range flags {
		if strings.HasPrefix(flag, "--") {
			if !slices.Contains(longs, flag) {
				return false
			}
			continue
		}
		for _, letter := range flag[1:] {
			if !strings.ContainsRune(letters, letter) {
				return false
			}
		}
	}
	return true
}

func sedPrintsLines(script string) bool {
	for part := range strings.SplitSeq(script, ";") {
		if !sedLinePrint.MatchString(strings.Trim(part, " ")) {
			return false
		}
	}
	return true
}

func sedSubstitutes(script string) bool {
	m := sedSubstitution.FindStringSubmatch(script)
	if m == nil {
		return false
	}
	digits := 0
	for _, flag := range m[3] {
		if flag >= '1' && flag <= '9' {
			digits++
		}
	}
	return digits <= 1
}

func printableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}
