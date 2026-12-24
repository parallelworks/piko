// Package inference keeps the inference servers registered on this computer, sends a conversation to one of them or to ACTIVATE, and collects the streamed reply.
package inference

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/toolcalls"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/rs/zerolog/log"
)

// appliedEffortHeader is the gateway's report of the reasoning effort it
// actually sent upstream: the level itself, or "dropped:<reason>". Absent when
// the request carried no effort.
const appliedEffortHeader = "X-Reasoning-Effort-Applied"

// requestIDHeader is the gateway's id for the request.
const requestIDHeader = "X-Request-Id"

// EffortDroppedPrefix starts the report of an effort the gateway did not send upstream.
const EffortDroppedPrefix = "dropped:"

// Result holds the accumulated result of a single streaming turn.
type Result struct {
	Content   string
	Reasoning string
	Thinking  bool
	// ReasoningDuration runs from the request to the first output after reasoning, as the clients time a thought.
	ReasoningDuration time.Duration
	ToolCalls         []parallelworks.ToolCall
	Usage             *parallelworks.Usage
	ReasoningTokens   int64
	// Raw provider output items for cross-turn reasoning replay: Responses
	// items, or Anthropic thinking blocks the gateway relays on chat completions.
	ResponsesOutput []any
	// The gateway's applied-effort report for this turn ("" = none reported).
	AppliedEffort string
	// "length" when the reply stopped at the model's output limit.
	FinishReason string
	RequestID    string
	// RequestedEffort is the effort sent on this request, even after a downgrade. The caller sets it; collecting a reply leaves it empty.
	RequestedEffort string
	Err             error
}

// TransportError marks a failure from below the provider: the request never
// got an answer, or the response broke off. Re-sending it is safe.
type TransportError struct{ err error }

func (e *TransportError) Error() string { return e.err.Error() }
func (e *TransportError) Unwrap() error { return e.err }

// MarkTransportError wraps err unless the provider answered, which arrives typed.
func MarkTransportError(err error) error {
	if _, ok := errors.AsType[*parallelworks.APIError](err); ok {
		return err
	}
	if _, ok := errors.AsType[*parallelworks.SSEStreamError](err); ok {
		return err
	}
	return &TransportError{err: err}
}

// Event is one piece of a streamed reply.
type Event struct {
	// Text content delta
	Content         string
	Reasoning       string
	ThinkingStarted bool
	// Tool call deltas (index-keyed)
	ToolCallDeltas []parallelworks.ToolCall
	// Usage stats (final chunk only)
	Usage           *parallelworks.Usage
	ReasoningTokens int64
	// Raw Responses output items and canonical tool calls (terminal event only)
	ResponsesOutput    []any
	CompletedToolCalls []parallelworks.ToolCall
	// DoneToolCalls are calls the Responses API says are whole, ahead of the terminal event.
	DoneToolCalls []parallelworks.ToolCall
	// Applied-effort report from the response headers (first event only)
	AppliedEffort string
	FinishReason  string
	RequestID     string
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
	// The gateway forwards effort only where the provider transport accepts it.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// agentChatMessage is a simplified message type for serialization.
type agentChatMessage struct {
	Role             string                   `json:"role"`
	Content          any                      `json:"content,omitempty"`
	ReasoningContent *string                  `json:"reasoning_content,omitempty"`
	ToolCalls        []parallelworks.ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       *string                  `json:"tool_call_id,omitempty"`
	ResponsesOutput  []any                    `json:"responses_output,omitempty"`
}

// toAgentChatMessages converts SDK messages to the simplified serialization
// format, passing multimodal content arrays through.
func toAgentChatMessages(messages []parallelworks.ChatMessage) []agentChatMessage {
	simpleMessages := make([]agentChatMessage, len(messages))
	for i, msg := range messages {
		var content any
		switch v := msg.Content.(type) {
		case string:
			// Empty content stays nil so omitempty keeps dropping the field.
			if v != "" {
				content = v
			}
		case []chatcontent.Part:
			if len(v) > 0 {
				content = v
			}
		case []any:
			// Multimodal content reloaded from the session JSONL.
			if len(v) > 0 {
				content = v
			}
		}
		simpleMessages[i] = agentChatMessage{
			Role:             msg.Role,
			Content:          content,
			ReasoningContent: msg.ReasoningContent,
			ToolCalls:        msg.ToolCalls,
			ToolCallID:       msg.ToolCallID,
			ResponsesOutput:  msg.ResponsesOutput,
		}
	}
	return simpleMessages
}

func emitInferenceHeaders(header http.Header, ch chan<- Event) {
	applied, id := header.Get(appliedEffortHeader), header.Get(requestIDHeader)
	if applied != "" || id != "" {
		ch <- Event{AppliedEffort: applied, RequestID: id}
	}
}

func startStream(ctx context.Context, client *parallelworks.Client, model string, messages []parallelworks.ChatMessage, tools []parallelworks.Tool, allocation, effort string, opts ...parallelworks.StreamOption) <-chan Event {
	ch := make(chan Event, 64)

	go func() {
		defer close(ch)

		to, err := resolveTarget(client, model, allocation)
		if err != nil {
			ch <- Event{Err: err}
			return
		}

		simpleMessages := toAgentChatMessages(messages)

		reqBody := agentChatRequest{
			Model:           to.model,
			Messages:        simpleMessages,
			Stream:          true,
			Tools:           tools,
			StreamOptions:   &streamOptions{IncludeUsage: true},
			ReasoningEffort: effort,
		}
		// Some providers only emit tool_calls when tool_choice is "auto"; absent the field they return narration and the loop exits after one turn.
		// parallel_tool_calls is deliberately never sent: OpenAI-compatible
		// reasoning models 400 on the parameter's presence (even false), and
		// providers that support parallel calls already default to them.
		if len(tools) > 0 {
			reqBody.ToolChoice = "auto"
		}
		jsonBody, err := json.Marshal(reqBody)
		if err != nil {
			ch <- Event{Err: fmt.Errorf("marshal request: %w", err)}
			return
		}

		log.Debug().
			Str("model", model).
			Int("messages", len(messages)).
			Int("tools", len(tools)).
			Str("effort", effort).
			Int("bodySize", len(jsonBody)).
			Msg("piko: sending chat completion request")

			// piko intentionally omits X-Persist/X-Conversation-Id: transcripts are never persisted
		// platform-side and must not surface in the web chats UI (usage/cost is metered server-side
		// regardless). Sessions reach the web Agents section by a different surface entirely — the
		// summary registry plus live daemon tunnel — never through these headers.
		headers := to.headers

		resp, err := to.client.Stream(ctx, "POST", to.prefix+"/chat/completions", bytes.NewReader(jsonBody), headers, opts...)
		if err != nil {
			log.Debug().Err(err).Msg("piko: stream request failed")
			ch <- Event{Err: MarkTransportError(err)}
			return
		}
		defer resp.Body.Close()

		log.Debug().
			Int("status", resp.StatusCode).
			Str("contentType", resp.Header.Get("Content-Type")).
			Msg("piko: stream response received")

		emitInferenceHeaders(resp.Header, ch)

		// A non-event-stream body (e.g. a provider ignoring stream:true) would yield a silent empty reply; surface it as an error instead.
		contentType := resp.Header.Get("Content-Type")
		if contentType != "" && !bytes.Contains([]byte(contentType), []byte("text/event-stream")) {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4000))
			log.Debug().Str("contentType", contentType).Str("body", string(body)).Msg("piko: non-event-stream response")
			ch <- Event{Err: fmt.Errorf("expected an event-stream response, got content-type %q: %s", contentType, strings.TrimSpace(string(body)))}
			return
		}

		reader := parallelworks.NewSSEReader(resp.Body)
		chunkCount := 0
		complete := false
		for {
			chunk, err := reader.Next()
			if errors.Is(err, io.EOF) {
				log.Debug().Int("chunks", chunkCount).Msg("piko: stream completed")
				if !reader.Done() && !complete {
					ch <- Event{Err: MarkTransportError(io.ErrUnexpectedEOF)}
				} else {
					ch <- Event{Done: true}
				}
				return
			}
			if err != nil {
				log.Debug().Err(err).Int("chunks", chunkCount).Msg("piko: stream error")
				ch <- Event{Err: MarkTransportError(err)}
				return
			}
			chunkCount++

			// Debug: log raw chunk info for tool call diagnosis.
			if log.Debug().Enabled() && chunkCount <= 5 {
				raw, _ := json.Marshal(chunk)
				log.Debug().RawJSON("chunk", raw).Int("n", chunkCount).Msg("piko: SSE chunk")
			}

			for _, choice := range chunk.Choices {
				var evt Event

				if choice.Delta != nil {
					// Text content
					if choice.Delta.Content != nil {
						if v, ok := choice.Delta.Content.(string); ok {
							evt.Content = v
						}
					}
					if choice.Delta.ReasoningContent != nil {
						evt.Reasoning = *choice.Delta.ReasoningContent
					}
					// Tool call deltas
					if len(choice.Delta.ToolCalls) > 0 {
						log.Debug().Int("toolCalls", len(choice.Delta.ToolCalls)).Msg("piko: tool call delta received")
						evt.ToolCallDeltas = choice.Delta.ToolCalls
					}
					evt.ResponsesOutput = choice.Delta.ResponsesOutput
				}

				if choice.FinishReason != nil {
					complete = true
					evt.FinishReason = *choice.FinishReason
					log.Debug().Str("finishReason", *choice.FinishReason).Msg("piko: finish reason")
				}

				ch <- evt
			}

			// Usage arrives on a terminal chunk with an empty choices array, so capture it outside the per-choice loop.
			if chunk.Usage != nil {
				ch <- Event{Usage: chunk.Usage}
			}
		}
	}()

	return ch
}

// Collect reads from the event channel and accumulates the full result.
// It calls onContent for each text chunk and onReasoning for each thinking
// chunk (for live display).
// onProgress, when set, fires for every event received, including tool-call
// argument deltas and reasoning-only events that produce no text. A delegated
// turn's stall watchdog rides on it, so a request that is streaming something
// the user cannot see still reads as progress rather than silence.
func Collect(ch <-chan Event, onContent, onReasoning func(string), onProgress func()) Result {
	return CollectCalls(ch, onContent, onReasoning, onProgress, CallHooks{})
}

// CallHooks follow a reply's tool calls while it streams. The zero value follows none.
type CallHooks struct {
	// Ready is told a call as soon as its arguments are known to be whole, in order. It may never be told some, such as the last call of a chat completion or any after a malformed one, so the caller runs what is left from the Result.
	Ready func(parallelworks.ToolCall)
	// Pump runs on the collecting goroutine each time Wake receives, between events.
	Wake <-chan struct{}
	Pump func()
}

// CollectCalls is Collect with hooks for the reply's tool calls.
func CollectCalls(ch <-chan Event, onContent, onReasoning func(string), onProgress func(), calls CallHooks) Result {
	acc := toolcalls.New(func() string { return "call_" + randomHex(12) }, calls.Ready)
	var result Result
	var completedToolCalls []parallelworks.ToolCall
	var contentBuf, reasoningBuf bytes.Buffer
	start := time.Now()

	for {
		var evt Event
		var open bool
		select {
		case evt, open = <-ch:
		case <-calls.Wake:
			calls.Pump()
			continue
		}
		if !open {
			break
		}
		if onProgress != nil {
			onProgress()
		}
		if evt.Err != nil {
			result.Err = evt.Err
			break
		}
		if evt.Done {
			break
		}

		if evt.ThinkingStarted || evt.Reasoning != "" {
			result.Thinking = true
			reasoningBuf.WriteString(evt.Reasoning)
			if onReasoning != nil {
				onReasoning(evt.Reasoning)
			}
		}

		if evt.Content != "" {
			contentBuf.WriteString(evt.Content)
			if onContent != nil {
				onContent(evt.Content)
			}
		}

		acc.Add(evt.ToolCallDeltas, evt.DoneToolCalls)
		if result.Thinking && result.ReasoningDuration == 0 && (evt.Content != "" || len(evt.ToolCallDeltas) > 0) {
			result.ReasoningDuration = time.Since(start)
		}

		if evt.Usage != nil {
			result.Usage = evt.Usage
			result.ReasoningTokens = evt.ReasoningTokens
		}
		if len(evt.ResponsesOutput) > 0 {
			result.ResponsesOutput = evt.ResponsesOutput
		}
		if len(evt.CompletedToolCalls) > 0 {
			completedToolCalls = evt.CompletedToolCalls
		}
		if evt.AppliedEffort != "" {
			result.AppliedEffort = evt.AppliedEffort
		}
		if evt.FinishReason != "" {
			result.FinishReason = evt.FinishReason
		}
		if evt.RequestID != "" {
			result.RequestID = evt.RequestID
		}
	}

	if result.Thinking && result.ReasoningDuration == 0 {
		result.ReasoningDuration = time.Since(start)
	}
	result.Content = contentBuf.String()
	result.Reasoning = reasoningBuf.String()
	result.ToolCalls = acc.Complete()
	if len(completedToolCalls) > 0 {
		result.ToolCalls = completedToolCalls
	}
	return result
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
