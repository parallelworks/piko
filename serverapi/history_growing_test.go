package serverapi

import (
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The names of a history followed as it grows are those of the same history read once, and each item is hashed once.
func TestAGrowingHistoryIsNamedAsOneReadWhole(t *testing.T) {
	var growing GrowingHistory
	var history []HistoryItem
	for i := range 40 {
		history = append(history, HistoryItem{Kind: "assistant", Text: "answer " + strconv.Itoa(i)}, HistoryItem{Kind: "user", Text: "ask " + strconv.Itoa(i), FromMain: i%2 == 0})
		n := len(history)
		require.Equal(t, HistoryPrefixes(history, 0, n/3, n/2, n-1), growing.Prefixes(history, 0, n/3, n/2, n-1))
		require.Len(t, growing.hashed, n-1)
	}
	assert.Equal(t, []string{HistoryPrefix(history), HistoryPrefix(nil), HistoryPrefix(history[:9])}, growing.Prefixes(history, len(history), 0, 9), "in any order")

	hashed := growing.hash
	growing.Prefixes(history, len(history))
	assert.Same(t, hashed, growing.hash, "a history that still stands goes on from what was hashed")

	history[4].Text = "rewritten"
	assert.Equal(t, HistoryPrefixes(history, 4, 5, len(history)), growing.Prefixes(history, 4, 5, len(history)))
	assert.NotSame(t, hashed, growing.hash)
	history = history[:6]
	assert.Equal(t, HistoryPrefixes(history, 2, 6), growing.Prefixes(history, 2, 6))
	history = append(history, HistoryItem{Kind: "notice", Text: "another way on"})
	assert.Equal(t, HistoryPrefix(history), growing.Prefixes(history, len(history))[0])
}

func TestSettledStopsAtTheEarliestCallWithNoResult(t *testing.T) {
	call := func(id string) HistoryItem { return HistoryItem{Kind: "tool_call", CallId: id} }
	result := func(id string) HistoryItem { return HistoryItem{Kind: "tool_result", CallId: id} }
	text := HistoryItem{Kind: "assistant", Text: "a"}
	long := []HistoryItem{text, call("slow")}
	for i := range 300 {
		id := strconv.Itoa(i)
		long = append(long, call(id), result(id), text)
	}
	for name, c := range map[string]struct {
		history []HistoryItem
		want    int
	}{
		"nothing":                      {nil, 0},
		"one item":                     {[]HistoryItem{text}, 0},
		"the last item is not settled": {[]HistoryItem{text, text, text}, 2},
		"a call and its result":        {[]HistoryItem{text, call("a"), result("a")}, 1},
		"after a call and its result":  {[]HistoryItem{text, call("a"), result("a"), text}, 3},
		"a call waits":                 {[]HistoryItem{text, call("a")}, 1},
		"a batch's first call waits":   {[]HistoryItem{text, call("a"), call("b"), result("b"), text}, 1},
		"a batch's last call waits":    {[]HistoryItem{text, call("a"), call("b"), result("a"), text}, 1},
		"a call long past waits":       {long, 1},
		"that call has its result":     {append(slices.Clip(long), result("slow"), text), len(long) + 1},
		"another's result is not its":  {[]HistoryItem{text, call("a"), result("gone"), text, text}, 1},
		"an older pw names no calls":   {[]HistoryItem{text, {Kind: "tool_call"}, {Kind: "tool_result"}, text, text}, 4},
		"one unnamed waits":            {[]HistoryItem{text, {Kind: "tool_call"}, text, text}, 1},
	} {
		assert.Equal(t, c.want, SettledAt(c.history), name)
	}
}
