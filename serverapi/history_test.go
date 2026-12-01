package serverapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sampleHistory() []HistoryItem {
	return []HistoryItem{
		{Kind: "user", Text: "fix the build", Images: []ImageContent{{Mime: "image/png", Data: []byte("png"), Ref: "r1"}}},
		{Kind: "thinking", Text: "look first", DurationMs: 12},
		{Kind: "tool_call", ToolName: "EditFile", ToolArgs: `{"path":"a.go"}`, CallId: "c1", StartLine: 7, Decision: &ToolDecision{CallId: "c1", By: DecisionByUser, Status: DecisionApproved}},
		{Kind: "tool_result", Text: "ok"},
		{Kind: "plan_view", Text: "/plans/p.md", ToolName: "/plan", PlanBody: "# Plan"},
		{Kind: "assistant", Text: "done", TurnId: "t1"},
		{Kind: "user", Text: "and the tests", FromMain: true},
	}
}

// The prefix names what a reader holds of a history, so it moves when what came before is
// rewritten and holds while the history only grows, or while what the daemon works out anew on
// each read changes.
func TestTheHistoryPrefixNamesOnlyWhatARewriteChanges(t *testing.T) {
	history := sampleHistory()
	prefix := HistoryPrefix(history)
	require.Len(t, prefix, 16, "12 bytes, base64url")

	for name, change := range map[string]func(h []HistoryItem){
		"an edit's start line":   func(h []HistoryItem) { h[2].StartLine = 99 },
		"a plan as it reads now": func(h []HistoryItem) { h[4].PlanBody = "# Another plan" },
		"an image's preview":     func(h []HistoryItem) { h[0].Images[0].Data = nil },
		"a decision":             func(h []HistoryItem) { h[2].Decision = nil },
	} {
		h := sampleHistory()
		change(h)
		assert.Equal(t, prefix, HistoryPrefix(h), "%s leaves it", name)
	}

	for name, change := range map[string]func(h []HistoryItem) []HistoryItem{
		"a kind":      func(h []HistoryItem) []HistoryItem { h[5].Kind = "error"; return h },
		"a text":      func(h []HistoryItem) []HistoryItem { h[3].Text = "failed"; return h },
		"a tool":      func(h []HistoryItem) []HistoryItem { h[2].ToolName = "WriteFile"; return h },
		"arguments":   func(h []HistoryItem) []HistoryItem { h[2].ToolArgs = `{"path":"b.go"}`; return h },
		"a call id":   func(h []HistoryItem) []HistoryItem { h[2].CallId = "c2"; return h },
		"a turn":      func(h []HistoryItem) []HistoryItem { h[5].TurnId = "t2"; return h },
		"who sent it": func(h []HistoryItem) []HistoryItem { h[6].FromMain = false; return h },
		"the order":   func(h []HistoryItem) []HistoryItem { h[0], h[1] = h[1], h[0]; return h },
		"one less":    func(h []HistoryItem) []HistoryItem { return append(h[:1], h[2:]...) },
		"one more":    func(h []HistoryItem) []HistoryItem { return append(h, HistoryItem{Kind: "notice"}) },
		"text moved":  func(h []HistoryItem) []HistoryItem { h[3].Text, h[3].ToolName = "o", "k"; return h },
	} {
		assert.NotEqual(t, prefix, HistoryPrefix(change(sampleHistory())), "%s moves it", name)
	}

	grown := append(sampleHistory(), HistoryItem{Kind: "assistant", Text: "more"})
	assert.Equal(t, prefix, HistoryPrefix(grown[:len(history)]), "what came before holds as the history grows")
	assert.Equal(t, []string{HistoryPrefix(nil), HistoryPrefix(history[:3]), prefix}, HistoryPrefixes(history, 0, 3, len(history)))
	assert.NotEqual(t, HistoryPrefix(nil), HistoryPrefix(history[:1]))
}
