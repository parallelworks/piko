package code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/rs/zerolog/log"
)

// appliedEffortHeader is the gateway's report of the reasoning effort it
// actually sent upstream: the level itself, or "dropped:<reason>". Absent when
// the request carried no effort.
const appliedEffortHeader = "X-Reasoning-Effort-Applied"
const inferenceRequestIDHeader = "X-Request-Id"

const effortDroppedPrefix = "dropped:"

// StreamResult holds the accumulated result of a single streaming turn.
type StreamResult struct {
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
	// RequestedEffort is the effort sent on this request, even after a downgrade.
	RequestedEffort string
	Err             error
}

// transportError marks a failure from below the provider: the request never
// got an answer, or the response broke off. Re-sending it is safe.
type transportError struct{ err error }

func (e *transportError) Error() string { return e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }

// markTransportError wraps err unless the provider answered, which arrives typed.
func markTransportError(err error) error {
	if _, ok := errors.AsType[*parallelworks.APIError](err); ok {
		return err
	}
	if _, ok := errors.AsType[*parallelworks.SSEStreamError](err); ok {
		return err
	}
	return &transportError{err: err}
}

// streamEvent is a single event emitted from the SSE goroutine.
type streamEvent struct {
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

// contentPart is one element of a multimodal message content array, in
// OpenAI-compatible form.
type contentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *imageURLPart `json:"image_url,omitempty"`
}

type imageURLPart struct {
	URL string `json:"url"`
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
		case []contentPart:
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

func emitInferenceHeaders(header http.Header, ch chan<- streamEvent) {
	applied, id := header.Get(appliedEffortHeader), header.Get(inferenceRequestIDHeader)
	if applied != "" || id != "" {
		ch <- streamEvent{AppliedEffort: applied, RequestID: id}
	}
}

func startStream(ctx context.Context, client *parallelworks.Client, model string, messages []parallelworks.ChatMessage, tools []parallelworks.Tool, allocation, effort string, opts ...parallelworks.StreamOption) <-chan streamEvent {
	ch := make(chan streamEvent, 64)

	go func() {
		defer close(ch)

		target, err := resolveInferenceTarget(client, model, allocation)
		if err != nil {
			ch <- streamEvent{Err: err}
			return
		}

		simpleMessages := toAgentChatMessages(messages)

		reqBody := agentChatRequest{
			Model:           target.model,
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
			ch <- streamEvent{Err: fmt.Errorf("marshal request: %w", err)}
			return
		}

		log.Debug().
			Str("model", model).
			Int("messages", len(messages)).
			Int("tools", len(tools)).
			Str("effort", effort).
			Int("bodySize", len(jsonBody)).
			Msg("pw code: sending chat completion request")

			// pw code intentionally omits X-Persist/X-Conversation-Id: transcripts are never persisted
		// platform-side and must not surface in the web chats UI (usage/cost is metered server-side
		// regardless). Sessions reach the web Agents section by a different surface entirely — the
		// summary registry plus live daemon tunnel — never through these headers.
		headers := target.headers

		resp, err := target.client.Stream(ctx, "POST", target.prefix+"/chat/completions", bytes.NewReader(jsonBody), headers, opts...)
		if err != nil {
			log.Debug().Err(err).Msg("pw code: stream request failed")
			ch <- streamEvent{Err: markTransportError(err)}
			return
		}
		defer resp.Body.Close()

		log.Debug().
			Int("status", resp.StatusCode).
			Str("contentType", resp.Header.Get("Content-Type")).
			Msg("pw code: stream response received")

		emitInferenceHeaders(resp.Header, ch)

		// A non-event-stream body (e.g. a provider ignoring stream:true) would yield a silent empty reply; surface it as an error instead.
		contentType := resp.Header.Get("Content-Type")
		if contentType != "" && !bytes.Contains([]byte(contentType), []byte("text/event-stream")) {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4000))
			log.Debug().Str("contentType", contentType).Str("body", string(body)).Msg("pw code: non-event-stream response")
			ch <- streamEvent{Err: fmt.Errorf("expected an event-stream response, got content-type %q: %s", contentType, strings.TrimSpace(string(body)))}
			return
		}

		reader := parallelworks.NewSSEReader(resp.Body)
		chunkCount := 0
		complete := false
		for {
			chunk, err := reader.Next()
			if errors.Is(err, io.EOF) {
				log.Debug().Int("chunks", chunkCount).Msg("pw code: stream completed")
				if !reader.Done() && !complete {
					ch <- streamEvent{Err: markTransportError(io.ErrUnexpectedEOF)}
				} else {
					ch <- streamEvent{Done: true}
				}
				return
			}
			if err != nil {
				log.Debug().Err(err).Int("chunks", chunkCount).Msg("pw code: stream error")
				ch <- streamEvent{Err: markTransportError(err)}
				return
			}
			chunkCount++

			// Debug: log raw chunk info for tool call diagnosis.
			if log.Debug().Enabled() && chunkCount <= 5 {
				raw, _ := json.Marshal(chunk)
				log.Debug().RawJSON("chunk", raw).Int("n", chunkCount).Msg("pw code: SSE chunk")
			}

			for _, choice := range chunk.Choices {
				var evt streamEvent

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
						log.Debug().Int("toolCalls", len(choice.Delta.ToolCalls)).Msg("pw code: tool call delta received")
						evt.ToolCallDeltas = choice.Delta.ToolCalls
					}
					evt.ResponsesOutput = choice.Delta.ResponsesOutput
				}

				if choice.FinishReason != nil {
					complete = true
					evt.FinishReason = *choice.FinishReason
					log.Debug().Str("finishReason", *choice.FinishReason).Msg("pw code: finish reason")
				}

				ch <- evt
			}

			// Usage arrives on a terminal chunk with an empty choices array, so capture it outside the per-choice loop.
			if chunk.Usage != nil {
				ch <- streamEvent{Usage: chunk.Usage}
			}
		}
	}()

	return ch
}

// toolCallAccumulator assembles complete tool calls from streaming deltas.
type toolCallAccumulator struct {
	calls map[int64]*parallelworks.ToolCall
	// latest is the place of the call the last delta went to, which a delta naming no place continues.
	latest int64
}

func newToolCallAccumulator() *toolCallAccumulator {
	return &toolCallAccumulator{calls: make(map[int64]*parallelworks.ToolCall)}
}

// Accumulate merges a delta into the accumulator.
func (a *toolCallAccumulator) Accumulate(delta parallelworks.ToolCall) {
	a.add(a.place(delta), delta)
}

// place is where a delta goes: its index, or without one the open call, unless the delta names another call.
func (a *toolCallAccumulator) place(delta parallelworks.ToolCall) int64 {
	if delta.Index != nil {
		return *delta.Index
	}
	open, ok := a.calls[a.latest]
	if !ok {
		return a.latest
	}
	sameID := hasCallID(delta) && hasCallID(*open) && *delta.ID == *open.ID
	otherID := hasCallID(delta) && hasCallID(*open) && *delta.ID != *open.ID
	// A name starts a call's first delta, so one arriving for a call that has a name starts the next.
	if otherID || !sameID && delta.Function.Name != "" && open.Function.Name != "" {
		return slices.Max(slices.Collect(maps.Keys(a.calls))) + 1
	}
	return a.latest
}

func (a *toolCallAccumulator) add(idx int64, delta parallelworks.ToolCall) {
	a.latest = idx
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
	if hasCallID(delta) && !hasCallID(*existing) {
		existing.ID = delta.ID
	}
	if delta.Function.Name != "" && existing.Function.Name == "" {
		existing.Function.Name = delta.Function.Name
	}
}

func hasCallID(tc parallelworks.ToolCall) bool { return tc.ID != nil && *tc.ID != "" }

// name gives a whole call the provider named no id one of pw's, which its result and its record go by.
func (a *toolCallAccumulator) name(idx int64) {
	if tc := a.calls[idx]; tc != nil && !hasCallID(*tc) {
		id := "call_" + randomHex(12)
		tc.ID = &id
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
	slices.Sort(indices)

	result := make([]parallelworks.ToolCall, 0, len(indices))
	for _, idx := range indices {
		a.name(idx)
		result = append(result, *a.calls[idx])
	}
	return result
}

// callReadiness reports calls with whole arguments in call order, so a malformed one holds back those after it.
type callReadiness struct {
	acc      *toolCallAccumulator
	whole    map[int64]parallelworks.ToolCall
	told     map[int64]bool
	onReady  func(parallelworks.ToolCall)
	disabled bool
}

func newCallReadiness(acc *toolCallAccumulator, onReady func(parallelworks.ToolCall)) *callReadiness {
	return &callReadiness{acc: acc, whole: map[int64]parallelworks.ToolCall{}, told: map[int64]bool{}, onReady: onReady, disabled: onReady == nil}
}

// starting notes a call opening at idx, which makes every call before it whole.
func (r *callReadiness) starting(idx int64) {
	if r.disabled {
		return
	}
	if _, seen := r.acc.calls[idx]; seen {
		return
	}
	for i, tc := range r.acc.calls {
		if _, ok := r.whole[i]; !ok && i < idx && json.Valid([]byte(tc.Function.Arguments)) {
			// Named now, so the call that starts and the one the reply ends with share the id.
			r.acc.name(i)
			r.whole[i] = *tc
		}
	}
}

// done notes calls the stream says are whole, which win over what the deltas assembled.
func (r *callReadiness) done(calls []parallelworks.ToolCall) {
	if r.disabled {
		return
	}
	for _, tc := range calls {
		if tc.Index != nil && json.Valid([]byte(tc.Function.Arguments)) {
			r.whole[*tc.Index] = tc
		}
	}
}

// tell reports the whole calls no earlier call is still waiting behind.
func (r *callReadiness) tell() {
	if r.disabled {
		return
	}
	indices := slices.Sorted(maps.Keys(r.acc.calls))
	for _, idx := range indices {
		if r.told[idx] {
			continue
		}
		tc, ok := r.whole[idx]
		if !ok {
			return
		}
		r.told[idx] = true
		r.onReady(tc)
	}
}

// collectStream reads from the event channel and accumulates the full result.
// It calls onContent for each text chunk and onReasoning for each thinking
// chunk (for live display).
// onProgress, when set, fires for every event received, including tool-call
// argument deltas and reasoning-only events that produce no text. A delegated
// turn's stall watchdog rides on it, so a request that is streaming something
// the user cannot see still reads as progress rather than silence.
func collectStream(ch <-chan streamEvent, onContent, onReasoning func(string), onProgress func()) StreamResult {
	return collectStreamReady(ch, onContent, onReasoning, onProgress, nil)
}

// collectStreamReady is collectStream handing calls each tool call once its arguments are whole.
func collectStreamReady(ch <-chan streamEvent, onContent, onReasoning func(string), onProgress func(), calls *replyCalls) StreamResult {
	acc := newToolCallAccumulator()
	var onReady func(parallelworks.ToolCall)
	if calls != nil {
		onReady = calls.ready
	}
	ready := newCallReadiness(acc, onReady)
	wake := calls.wakeCh()
	var result StreamResult
	var completedToolCalls []parallelworks.ToolCall
	var contentBuf, reasoningBuf bytes.Buffer
	start := time.Now()

	for {
		var evt streamEvent
		var open bool
		select {
		case evt, open = <-ch:
		case <-wake:
			calls.pump()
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

		for _, delta := range evt.ToolCallDeltas {
			idx := acc.place(delta)
			ready.starting(idx)
			acc.add(idx, delta)
		}
		ready.done(evt.DoneToolCalls)
		ready.tell()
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
