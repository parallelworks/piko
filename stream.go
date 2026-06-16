package code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/rs/zerolog/log"
)

// StreamResult holds the accumulated result of a single streaming turn.
type StreamResult struct {
	Content   string
	ToolCalls []parallelworks.ToolCall
	ConvId    string
	Usage     *parallelworks.Usage
	Err       error
}

// streamEvent is a single event emitted from the SSE goroutine.
type streamEvent struct {
	// Text content delta
	Content string
	// Tool call deltas (index-keyed)
	ToolCallDeltas []parallelworks.ToolCall
	// Usage stats (final chunk only)
	Usage *parallelworks.Usage
	// Conversation ID from response header
	ConvId string
	// Stream completed
	Done bool
	// Error
	Err error
}

type agentChatRequest struct {
	Model         string               `json:"model"`
	Messages      []agentChatMessage   `json:"messages"`
	Stream        bool                 `json:"stream"`
	Tools         []parallelworks.Tool `json:"tools,omitempty"`
	ToolChoice    any                  `json:"tool_choice,omitempty"`
	StreamOptions *streamOptions       `json:"stream_options,omitempty"`
}

// streamOptions mirrors the OpenAI-compatible stream_options object. The ingress
// gateway forwards include_usage to the provider so the final chunk carries token
// usage.
type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// agentChatMessage is a simplified message type for serialization.
type agentChatMessage struct {
	Role       string                   `json:"role"`
	Content    string                   `json:"content,omitempty"`
	ToolCalls  []parallelworks.ToolCall `json:"tool_calls,omitempty"`
	ToolCallID *string                  `json:"tool_call_id,omitempty"`
}

// startStream initiates a streaming chat completion request and returns a
// channel of events. The caller reads events until Done or Err.
func startStream(ctx context.Context, client *parallelworks.Client, model string, messages []parallelworks.ChatMessage, tools []parallelworks.Tool, convId string, allocation string) <-chan streamEvent {
	ch := make(chan streamEvent, 64)

	go func() {
		defer close(ch)

		// Convert SDK messages to simple serialization format.
		simpleMessages := make([]agentChatMessage, len(messages))
		for i, msg := range messages {
			content := ""
			switch v := msg.Content.(type) {
			case string:
				content = v
			}
			simpleMessages[i] = agentChatMessage{
				Role:       msg.Role,
				Content:    content,
				ToolCalls:  msg.ToolCalls,
				ToolCallID: msg.ToolCallID,
			}
		}

		reqBody := agentChatRequest{
			Model:         model,
			Messages:      simpleMessages,
			Stream:        true,
			Tools:         tools,
			StreamOptions: &streamOptions{IncludeUsage: true},
		}
		// Some OpenAI-compatible providers only emit tool_calls in streaming mode
		// when tool_choice is explicitly "auto"; absent the field they return
		// narration and the agent loop exits after one turn.
		if len(tools) > 0 {
			reqBody.ToolChoice = "auto"
		}
		jsonBody, err := json.Marshal(reqBody)
		if err != nil {
			ch <- streamEvent{Err: fmt.Errorf("marshal request: %w", err)}
			return
		}

		log.Debug().
			Str("model", model).
			Int("messages", len(messages)).
			Int("tools", len(tools)).
			Int("bodySize", len(jsonBody)).
			Msg("pw code: sending chat completion request")

		headers := map[string]string{"X-Persist": "true"}
		if convId != "" {
			headers["X-Conversation-Id"] = convId
		}
		if allocation != "" {
			headers["X-Allocation"] = allocation
		}

		resp, err := client.Stream(ctx, "POST", "/api/openai/v1/chat/completions", bytes.NewReader(jsonBody), headers)
		if err != nil {
			log.Debug().Err(err).Msg("pw code: stream request failed")
			ch <- streamEvent{Err: fmt.Errorf("%w", err)}
			return
		}
		defer resp.Body.Close()

		log.Debug().
			Int("status", resp.StatusCode).
			Str("contentType", resp.Header.Get("Content-Type")).
			Msg("pw code: stream response received")
		respConvId := resp.Header.Get("X-Conversation-Id")

		// Only an event-stream (or a content-type-less response) is parseable by the
		// SSE reader. Anything else — notably a 200 application/json body from a
		// provider that ignored stream:true, or a JSON error — would yield a silent
		// empty reply, so surface the body as an error instead.
		contentType := resp.Header.Get("Content-Type")
		if contentType != "" && !bytes.Contains([]byte(contentType), []byte("text/event-stream")) {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4000))
			log.Debug().Str("contentType", contentType).Str("body", string(body)).Msg("pw code: non-event-stream response")
			ch <- streamEvent{Err: fmt.Errorf("expected an event-stream response, got content-type %q: %s", contentType, strings.TrimSpace(string(body))), ConvId: respConvId}
			return
		}

		reader := parallelworks.NewSSEReader(resp.Body)
		chunkCount := 0
		for {
			chunk, err := reader.Next()
			if errors.Is(err, io.EOF) {
				log.Debug().Int("chunks", chunkCount).Msg("pw code: stream completed")
				ch <- streamEvent{Done: true, ConvId: respConvId}
				return
			}
			if err != nil {
				log.Debug().Err(err).Int("chunks", chunkCount).Msg("pw code: stream error")
				ch <- streamEvent{Err: err, ConvId: respConvId}
				return
			}
			chunkCount++

			// Debug: log raw chunk info for tool call diagnosis.
			if log.Debug().Enabled() && chunkCount <= 5 {
				raw, _ := json.Marshal(chunk)
				log.Debug().RawJSON("chunk", raw).Int("n", chunkCount).Msg("pw code: SSE chunk")
			}

			for _, choice := range chunk.Choices {
				evt := streamEvent{ConvId: respConvId}

				if choice.Delta != nil {
					// Text content
					if choice.Delta.Content != nil {
						if v, ok := choice.Delta.Content.(string); ok {
							evt.Content = v
						}
					}
					// Tool call deltas
					if len(choice.Delta.ToolCalls) > 0 {
						log.Debug().Int("toolCalls", len(choice.Delta.ToolCalls)).Msg("pw code: tool call delta received")
						evt.ToolCallDeltas = choice.Delta.ToolCalls
					}
				}

				if choice.FinishReason != nil {
					log.Debug().Str("finishReason", *choice.FinishReason).Msg("pw code: finish reason")
				}

				ch <- evt
			}

			// Usage is reported on a terminal chunk whose choices array is empty
			// (OpenAI-compatible style), so capture it independently of the
			// per-choice loop, which would otherwise never run for that chunk.
			if chunk.Usage != nil {
				ch <- streamEvent{ConvId: respConvId, Usage: chunk.Usage}
			}
		}
	}()

	return ch
}

// toolCallAccumulator assembles complete tool calls from streaming deltas.
type toolCallAccumulator struct {
	calls map[int64]*parallelworks.ToolCall
}

func newToolCallAccumulator() *toolCallAccumulator {
	return &toolCallAccumulator{calls: make(map[int64]*parallelworks.ToolCall)}
}

// Accumulate merges a delta into the accumulator.
func (a *toolCallAccumulator) Accumulate(delta parallelworks.ToolCall) {
	idx := int64(0)
	if delta.Index != nil {
		idx = *delta.Index
	}

	existing, ok := a.calls[idx]
	if !ok {
		// First chunk for this tool call — copy ID, type, and name.
		tc := parallelworks.ToolCall{
			Index: delta.Index,
			Function: parallelworks.FunctionCall{
				Arguments: delta.Function.Arguments,
			},
		}
		if delta.ID != nil {
			tc.ID = delta.ID
		}
		if delta.Type != nil {
			tc.Type = delta.Type
		}
		if delta.Function.Name != "" {
			tc.Function.Name = delta.Function.Name
		}
		a.calls[idx] = &tc
		return
	}

	// Subsequent chunks — concatenate argument fragments.
	existing.Function.Arguments += delta.Function.Arguments
	if delta.ID != nil && existing.ID == nil {
		existing.ID = delta.ID
	}
	if delta.Function.Name != "" && existing.Function.Name == "" {
		existing.Function.Name = delta.Function.Name
	}
}

// Complete returns the fully assembled tool calls sorted by index.
func (a *toolCallAccumulator) Complete() []parallelworks.ToolCall {
	if len(a.calls) == 0 {
		return nil
	}

	// Collect all indices and sort them.
	indices := make([]int64, 0, len(a.calls))
	for idx := range a.calls {
		indices = append(indices, idx)
	}
	sort.Slice(indices, func(i, j int) bool { return indices[i] < indices[j] })

	result := make([]parallelworks.ToolCall, 0, len(indices))
	for _, idx := range indices {
		result = append(result, *a.calls[idx])
	}
	return result
}

// collectStream reads from the event channel and accumulates the full result.
// It calls onContent for each text chunk (for live display).
func collectStream(ch <-chan streamEvent, onContent func(string)) StreamResult {
	acc := newToolCallAccumulator()
	var result StreamResult
	var contentBuf bytes.Buffer

	for evt := range ch {
		if evt.Err != nil {
			result.Err = evt.Err
			result.ConvId = evt.ConvId
			break
		}
		if evt.Done {
			result.ConvId = evt.ConvId
			break
		}

		if evt.Content != "" {
			contentBuf.WriteString(evt.Content)
			if onContent != nil {
				onContent(evt.Content)
			}
		}

		for _, delta := range evt.ToolCallDeltas {
			acc.Accumulate(delta)
		}

		if evt.Usage != nil {
			result.Usage = evt.Usage
		}
		if evt.ConvId != "" {
			result.ConvId = evt.ConvId
		}
	}

	result.Content = contentBuf.String()
	result.ToolCalls = acc.Complete()
	return result
}
