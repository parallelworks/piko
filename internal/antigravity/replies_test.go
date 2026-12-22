package antigravity

import (
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

func TestReplyUpdatesHandOnOnlyWhatTheTurnsRequestsTook(t *testing.T) {
	const window = 1000
	report := func(used int64) acp.SessionUpdate {
		return acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{SessionUpdate: "usage_update", Size: window, Used: used}}
	}
	text, thought := acp.UpdateAgentMessageText("hi"), acp.UpdateAgentThoughtText("hm")
	call := acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{SessionUpdate: "tool_call"}}
	failure := acp.UpdateAgentMessageText("\n⚠ UNAVAILABLE (code 503): The model is overloaded.\n")
	// held is the context the conversation took before the turn, which agy reports again once an option is set.
	held := report(100)
	for name, tc := range map[string]struct {
		turn []acp.SessionUpdate
		took []int64
	}{
		"a reply":                       {[]acp.SessionUpdate{held, text, report(110)}, []int64{110}},
		"a thought first":               {[]acp.SessionUpdate{held, thought, text, report(110)}, []int64{110}},
		"held reported twice":           {[]acp.SessionUpdate{held, held, text, report(110)}, []int64{110}},
		"calls with no text":            {[]acp.SessionUpdate{held, held, report(110), call, text, report(120)}, []int64{110, 120}},
		"calls with no text, none held": {[]acp.SessionUpdate{report(110), call, text, report(120)}, []int64{110, 120}},
		"a request stopped in silence":  {[]acp.SessionUpdate{held, report(110)}, []int64{110}},
		"a failed request":              {[]acp.SessionUpdate{held, failure}, nil},
		"a new conversation":            {[]acp.SessionUpdate{report(0), text, report(10)}, []int64{10}},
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
			_ = r.end()
			require.Equal(t, tc.took, took)
			require.NotZero(t, windows, "the model's context window wasn't handed on")
		})
	}
}
