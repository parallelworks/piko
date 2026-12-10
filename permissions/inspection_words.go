package permissions

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// readsAnyArguments only print, measure, compare or transform the files they name or their input, whatever their words; none documents an option that writes a file, runs a program, reaches the network or changes state.
var readsAnyArguments = nameSet(
	"ls", "cat", "head", "tail", "echo", "diff", "wc", "cmp", "comm", "cut", "tr", "paste", "fold", "nl", "rev", "tac",
	"expand", "unexpand", "basename", "dirname", "realpath", "readlink", "stat", "du", "od", "md5sum", "sha1sum",
	"sha256sum", "sha512sum", "uname", "id", "groups", "nproc",
)

// wordRules judge a command by its words, read as bash reads them.
var wordRules = map[string]func(shellCall) bool{
	"find":   findReads,
	"uniq":   uniqReads,
	"printf": printfPrints,
	"jq":     jqReads,
	"cd":     cdStaysKnown,
	"pwd":    bareName,
	"whoami": bareName,
}

func knownWords(call shellCall) bool {
	return !slices.Contains(call.open, true)
}

func bareName(call shellCall) bool {
	return len(call.words) == 1
}

// cdStaysKnown allows one known target, so later relative paths still resolve for the path rules; - goes to wherever OLDPWD points.
func cdStaysKnown(call shellCall) bool {
	return knownWords(call) && len(call.words) <= 2 && !slices.ContainsFunc(call.words[1:], isOptionOrDash)
}

func isOptionOrDash(word string) bool {
	return strings.HasPrefix(word, "-")
}

var findWrites = nameSet("-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls", "-rm",
	"-files0-from")

func findReads(call shellCall) bool {
	if !knownWords(call) {
		return false
	}
	for _, word := range call.words[1:] {
		if findWrites[word] || strings.HasPrefix(word, "-exec") || strings.HasPrefix(word, "-ok") || strings.HasPrefix(word, "-fprint") {
			return false
		}
	}
	return true
}

var uniqTable = optionTable{flags: optionSets(
	options(noValue, "-c", "--count", "-d", "--repeated", "-D", "-i", "--ignore-case", "-u", "--unique", "-z",
		"--zero-terminated"),
	options(inlineValue, "--all-repeated", "--group"),
	options(countValue, "-f", "--skip-fields", "-s", "--skip-chars", "-w", "--check-chars"),
)}

// uniqReads takes only standard input: uniq writes to a second file it is named.
func uniqReads(call shellCall) bool {
	if !knownWords(call) {
		return false
	}
	operands, ok := uniqTable.operands(call.words[1:])
	return ok && len(operands) == 0
}

var (
	plainNumber      = regexp.MustCompile(`^[+-]?[0-9]+(?:\.[0-9]+)?$`)
	printfEscapeCode = regexp.MustCompile(`\\(?:x[0-9A-Fa-f]{1,2}|[0-7]{1,3})`)
)

// printfPrints refuses -v, which assigns a variable, and a format whose arguments bash reads as arithmetic unless each is a plain number.
func printfPrints(call shellCall) bool {
	if !knownWords(call) || len(call.words) < 2 {
		return false
	}
	args := call.words[1:]
	if args[0] == "--" {
		args = args[1:]
	} else if isOption(args[0]) {
		return false
	}
	if len(args) == 0 {
		return false
	}
	format := args[0]
	if strings.Contains(format, "$") || strings.Contains(format, `\u`) || strings.Contains(format, `\U`) || escapeSpellsConversion(format) {
		return false
	}
	numeric, ok := printfConversions(format)
	if !ok {
		return false
	}
	if numeric {
		for _, arg := range args[1:] {
			if !plainNumber.MatchString(arg) {
				return false
			}
		}
	}
	return true
}

func escapeSpellsConversion(format string) bool {
	for _, escape := range printfEscapeCode.FindAllString(format, -1) {
		base, digits := 8, escape[1:]
		if digits[0] == 'x' {
			base, digits = 16, digits[1:]
		}
		if n, err := strconv.ParseUint(digits, base, 8); err != nil || n == '%' {
			return true
		}
	}
	return false
}

// printfConversions reports whether a format holds a conversion other than a string one, or a * width or precision; ok is false for one it doesn't know.
func printfConversions(format string) (numeric, ok bool) {
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		if i++; i < len(format) && format[i] == '%' {
			continue
		}
		for i < len(format) && strings.IndexByte("-+ #0", format[i]) >= 0 {
			i++
		}
		for i < len(format) && (format[i] == '*' || format[i] == '.' || format[i] >= '0' && format[i] <= '9') {
			numeric = numeric || format[i] == '*'
			i++
		}
		if i == len(format) {
			return false, false
		}
		switch c := format[i]; {
		case strings.IndexByte("sbqc", c) >= 0:
		case strings.IndexByte("diouxXeEfFgGaAn", c) >= 0:
			numeric = true
		case c == '(':
			end := strings.IndexByte(format[i:], ')')
			if end < 0 || i+end+1 == len(format) || format[i+end+1] != 'T' {
				return false, false
			}
			i += end + 1
			numeric = true
		default:
			return false, false
		}
	}
	return numeric, true
}

var (
	jqSwitches = nameSet("--null-input", "--raw-input", "--slurp", "--compact-output", "--raw-output", "--raw-output0",
		"--join-output", "--ascii-output", "--sort-keys", "--color-output", "--monochrome-output", "--tab", "--unbuffered",
		"--stream", "--stream-errors", "--seq", "--exit-status", "--binary", "--args", "--jsonargs", "--version",
		"--build-configuration", "--help")
	jqShortSwitches = "nRscrjaSCMebVh"
	jqNamedValues   = map[string]int{"--indent": 1, "--arg": 2, "--argjson": 2}
	jqReadsMore     = regexp.MustCompile(`\$\s*ENV|(?:^|[^.$A-Za-z0-9_])(?:env|include|import|modulemeta)(?:[^A-Za-z0-9_]|$)`)
)

// jqReads takes options, then a filter that reads nothing beyond jq's input, then the files to read.
func jqReads(call shellCall) bool {
	if !knownWords(call) {
		return false
	}
	args := call.words[1:]
	i := 0
	for ; i < len(args) && isOption(args[i]); i++ {
		word := args[i]
		if word == "--" {
			i++
			break
		}
		if n, ok := jqNamedValues[word]; ok {
			if i += n; i >= len(args) {
				return false
			}
			if word == "--indent" && !countDigits.MatchString(args[i]) {
				return false
			}
			continue
		}
		if jqSwitches[word] {
			continue
		}
		if strings.HasPrefix(word, "--") {
			return false
		}
		for _, letter := range word[1:] {
			if !strings.ContainsRune(jqShortSwitches, letter) {
				return false
			}
		}
	}
	if i >= len(args) || !jqFilterStaysInInput(args[i]) {
		return false
	}
	return !slices.ContainsFunc(args[i+1:], isOption)
}

func jqFilterStaysInInput(filter string) bool {
	return !strings.Contains(filter, "`") && !jqReadsMore.MatchString(filter)
}
