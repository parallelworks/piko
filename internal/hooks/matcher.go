package hooks

import (
	"regexp"
	"strings"
)

// matcher semantics: empty or "*" matches all;
// a bare word is an exact match; "|" or "," separates a list of exact matches;
// anything else is an unanchored regex. Case-sensitive throughout.
type matcher struct {
	raw      string
	matchAll bool
	exact    map[string]struct{}
	re       *regexp.Regexp
}

func isBareWord(s string) bool {
	if s == "" {
		return false
	}
	// "-" and " " are included so names like "code-reviewer" match exactly
	// instead of compiling to an unanchored substring regex.
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == ' ' {
			continue
		}
		return false
	}
	return true
}

func compileMatcher(s string) (matcher, error) {
	m := matcher{raw: s}
	if s == "" || s == "*" {
		m.matchAll = true
		return m, nil
	}
	if isBareWord(s) {
		m.exact = map[string]struct{}{s: {}}
		return m, nil
	}
	// A "|" or "," separated list of bare words is a set of exact matches;
	// otherwise the string is a regex (which "Edit|Write" also happens to be —
	// the set form just avoids regex quirks for the common case).
	if sep := listSeparator(s); sep != "" {
		parts := strings.Split(s, sep)
		exact := make(map[string]struct{}, len(parts))
		allBare := true
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if !isBareWord(p) {
				allBare = false
				break
			}
			exact[p] = struct{}{}
		}
		if allBare {
			m.exact = exact
			return m, nil
		}
	}
	re, err := regexp.Compile(s)
	if err != nil {
		return m, err
	}
	m.re = re
	return m, nil
}

func listSeparator(s string) string {
	if strings.Contains(s, ",") {
		return ","
	}
	if strings.Contains(s, "|") {
		return "|"
	}
	return ""
}

func (m matcher) matches(v string) bool {
	if m.matchAll {
		return true
	}
	if m.exact != nil {
		_, ok := m.exact[v]
		return ok
	}
	if m.re != nil {
		return m.re.MatchString(v)
	}
	return false
}
