package serverapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// A reader of a long session reads the end of its history, then pages of what came before as it
// scrolls back. Each answer carries the prefix of the history before it, which the reader sends
// back with its next request: an append leaves it as it was, and a rewrite of what the reader
// holds, such as a rewind, changes it.

const (
	// OlderOmit asks a transcript read for the end of the history alone.
	OlderOmit = "omit"
	// MaxHistoryPageItems and MaxHistoryPageBytes bound a page, which holds one item at least.
	MaxHistoryPageItems = 400
	MaxHistoryPageBytes = 512 << 10
	// MaxSearchMatches bounds a search's answer to a few tens of kilobytes, more matches than
	// a reader steps through.
	MaxSearchMatches = 5000

	// A composer's history keeps this many prompts and characters of them, so no more is sent.
	composerHistoryEntries = 100
	composerHistoryChars   = 100_000
	compactionMarker       = "[Conversation summary from automatic compaction]"
	imagePlaceholder       = "[Image #"
	// maxSafeInteger is the largest image number a browser reads exactly.
	maxSafeInteger = 1<<53 - 1
)

// HistoryPrefix names a history by what of each item only a rewrite changes.
func HistoryPrefix(history []HistoryItem) string {
	return HistoryPrefixes(history, len(history))[0]
}

// HistoryPrefixes is HistoryPrefix of history[:n] for each of lengths, ascending, read in one
// pass. An edit's start line, a plan as its file reads now, an image's preview and a decision
// are left out: a read works each out anew, and they change with no change to the history.
func HistoryPrefixes(history []HistoryItem, lengths ...int) []string {
	const flushAt = 64 << 10
	hash := sha256.New()
	buf := make([]byte, 0, flushAt)
	prefixes := make([]string, 0, len(lengths))
	at := 0
	for _, n := range lengths {
		for ; at < n; at++ {
			buf = lastingOf(&history[at]).appendTo(buf)
			if len(buf) >= flushAt {
				hash.Write(buf)
				buf = buf[:0]
			}
		}
		hash.Write(buf)
		buf = buf[:0]
		prefixes = append(prefixes, prefixName(hash))
	}
	return prefixes
}

func prefixName(h hash.Hash) string {
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:12])
}

// lasting is what of an item only a rewrite of the history changes.
type lasting struct {
	kind, text, toolName, toolArgs, callId, turnId string
	fromMain                                       bool
}

func lastingOf(item *HistoryItem) lasting {
	return lasting{kind: item.Kind, text: item.Text, toolName: item.ToolName, toolArgs: item.ToolArgs, callId: item.CallId, turnId: item.TurnId, fromMain: item.FromMain}
}

func (l lasting) appendTo(buf []byte) []byte {
	for _, field := range [...]string{l.kind, l.text, l.toolName, l.toolArgs, l.callId, l.turnId} {
		buf = binary.AppendUvarint(buf, uint64(len(field)))
		buf = append(buf, field...)
	}
	return append(buf, boolByte(l.fromMain))
}

// GrowingHistory is HistoryPrefixes for a history asked about again and again as it grows, such as a running
// subagent's: it hashes only what is new. Comparing what it hashed before with what it is given costs little, as a
// conversation read twice gives the same strings. It is not safe for concurrent use.
type GrowingHistory struct {
	hash   hash.Hash
	hashed []lasting
	// names[n] is the prefix of the first n of hashed.
	names []string
	buf   []byte
}

// Prefixes is HistoryPrefixes(history, lengths...), lengths in any order.
func (g *GrowingHistory) Prefixes(history []HistoryItem, lengths ...int) []string {
	upTo := slices.Max(lengths)
	for i := range min(upTo, len(g.hashed)) {
		if g.hashed[i] != lastingOf(&history[i]) {
			*g = GrowingHistory{}
			break
		}
	}
	if g.hash == nil {
		g.hash = sha256.New()
		g.names = append(g.names, prefixName(g.hash))
	}
	for i := len(g.hashed); i < upTo; i++ {
		item := lastingOf(&history[i])
		g.buf = item.appendTo(g.buf[:0])
		g.hash.Write(g.buf)
		g.hashed = append(g.hashed, item)
		g.names = append(g.names, prefixName(g.hash))
	}
	prefixes := make([]string, len(lengths))
	for i, n := range lengths {
		prefixes[i] = g.names[n]
	}
	return prefixes
}

func boolByte(b bool) byte {
	if b {
		return 1
	}
	return 0
}

// TailFrom is where the end of history begins for a reader that holds it from since: there when
// it starts cleanly no more than 2n items before TailStart(history, n), so what the reader holds
// and what it is sent meet, and otherwise TailStart. A negative since holds nothing.
func TailFrom(history []HistoryItem, n, since int) int {
	at := TailStart(history, n)
	if since < 0 || since > at || since < at-2*n || !startsCleanly(history, since) {
		return at
	}
	return since
}

// SettledAt is how far history stands as it is: what a running turn adds or changes goes after it. It is the last clean
// start, as TailStart finds them, and no later than any call with no result yet, however long ago it was made: TailStart
// counts results rather than matching them to their calls, so one whose call is gone would pass for it.
func SettledAt(history []HistoryItem) int {
	at := TailStart(history, 1)
	answered := map[string]bool{}
	for i, item := range slices.Backward(history) {
		switch {
		case item.Kind == "tool_result":
			answered[item.CallId] = true
		case item.Kind == "tool_call" && item.CallId != "" && !answered[item.CallId]:
			at = min(at, i)
		}
	}
	return at
}

// startsCleanly is TailStart's clean start: every call before at has its result.
func startsCleanly(history []HistoryItem, at int) bool {
	if at == 0 {
		return true
	}
	if at >= len(history) || history[at].Kind == "tool_result" {
		return false
	}
	open := 0
	for i := range history[:at] {
		switch history[i].Kind {
		case "tool_call":
			open++
		case "tool_result":
			open = max(open-1, 0)
		}
	}
	return open == 0
}

// PageStart is where the page of history before `before` begins: as far back as limit items and
// maxBytes of them by size allow, one item at least, at the first clean start TailStart finds
// there. A page with none within its caps reaches back to the one before.
func PageStart(history []HistoryItem, before, limit, maxBytes int, size func(*HistoryItem) int) int {
	from, bytes := before-1, size(&history[before-1])
	for from > 0 && before-from < limit {
		bytes += size(&history[from-1])
		if bytes > maxBytes {
			break
		}
		from--
	}
	return TailStart(history[:before], before-from)
}

// Earlier is what a reader of history from at needs of what came before it, or nil when nothing did.
func Earlier(history []HistoryItem, at int) *HistoryEarlier {
	if at <= 0 {
		return nil
	}
	earlier := &HistoryEarlier{
		Prompts:  recentPrompts(history[:at]),
		ImageSeq: imageSeq(history[:at]),
		Prompt:   PromptBefore(history, at),
		FromMain: slices.ContainsFunc(history[:at], func(item HistoryItem) bool { return item.FromMain }),
	}
	if !slices.ContainsFunc(history[at:], holdsTodos) {
		for _, item := range slices.Backward(history[:at]) {
			if holdsTodos(item) {
				earlier.TodoArgs = item.ToolArgs
				break
			}
		}
	}
	return earlier
}

// holdsTodos is a TodoWrite call whose arguments carry a task list, which a reader pins.
func holdsTodos(item HistoryItem) bool {
	if item.Kind != "tool_call" || item.ToolName != "TodoWrite" {
		return false
	}
	var args struct {
		Todos json.RawMessage `json:"todos"`
	}
	return json.Unmarshal([]byte(item.ToolArgs), &args) == nil && len(args.Todos) > 0 && args.Todos[0] == '['
}

// opensTurn is a prompt a turn answers: not a ! command, nor what piko or Claude Code wrote in the user's place.
func opensTurn(item *HistoryItem) bool {
	if item.Kind != "user" || item.Text == "" {
		return false
	}
	text := strings.TrimLeftFunc(item.Text, unicode.IsSpace)
	return !strings.HasPrefix(text, "<shell-input>") && !strings.HasPrefix(text, "<command-input>") && !strings.HasPrefix(text, compactionMarker)
}

// typedPrompt is a prompt the reader typed, which the composer recalls: not one the main session
// sent a subagent, nor a scheduled task's, nor a command that a prompt hook, say, wrote.
func typedPrompt(item *HistoryItem) bool {
	return opensTurn(item) && !item.FromMain && item.Scheduled == nil && !item.Untyped
}

// recentPrompts is the last of history's typed prompts, oldest first, as many as a composer's
// history keeps: it counts characters as JavaScript does, and keeps none longer than all it holds.
func recentPrompts(history []HistoryItem) []string {
	var prompts []string
	chars := 0
	for i := len(history) - 1; i >= 0 && len(prompts) < composerHistoryEntries; i-- {
		if !typedPrompt(&history[i]) {
			continue
		}
		n := utf16Len(history[i].Text)
		if n > composerHistoryChars {
			continue
		}
		if chars+n > composerHistoryChars {
			break
		}
		chars += n
		prompts = append(prompts, history[i].Text)
	}
	slices.Reverse(prompts)
	return prompts
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}

// imageSeq is the highest N of an [Image #N] a user message names, as a browser reads N.
func imageSeq(history []HistoryItem) int {
	seq := 0
	for i := range history {
		if history[i].Kind != "user" {
			continue
		}
		text := history[i].Text
		for {
			at := strings.Index(text, imagePlaceholder)
			if at < 0 {
				break
			}
			text = text[at+len(imagePlaceholder):]
			digits := 0
			for digits < len(text) && '0' <= text[digits] && text[digits] <= '9' {
				digits++
			}
			if digits == 0 || digits == len(text) || text[digits] != ']' {
				continue
			}
			if n, err := strconv.ParseInt(text[:digits], 10, 64); err == nil && n <= maxSafeInteger {
				seq = max(seq, int(n))
			}
		}
	}
	return seq
}

// PromptBefore is the last prompt before history[at], which a reader pins over it, when history[at]
// is not one itself. A turn no prompt opened, such as one a background agent's result woke, still
// pins the prompt before it, as the terminal does.
func PromptBefore(history []HistoryItem, at int) string {
	if at < len(history) && opensTurn(&history[at]) {
		return ""
	}
	for i := at - 1; i >= 0; i-- {
		if opensTurn(&history[i]) {
			return history[i].Text
		}
	}
	return ""
}
