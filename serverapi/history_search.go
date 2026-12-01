package serverapi

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SearchHistory is the index of each item whose text a reader sees holds query, ignoring case as
// Unicode's simple case folding does: at most limit of them, the nearest the end, ascending, and
// whether more matched before them. A tool call's arguments are searched in their values, as
// decoded, and not their keys; images, start lines and the like are not text.
func SearchHistory(history []HistoryItem, query string, limit int) ([]int, bool) {
	if query == "" {
		return nil, false
	}
	m := newFoldMatcher(query)
	var matches []int
	for i := len(history) - 1; i >= 0; i-- {
		if !m.item(&history[i]) {
			continue
		}
		if len(matches) == limit {
			slices.Reverse(matches)
			return matches, true
		}
		matches = append(matches, i)
	}
	slices.Reverse(matches)
	return matches, false
}

// foldMatcher finds a query in text by the rarest of its characters, in each of its cases, and
// then compares the rest around it.
type foldMatcher struct {
	query []rune
	// anchor is the index in query of the character looked for, and needles its cases.
	anchor  int
	needles []string
	next    []int
	// escaped: JSON may write the query otherwise than as itself.
	escaped bool
}

func newFoldMatcher(query string) *foldMatcher {
	m := &foldMatcher{query: []rune(query)}
	best := -1
	for i, r := range m.query {
		if score := foldCommonness(r); best < 0 || score < best {
			m.anchor, best = i, score
		}
	}
	for _, r := range foldOrbit(m.query[m.anchor]) {
		m.needles = append(m.needles, string(r))
	}
	m.next = make([]int, len(m.needles))
	m.escaped = strings.ContainsFunc(query, func(r rune) bool {
		return r < ' ' || r >= utf8.RuneSelf || strings.ContainsRune(`"\<>&`, r)
	})
	return m
}

// foldOrbit is r and every character Unicode's simple case folding takes it to.
func foldOrbit(r rune) []rune {
	orbit := []rune{r}
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		orbit = append(orbit, f)
	}
	return orbit
}

// letterFrequency is about how often each letter appears in English, per thousand letters.
var letterFrequency = [26]int{82, 15, 28, 43, 127, 22, 20, 61, 70, 2, 8, 40, 24, 67, 75, 19, 1, 60, 63, 91, 28, 10, 24, 2, 20, 1}

// foldCommonness is about how often r appears in a transcript in any of its cases.
func foldCommonness(r rune) int {
	score := 0
	for _, c := range foldOrbit(r) {
		switch {
		case c == ' ':
			score += 180
		case c == '\n' || c == '\t':
			score += 30
		case 'a' <= c && c <= 'z':
			score += letterFrequency[c-'a']
		case 'A' <= c && c <= 'Z':
			score += letterFrequency[c-'A']/10 + 1
		case c < utf8.RuneSelf:
			score += 8
		default:
			score++
		}
	}
	return score
}

func (m *foldMatcher) item(h *HistoryItem) bool {
	if m.in(h.Text) || m.in(h.ToolName) || m.in(h.PlanBody) || m.inArgs(h.ToolArgs) {
		return true
	}
	for i := range h.Pastes {
		if m.in(h.Pastes[i].Text) {
			return true
		}
	}
	if d := h.Decision; d != nil {
		return m.in(d.Action) || m.in(d.Note) || m.in(d.Rationale) || m.in(d.Username)
	}
	return false
}

func (m *foldMatcher) in(text string) bool {
	if text == "" {
		return false
	}
	for k := range m.next {
		m.next[k] = -2
	}
	pos := 0
	for {
		best, size := -1, 0
		for k, needle := range m.needles {
			if m.next[k] == -1 {
				continue
			}
			if m.next[k] < pos {
				at := strings.Index(text[pos:], needle)
				if at < 0 {
					m.next[k] = -1
					continue
				}
				m.next[k] = pos + at
			}
			if best < 0 || m.next[k] < best {
				best, size = m.next[k], len(needle)
			}
		}
		if best < 0 {
			return false
		}
		if m.matchesAt(text, best, size) {
			return true
		}
		pos = best + 1
	}
}

// matchesAt reports whether the query is in text with its anchor at p, size bytes long.
func (m *foldMatcher) matchesAt(text string, p, size int) bool {
	i := p + size
	for _, r := range m.query[m.anchor+1:] {
		if i >= len(text) {
			return false
		}
		c, n := utf8.DecodeRuneInString(text[i:])
		if !foldEqual(c, r) {
			return false
		}
		i += n
	}
	i = p
	for k := m.anchor - 1; k >= 0; k-- {
		if i <= 0 {
			return false
		}
		c, n := utf8.DecodeLastRuneInString(text[:i])
		if !foldEqual(c, m.query[k]) {
			return false
		}
		i -= n
	}
	return true
}

func foldEqual(a, b rune) bool {
	if a == b {
		return true
	}
	if a < utf8.RuneSelf && b < utf8.RuneSelf {
		if 'A' <= a && a <= 'Z' {
			a += 'a' - 'A'
		}
		if 'A' <= b && b <= 'Z' {
			b += 'a' - 'A'
		}
		return a == b
	}
	for f := unicode.SimpleFold(a); f != a; f = unicode.SimpleFold(f) {
		if f == b {
			return true
		}
	}
	return false
}

// inArgs searches a tool call's arguments as a reader sees them: each string value, decoded,
// and not the keys. Arguments that are no JSON object or array are searched as they are.
func (m *foldMatcher) inArgs(args string) bool {
	trimmed := strings.TrimLeftFunc(args, unicode.IsSpace)
	if trimmed == "" || (trimmed[0] != '{' && trimmed[0] != '[') {
		return m.in(args)
	}
	// A query JSON writes as itself is in a value only if it is in the arguments.
	if !m.escaped && !m.in(args) {
		return false
	}
	return jsonStringValues(trimmed, m.in)
}

// jsonStringValues reports whether match holds for any string value in doc, decoded.
func jsonStringValues(doc string, match func(string) bool) bool {
	var containers [16]bool
	objects := containers[:0]
	key := false
	for i := 0; i < len(doc); i++ {
		switch doc[i] {
		case '{':
			objects = append(objects, true)
			key = true
		case '[':
			objects = append(objects, false)
			key = false
		case '}', ']':
			if len(objects) > 0 {
				objects = objects[:len(objects)-1]
			}
			key = false
		case ',':
			key = len(objects) > 0 && objects[len(objects)-1]
		case ':':
			key = false
		case '"':
			end := stringEnd(doc, i)
			if !key {
				value := doc[i+1 : min(end, len(doc))]
				if strings.IndexByte(value, '\\') >= 0 && end < len(doc) {
					var decoded string
					if json.Unmarshal([]byte(doc[i:end+1]), &decoded) == nil {
						value = decoded
					}
				}
				if match(value) {
					return true
				}
			}
			i = end
		}
	}
	return false
}

// stringEnd is the index of the quote that closes the JSON string opened at start, or len(doc).
func stringEnd(doc string, start int) int {
	j := start + 1
	for {
		k := strings.IndexByte(doc[j:], '"')
		if k < 0 {
			return len(doc)
		}
		j += k
		backslashes := 0
		for b := j - 1; b > start && doc[b] == '\\'; b-- {
			backslashes++
		}
		if backslashes%2 == 0 {
			return j
		}
		j++
	}
}
