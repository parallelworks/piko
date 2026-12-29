package skilldef

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/parallelworks/piko/problems"
)

// ResolveTemplate substitutes placeholders — $ARGUMENTS/$ARGS (full
// string), $ARGUMENTS[N]/$N (0-based, shell-quote-aware), $name (declared in
// argNames) — and reports whether an expanded placeholder consumed the full
// argument string. Indexed and named placeholders don't count: callers append
// the raw arguments so extra text is never silently dropped. An odd-length
// backslash run escapes the placeholder ("\$1" stays literal, "$100" is prose).
func ResolveTemplate(body, args string, argNames []string) (out string, fullArgsConsumed bool) {
	out, fullArgsConsumed, _ = resolveTemplate(body, args, argNames)
	return out, fullArgsConsumed
}

// argumentsLine leads the arguments a body doesn't consume whole.
const argumentsLine = "\n\nARGUMENTS: "

// resolveBody fills args into body. It appends ARGUMENTS: unless the body consumed the whole string, so indexed placeholders never drop the rest.
func resolveBody(body, args string, argNames []string) string {
	body, fullArgsConsumed := ResolveTemplate(body, args, argNames)
	if args != "" && !fullArgsConsumed {
		body += argumentsLine + args
	}
	return body
}

// expandBody is resolveBody with the shell placeholders of body itself replaced by what run returns for their commands. It looks for them before args go in, so one that args hold or complete stays text.
func expandBody(body, args string, argNames []string, run func(command string) string) string {
	consumed := false
	fill := func(text string) string {
		text, full := ResolveTemplate(text, args, argNames)
		consumed = consumed || full
		return text
	}
	body = mapShell(body, fill, func(open, command, end string) string {
		return mapLeadingShell(open+fill(command)+end, run)
	})
	if args != "" && !consumed {
		body += argumentsLine + args
	}
	return body
}

// KeepArguments puts the parts of args that only a shell command took on expanded's ARGUMENTS: line. resolved is the prompt ResolvePrompt or ResolveCommandPrompt returned for args, and expanded is that prompt after its shell placeholders ran.
func KeepArguments(resolved, expanded, args string, parts []string) string {
	end := ""
	if strings.HasSuffix(resolved, skillPromptEnd) {
		end = skillPromptEnd
	}
	hasLine := strings.HasSuffix(resolved, argumentsLine+args+end)
	expanded = strings.TrimSuffix(expanded, end)
	for _, part := range parts {
		if strings.Contains(expanded, part) {
			continue
		}
		if !hasLine {
			expanded += argumentsLine + args
			break
		}
		// A shell placeholder in args took it, so the line holds that command's output instead.
		expanded += "\n" + part
	}
	return expanded + end
}

// ValidateTemplateArgs rejects args with malformed quoting where body reads them one by one or puts them in a shell command. It runs no command.
func ValidateTemplateArgs(body, args string, argNames []string) error {
	if _, _, err := resolveTemplate(body, args, argNames); err != nil {
		return err
	}
	return validateShellArgs(body, args, argNames)
}

// validateShellArgs rejects arguments that would break a shell block partway through.
func validateShellArgs(body, args string, argNames []string) error {
	var err error
	MapShell(body, func(command string) string {
		if _, full, _ := resolveTemplate(command, args, argNames); full && err == nil {
			_, err = parseArgs(args)
		}
		return ""
	})
	return err
}

func resolveTemplate(body, args string, argNames []string) (out string, fullArgsConsumed bool, err error) {
	nameIndex := make(map[string]int, len(argNames))
	for i, n := range argNames {
		nameIndex[n] = i
	}
	var fields []string
	parsed := false
	match := func(rest string, escaped bool) (string, int, bool, bool) {
		repl, n, full, ok := matchPlaceholder(rest, args, fields, nameIndex)
		if ok && !full && !escaped && !parsed {
			fields, err = parseArgs(args)
			parsed = true
			return matchPlaceholder(rest, args, fields, nameIndex)
		}
		return repl, n, full, ok
	}
	var b strings.Builder
	for i := 0; i < len(body); {
		if body[i] == '\\' {
			k := 1
			for i+k < len(body) && body[i+k] == '\\' {
				k++
			}
			j := i + k
			if j < len(body) && body[j] == '$' {
				if repl, n, full, ok := match(body[j:], k%2 == 1); ok {
					if k%2 == 1 {
						// Odd run: drop the escaping backslash, keep the placeholder
						// literal; the args were not injected, so this never counts
						// as full consumption.
						b.WriteString(body[i : j-1])
						b.WriteString(body[j : j+n])
					} else {
						// Even run: no escape — keep the backslashes and expand.
						b.WriteString(body[i:j])
						b.WriteString(repl)
						fullArgsConsumed = fullArgsConsumed || full
					}
					i = j + n
					continue
				}
			}
			// Not an escaped placeholder: emit the backslashes verbatim.
			b.WriteString(body[i:j])
			i = j
			continue
		}
		if body[i] == '$' {
			if repl, n, full, ok := match(body[i:], false); ok {
				b.WriteString(repl)
				fullArgsConsumed = fullArgsConsumed || full
				i += n
				continue
			}
		}
		b.WriteByte(body[i])
		i++
	}
	return b.String(), fullArgsConsumed, err
}

// matchPlaceholder matches one placeholder at the start of rest (which begins
// with '$'), returning its replacement, byte length, and whether it expands
// the full argument string. An indexed placeholder whose argument wasn't
// provided stays literal; a declared named one becomes empty.
func matchPlaceholder(rest, args string, fields []string, nameIndex map[string]int) (repl string, n int, full, ok bool) {
	if idxRest, found := strings.CutPrefix(rest, "$ARGUMENTS["); found {
		end := strings.IndexByte(idxRest, ']')
		if end > 0 && isAllDigits(idxRest[:end]) {
			n := len("$ARGUMENTS[") + end + 1
			// An Atoi error means digits that overflow int, past any real argument list.
			if idx, err := strconv.Atoi(idxRest[:end]); err == nil && idx < len(fields) {
				return fields[idx], n, false, true
			}
			return rest[:n], n, false, true
		}
		// Not a digit index; fall through so a bare $ARGUMENTS still matches.
	}
	if strings.HasPrefix(rest, "$ARGUMENTS") {
		return args, len("$ARGUMENTS"), true, true
	}
	if strings.HasPrefix(rest, "$ARGS") {
		return args, len("$ARGS"), true, true
	}
	// $N single digit, but not part of a longer number ("$100" is prose).
	if len(rest) >= 2 && rest[1] >= '0' && rest[1] <= '9' &&
		(len(rest) < 3 || rest[2] < '0' || rest[2] > '9') {
		if idx := int(rest[1] - '0'); idx < len(fields) {
			return fields[idx], 2, false, true
		}
		return rest[:2], 2, false, true
	}
	// $name for a declared argument; a declared name with no matching argument
	// expands to empty (undeclared names stay literal).
	if len(rest) >= 2 && isIdentStart(rest[1]) {
		k := 2
		for k < len(rest) && isIdentChar(rest[k]) {
			k++
		}
		if idx, has := nameIndex[rest[1:k]]; has {
			if idx < len(fields) {
				return fields[idx], k, false, true
			}
			return "", k, false, true
		}
	}
	return "", 0, false, false
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentChar(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

// parseArgs applies shell word grouping without performing expansion:
// whitespace separates words, quotes group them, and backslash escapes the
// next character outside single quotes.
func parseArgs(s string) ([]string, error) {
	var fields []string
	var cur strings.Builder
	inSingle, inDouble, escaped, has := false, false, false, false
	flush := func() {
		if has {
			fields = append(fields, cur.String())
			cur.Reset()
			has = false
		}
	}
	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
			has = true
		case inSingle:
			if r == '\'' {
				inSingle = false
			} else {
				cur.WriteRune(r)
			}
		case inDouble:
			switch r {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			default:
				cur.WriteRune(r)
			}
		case r == '\\':
			escaped = true
		case r == '\'':
			inSingle, has = true, true
		case r == '"':
			inDouble, has = true, true
		case unicode.IsSpace(r):
			flush()
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	if escaped {
		return nil, problems.ArgumentsInvalid.New("trailing backslash in arguments")
	}
	if inSingle {
		return nil, problems.ArgumentsInvalid.New("unterminated single quote in arguments")
	}
	if inDouble {
		return nil, problems.ArgumentsInvalid.New("unterminated double quote in arguments")
	}
	flush()
	return fields, nil
}
