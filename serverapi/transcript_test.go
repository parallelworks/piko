package serverapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func kinds(kinds ...string) []HistoryItem {
	history := make([]HistoryItem, len(kinds))
	for i, kind := range kinds {
		history[i] = HistoryItem{Kind: kind, Text: strconv.Itoa(i)}
	}
	return history
}

// A reader folds a history's results onto its calls in order, so the end of a history starts
// where every call before it has its result.
func TestTailStartNeverPartsAResultFromItsCall(t *testing.T) {
	const user, text, call, result = "user", "assistant", "tool_call", "tool_result"
	for name, c := range map[string]struct {
		history []HistoryItem
		n, want int
	}{
		"a history no longer than the tail is all tail": {kinds(user, text, call, result), 4, 0},
		"an empty history":                  {nil, 3, 0},
		"the item that many from the end":   {kinds(user, text, text, text, text), 2, 3},
		"not a result":                      {kinds(user, call, result, text, call, result, text), 2, 6},
		"not between a call and its result": {kinds(user, call, result, call, result, text, text), 3, 5},
		"a call, whose result follows it":   {kinds(user, call, result, call, result, text, text), 4, 3},
		"not between calls made together":   {kinds(user, text, call, call, result, result, text), 4, 6},
		// The turn is still waiting on its call, so nothing near the end starts cleanly.
		"the last clean start before, failing one": {kinds(user, text, call, result, text, call, call, result), 3, 5},
		"the whole history, failing any":           {kinds(call, call, result), 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			at := TailStart(c.history, c.n)
			require.Equal(t, c.want, at)
			open := 0
			for _, item := range c.history[:at] {
				switch item.Kind {
				case call:
					open++
				case result:
					open--
				}
			}
			assert.Zero(t, open, "every call before the tail has its result")
		})
	}
}

type wholeTranscript struct {
	Tail  SessionDetail `json:"tail"`
	Older []HistoryItem `json:"older"`
}

func writeTailFirst(t *testing.T, tail SessionDetail, older []HistoryItem, escapeHTML bool) []byte {
	t.Helper()
	var out bytes.Buffer
	w := NewTranscriptWriter(&out, escapeHTML)
	require.NoError(t, w.Tail(tail))
	for i := range older {
		require.NoError(t, w.Older(&older[i]))
	}
	require.NoError(t, w.End())
	return out.Bytes()
}

// The pieces add up to what a reader of the whole answer reads, and the tail, written first,
// is whole before the older history starts.
func TestATranscriptIsWrittenAndReadTailFirst(t *testing.T) {
	history := kinds("user", "assistant", "tool_call", "tool_result", "assistant")
	history[1].Text = "<b>a & b</b>"
	tail := SessionDetail{Id: "20260909-120000-aaaa", Name: "x", History: history[3:], LastSeq: 9}
	older := history[:3]

	written := writeTailFirst(t, tail, older, true)
	whole, err := json.Marshal(wholeTranscript{Tail: tail, Older: older})
	require.NoError(t, err)
	assert.Equal(t, string(whole), string(written), "escaped as json.Marshal escapes")

	unescaped := writeTailFirst(t, tail, older, false)
	assert.Contains(t, string(unescaped), `<b>a & b</b>`)
	var read wholeTranscript
	require.NoError(t, json.Unmarshal(unescaped, &read))
	assert.Equal(t, wholeTranscript{Tail: tail, Older: older}, read)

	head, _, found := bytes.Cut(written, []byte(`,"older":[`))
	require.True(t, found)
	var early struct{ Tail SessionDetail }
	require.NoError(t, json.Unmarshal(append(head, '}'), &early))
	assert.Equal(t, tail, early.Tail)

	r := NewTranscriptReader(bytes.NewReader(unescaped))
	var gotTail SessionDetail
	require.NoError(t, r.Tail(&gotTail))
	assert.Equal(t, tail, gotTail)
	var gotOlder []HistoryItem
	for {
		var item HistoryItem
		err := r.Older(&item)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		gotOlder = append(gotOlder, item)
	}
	assert.Equal(t, older, gotOlder)

	empty := writeTailFirst(t, tail, nil, true)
	assert.Contains(t, string(empty), `,"older":[]}`)
	r = NewTranscriptReader(bytes.NewReader(empty))
	require.NoError(t, r.Tail(&gotTail))
	var item HistoryItem
	assert.ErrorIs(t, r.Older(&item), io.EOF)
}

// An item read into one that held another keeps nothing of it.
func TestATranscriptReaderReadsEachItemAfresh(t *testing.T) {
	older := []HistoryItem{{Kind: "tool_call", ToolName: "Read", Text: "a"}, {Kind: "user", Text: "b"}}
	r := NewTranscriptReader(bytes.NewReader(writeTailFirst(t, SessionDetail{}, older, false)))
	require.NoError(t, r.Tail(&SessionDetail{}))
	var item HistoryItem
	require.NoError(t, r.Older(&item))
	require.NoError(t, r.Older(&item))
	assert.Equal(t, older[1], item)
}

// An answer cut off between its items reads as cut off, not as the end of its history.
func TestATranscriptCutShortIsNotReadAsWhole(t *testing.T) {
	older := []HistoryItem{{Kind: "user", Text: "a"}, {Kind: "assistant", Text: "b"}}
	whole := writeTailFirst(t, SessionDetail{}, older, false)
	for _, cut := range []string{`}`, `]}`} {
		body, found := bytes.CutSuffix(whole, []byte(cut))
		require.True(t, found)
		r := NewTranscriptReader(bytes.NewReader(body))
		require.NoError(t, r.Tail(&SessionDetail{}))
		var item HistoryItem
		require.NoError(t, r.Older(&item))
		require.NoError(t, r.Older(&item))
		err := r.Older(&item)
		require.Error(t, err, "cut before %q", cut)
		assert.NotErrorIs(t, err, io.EOF, "cut before %q", cut)
	}
}

func TestATranscriptReaderRefusesAnotherShape(t *testing.T) {
	for name, body := range map[string]string{
		"a whole session":       `{"id":"20260909-120000-aaaa","history":[]}`,
		"older first":           `{"older":[],"tail":{}}`,
		"older that is no list": `{"tail":{},"older":{}}`,
		"cut short":             `{"tail":{"id":"20260909`,
	} {
		t.Run(name, func(t *testing.T) {
			assert.Error(t, NewTranscriptReader(strings.NewReader(body)).Tail(&SessionDetail{}))
		})
	}
}
