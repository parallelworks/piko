package antigravity

import (
	"encoding/json"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

func TestReplyUpdatesHandOnOnlyWhatTheTurnsRequestsTook(t *testing.T) {
	const window = 1000
	report := func(used int64) acp.SessionUpdate {
		return acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{Meta: acp.Meta{"antigravity": json.RawMessage(`{"turnUsage":{"totalTokens":230}}`)}, SessionUpdate: "usage_update", Size: window, Used: used}}
	}
	text, thought := acp.UpdateAgentMessageText("hi"), acp.UpdateAgentThoughtText("hm")
	call := acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{SessionUpdate: "tool_call"}}
	failure := acp.UpdateAgentMessageText("\n⚠ UNAVAILABLE (code 503): The model is overloaded.\n")
	// held is the context the conversation took before the turn, which agy reports again once an option is set.
	held := acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{SessionUpdate: "usage_update", Size: window, Used: 100}}
	for name, tc := range map[string]struct {
		turn   []acp.SessionUpdate
		took   []int64
		failed bool
	}{
		"a reply":            {[]acp.SessionUpdate{held, text, report(110)}, []int64{110}, false},
		"a thought first":    {[]acp.SessionUpdate{held, thought, text, report(110)}, []int64{110}, false},
		"calls with no text": {[]acp.SessionUpdate{held, report(110), call, text, report(120)}, []int64{110, 120}, false},
		// agy reports nothing for a request stopped before the model wrote anything.
		"a request stopped in silence":    {[]acp.SessionUpdate{held}, nil, false},
		"a failed request":                {[]acp.SessionUpdate{held, failure}, nil, true},
		"held reported after the failure": {[]acp.SessionUpdate{failure, held}, nil, true},
		"a failure the model quotes":      {[]acp.SessionUpdate{held, failure, report(110)}, []int64{110}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var took []int64
			var windows int
			r := &replyUpdates{unanswered: func() {}, next: func(u acp.SessionUpdate) {
				if u.UsageUpdate == nil {
					return
				}
				require.EqualValues(t, window, u.UsageUpdate.Size)
				windows++
				if u.UsageUpdate.Used > 0 {
					took = append(took, u.UsageUpdate.Used)
				}
			}}
			for _, u := range tc.turn {
				r.update(u)
			}
			require.Equal(t, tc.failed, r.end() != nil)
			require.Equal(t, tc.took, took)
			require.NotZero(t, windows, "the model's context window wasn't handed on")
		})
	}
}
