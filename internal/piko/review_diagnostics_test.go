package piko

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

func TestReviewerLogsUnreadableAttemptsWithoutContent(t *testing.T) {
	const (
		requestID   = "6ba7b810-9dad-41d1-80b4-00c04fd430c8"
		privateText = "private text never to be logged"
	)
	setTestHome(t)
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/openai/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch attempts.Add(1) {
		case 1:
			w.Header().Set("X-Request-Id", requestID)
			w.Header().Set("X-Reasoning-Effort-Applied", "low")
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":%q},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n", privateText)
		case 2:
			w.Header().Set("X-Request-Id", privateText)
			w.Header().Set("X-Reasoning-Effort-Applied", privateText)
			fmt.Fprint(w, sseText(`{"outcome":"`+privateText+`"}`))
		default:
			fmt.Fprint(w, sseText(`{"outcome":"deny"}`))
		}
	}))
	defer srv.Close()
	a := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "test-model", Effort: "xhigh", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
	a.modelMetadataLoaded = true
	var logs bytes.Buffer
	logger := zerolog.New(&logs)
	v := a.autoReview(logger.WithContext(t.Context()), approval.Request{Tool: "Bash", Args: json.RawMessage(`{"command":"` + privateText + `"}`)})
	require.Equal(t, serverapi.DecisionDenied, v.Decision.Status)
	require.EqualValues(t, 3, attempts.Load())
	require.NotContains(t, logs.String(), privateText)

	var first, second map[string]any
	dec := json.NewDecoder(&logs)
	require.NoError(t, dec.Decode(&first))
	require.NoError(t, dec.Decode(&second))
	require.False(t, dec.More(), "the valid decision should not log an unreadable attempt")
	require.NotEmpty(t, first["review_id"])
	require.Equal(t, first["review_id"], second["review_id"])
	require.Subset(t, first, map[string]any{
		"attempt": float64(1), "failure": "empty_answer", "model": "test-model", "transport": "chat_completions",
		"request_id": requestID, "requested_effort": "xhigh", "applied_effort": "low", "finish_reason": "length",
		"final_text_bytes": float64(0), "thinking_observed": true,
	})
	require.Subset(t, second, map[string]any{
		"attempt": float64(2), "failure": "invalid_schema", "applied_effort": "unrecognized", "thinking_observed": false,
		"final_text_bytes": float64(len(`{"outcome":"` + privateText + `"}`)),
	})
	require.NotContains(t, second, "request_id")
}

func TestResponsesStreamCollectsReviewDiagnostics(t *testing.T) {
	const requestID = "6ba7b810-9dad-41d1-80b4-00c04fd430c8"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Request-Id", requestID)
		w.Header().Set("X-Reasoning-Effort-Applied", "high")
		fmt.Fprint(w, "data: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"reasoning\"}}\n\n"+
			"data: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n")
	}))
	defer srv.Close()
	result := inference.Collect(inference.Stream(t.Context(), parallelworks.NewClient(srv.URL), "test-model", nil, nil, "", "high", inference.Transport{Responses: true}), nil, nil, nil)
	require.NoError(t, result.Err)
	require.True(t, result.Thinking)
	require.Equal(t, "length", result.FinishReason)
	require.Equal(t, "high", result.AppliedEffort)
	require.Equal(t, requestID, result.RequestID)
}
