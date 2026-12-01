package serverapi

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cleanStart(history []HistoryItem, at int) bool {
	if at == 0 {
		return true
	}
	if at >= len(history) || history[at].Kind == "tool_result" {
		return false
	}
	open := 0
	for _, item := range history[:at] {
		switch item.Kind {
		case "tool_call":
			open++
		case "tool_result":
			open = max(open-1, 0)
		}
	}
	return open == 0
}

// A reader that already holds the history from where an earlier tail began is sent the end from
// there, so what it holds and what it is sent meet; but only so far back.
func TestTheEndOfHistoryStartsWhereItsReaderHoldsIt(t *testing.T) {
	var history []HistoryItem
	for range 10 {
		history = append(history, kinds("user", "tool_call", "tool_call", "tool_result", "tool_result", "assistant", "assistant", "assistant")...)
	}
	at := TailStart(history, 8)
	require.Equal(t, 72, at)
	for name, c := range map[string]struct{ since, want int }{
		"none":                          {-1, at},
		"where the tail starts":         {at, at},
		"a clean start before it":       {61, 61},
		"as far back as twice the end":  {56, 56},
		"further back":                  {53, at},
		"past where it starts":          {77, at},
		"past the history":              {200, at},
		"a result":                      {59, at},
		"between a call and its result": {58, at},
	} {
		got := TailFrom(history, 8, c.since)
		assert.Equal(t, c.want, got, name)
		assert.True(t, cleanStart(history, got), name)
	}
	short := kinds("user", "assistant")
	assert.Equal(t, 0, TailFrom(short, 8, -1))
	assert.Equal(t, 0, TailFrom(short, 8, 1), "a whole history is sent whole")
}

func pageHistory() []HistoryItem {
	var history []HistoryItem
	for i := range 60 {
		history = append(history, HistoryItem{Kind: "user", Text: "prompt " + strconv.Itoa(i)})
		// Calls made together, whose results all follow them.
		for range i % 4 {
			history = append(history, HistoryItem{Kind: "tool_call", ToolName: "Bash"})
		}
		for range i % 4 {
			history = append(history, HistoryItem{Kind: "tool_result", Text: strings.Repeat("x", 10*i)})
		}
		history = append(history, HistoryItem{Kind: "assistant", Text: "answer"})
	}
	return history
}

func itemBytes(item *HistoryItem) int {
	data, _ := json.Marshal(item)
	return len(data)
}

// Each page reaches back as far as its caps allow to where a reader can start drawing it, and
// pages walked back from the end meet each other and reach the start.
func TestAPageOfHistoryStartsCleanlyWithinItsCaps(t *testing.T) {
	history := pageHistory()
	for _, caps := range []struct{ limit, bytes int }{{1, 1 << 20}, {5, 1 << 20}, {400, 1 << 20}, {400, 300}, {400, 1}} {
		before := len(history)
		for before > 0 {
			at := PageStart(history, before, caps.limit, caps.bytes, itemBytes)
			require.Less(t, at, before, "%v: a page always moves back", caps)
			require.True(t, cleanStart(history, at), "%v: page [%d,%d) starts cleanly", caps, at, before)
			size := 0
			for i := at; i < before; i++ {
				size += itemBytes(&history[i])
			}
			fits := before-at <= caps.limit && (size <= caps.bytes || before-at == 1)
			if !fits {
				for i := at + 1; i < before; i++ {
					require.False(t, cleanStart(history, i), "%v: page [%d,%d) is over its caps only for want of a clean start within them, but %d is one", caps, at, before, i)
				}
			}
			if fits && at > 0 {
				wider := at - 1
				for wider > 0 && !cleanStart(history, wider) {
					wider--
				}
				widerSize := size
				for i := wider; i < at; i++ {
					widerSize += itemBytes(&history[i])
				}
				assert.True(t, before-wider > caps.limit || widerSize > caps.bytes, "%v: page [%d,%d) could have reached back to %d", caps, at, before, wider)
			}
			before = at
		}
	}
	assert.Equal(t, 0, PageStart(history, 1, 400, 1<<20, itemBytes))
}

func TestAPageWithNoCleanStartWithinItsCapsReachesBackToOne(t *testing.T) {
	history := kinds("user", "assistant", "tool_call", "tool_call", "tool_call", "tool_result", "tool_result", "tool_result", "assistant")
	assert.Equal(t, 2, PageStart(history, 8, 2, 1<<20, itemBytes), "calls are never parted from their results")
	assert.Equal(t, 8, PageStart(history, 9, 2, 1<<20, itemBytes))
	headless := kinds("tool_result", "tool_result", "assistant")
	assert.Equal(t, 0, PageStart(headless, 2, 1, 1<<20, itemBytes), "a history that opens on results is read from its start")
}
