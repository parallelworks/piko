package code

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/stretchr/testify/require"
)

func TestClaudeInferenceResult(t *testing.T) {
	for _, tc := range []struct {
		name   string
		frames []string
		finish string
		bytes  int
		think  bool
		seen   bool
	}{
		{
			name: "last native response clears earlier thinking, text and finish reason",
			frames: []string{
				`{"type":"stream_event","event":{"type":"message_start","message":{"id":"first"}}}`,
				`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"private"}}}`,
				`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"earlier text"}}}`,
				`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"tool_use"}}}`,
				`{"type":"stream_event","event":{"type":"message_start","message":{"id":"second"}}}`,
				`{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"text","text":"é"}}}`,
				`{"type":"assistant","message":{"id":"second","content":[{"type":"text","text":"é"}]}}`,
				`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"!"}}}`,
				`{"type":"assistant","message":{"id":"second","content":[{"type":"text","text":"!"}]}}`,
				`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}}`,
				`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":null}}}`,
				`{"type":"assistant","parent_tool_use_id":"nested","message":{"id":"child","stop_reason":"end_turn","content":[{"type":"thinking"}]}}`,
				`{"type":"result","result":"not counted twice","stop_reason":"end_turn"}`,
			},
			finish: "max_tokens", bytes: len("é!"), seen: true,
		},
		{
			name: "native thinking block start and result finish fallback",
			frames: []string{
				`{"type":"stream_event","event":{"type":"message_start","message":{"id":"response"}}}`,
				`{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"thinking"}}}`,
				`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":{"not":"a string"}}}}`,
				`{"type":"result","stop_reason":"max_tokens"}`,
			},
			finish: "max_tokens", think: true, seen: true,
		},
		{
			name: "non-streaming fallback replaces interrupted reply",
			frames: []string{
				`{"type":"stream_event","event":{"type":"message_start","message":{"id":"first"}}}`,
				`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"discarded"}}}`,
				`{"type":"assistant","message":{"id":"replacement","stop_reason":"end_turn","content":[{"type":"redacted_thinking"},{"type":"text","text":"ok"}]}}`,
			},
			finish: "end_turn", bytes: 2, think: true, seen: true,
		},
		{
			name: "streamed thinking delta without a thinking block start",
			frames: []string{
				`{"type":"stream_event","event":{"type":"message_start","message":{"id":"response"}}}`,
				`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"private"}}}`,
			},
			think: true, seen: true,
		},
		{
			name: "result-only reply",
			frames: []string{
				`{"type":"result","result":"ok","stop_reason":"end_turn"}`,
			},
			finish: "end_turn", bytes: 2, seen: true,
		},
		{
			name: "rejected request is not a response",
			frames: []string{
				`{"type":"assistant","error":"invalid_request","message":{"content":[{"type":"text","text":"error"}]}}`,
				`{"type":"result","result":"error","is_error":true}`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got claudeInferenceResult
			for _, frame := range tc.frames {
				var event claudecode.Event
				require.NoError(t, json.Unmarshal([]byte(frame), &event))
				got.observe(event)
			}
			require.Equal(t, tc.seen, got.seen)
			require.Equal(t, tc.finish, got.finishReason)
			require.Equal(t, tc.think, got.thinking)
			require.Equal(t, tc.bytes, got.textBytes())
		})
	}
}

func TestClaudeInferenceResultCallback(t *testing.T) {
	setTestHome(t)
	installClaudeTestBinary(t)
	a := NewAgent(AgentConfig{
		Client: orgSettingsServer(t, http.StatusOK, `{"settings":{}}`),
		Model:  "claude-code/haiku", Effort: "low", Workspace: t.TempDir(),
	})
	t.Cleanup(func() { require.NoError(t, a.Close(t.Context())) })
	suppressAutoName(a)
	var recorded []inferenceResultMetadata
	text, err := a.runClaudeTurn(t.Context(), "test", nil, turnEmitter{onInferenceResult: func(m inferenceResultMetadata) {
		recorded = append(recorded, m)
	}}, nil)
	require.NoError(t, err)
	require.Equal(t, "first", text)
	require.Equal(t, []inferenceResultMetadata{{
		model: "claude-code/haiku", transport: "claude_code", requestedEffort: "low", textBytes: len(text),
	}}, recorded)
}
