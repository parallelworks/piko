package serverapi

import (
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestATranscriptTagNamesTheWholeTranscript(t *testing.T) {
	transcript := func() *SessionDetail {
		return &SessionDetail{
			Id:      "a",
			Name:    "one",
			History: []HistoryItem{{Kind: "user", Text: "first"}, {Kind: "assistant", Text: "second"}},
		}
	}
	tag := TranscriptTag(transcript())
	require.NotEmpty(t, tag)
	require.Equal(t, tag, TranscriptTag(transcript()))

	for name, change := range map[string]func(*SessionDetail){
		"its session":       func(d *SessionDetail) { d.Name = "two" },
		"what is beside it": func(d *SessionDetail) { d.LastSeq = 1 },
		"an item":           func(d *SessionDetail) { d.History[1].StartLine = 3 },
		"the order":         func(d *SessionDetail) { d.History[0], d.History[1] = d.History[1], d.History[0] },
		"an item fewer":     func(d *SessionDetail) { d.History = d.History[:1] },
		"an item split": func(d *SessionDetail) {
			d.History = append(d.History[:1], HistoryItem{Kind: "assistant"}, HistoryItem{Kind: "assistant", Text: "second"})
		},
		"a line break": func(d *SessionDetail) { d.History[0].Text = "first\n" },
	} {
		changed := transcript()
		change(changed)
		require.NotEqual(t, tag, TranscriptTag(changed), name)
	}

	unchanged := transcript()
	TranscriptTag(unchanged)
	require.Equal(t, transcript(), unchanged, "tagging a transcript changed it")
}

// A long transcript is tens of megabytes as JSON, and a reader that already holds it asks only
// whether it still does.
func TestATranscriptTagIsNotWrittenFromTheWholeTranscriptAtOnce(t *testing.T) {
	const items, itemBytes = 2000, 4 << 10
	detail := &SessionDetail{History: make([]HistoryItem, items)}
	for i := range detail.History {
		detail.History[i] = HistoryItem{Kind: "tool_result", Text: strings.Repeat("x", itemBytes)}
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	tag := TranscriptTag(detail)
	runtime.ReadMemStats(&after)

	require.NotEmpty(t, tag)
	// The race detector drops one pooled buffer in four, so an item's buffer is made again that often.
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(items*itemBytes), "less than the transcript itself")
}
