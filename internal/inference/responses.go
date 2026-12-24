package inference

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"
	"github.com/openai/openai-go/v4/shared"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/responseitems"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/rs/zerolog/log"
)

// buildResponsesRequest converts the chat-shaped conversation into typed
// Responses API params. The leading run of system messages becomes
// instructions. Assistant turns that carry raw Responses output items
// (reasoning with encrypted_content, function calls) are replayed verbatim so
// reasoning context survives across turns despite store=false.
func buildResponsesRequest(model string, messages []parallelworks.ChatMessage, tools []parallelworks.Tool, effort string, summary bool) responses.ResponseNewParams {
	var instructions []string
	input := make(responses.ResponseInputParam, 0, len(messages))

	for _, msg := range messages {
		switch msg.Role {
		case "system":
			if len(input) == 0 {
				instructions = append(instructions, chatcontent.Text(msg.Content))
				continue
			}
			input = append(input, responses.ResponseInputItemParamOfMessage(chatcontent.Text(msg.Content), responses.EasyInputMessageRoleSystem))

		case "user":
			input = append(input, responsesUserMessage(msg.Content))

		case "assistant":
			if replayed := replayResponsesOutput(msg.ResponsesOutput); len(replayed) > 0 {
				input = append(input, replayed...)
				continue
			}
			text := chatcontent.Text(msg.Content)
			if text != "" || len(msg.ToolCalls) == 0 {
				input = append(input, responses.ResponseInputItemParamOfMessage(text, responses.EasyInputMessageRoleAssistant))
			}
			for _, tc := range msg.ToolCalls {
				callID := ""
				if tc.ID != nil {
					callID = *tc.ID
				}
				input = append(input, responses.ResponseInputItemParamOfFunctionCall(tc.Function.Arguments, callID, tc.Function.Name))
			}

		case "tool":
			callID := ""
			if msg.ToolCallID != nil {
				callID = *msg.ToolCallID
			}
			input = append(input, responsesToolResult(callID, msg.Content))
		}
	}

	req := responses.ResponseNewParams{
		Model: model,
		Input: responses.ResponseNewParamsInputUnion{OfInputItemList: input},
		// Transcripts live in the machine-local session store; never let the provider persist responses.
		// Encrypted reasoning keeps chain-of-thought continuity across turns
		// without server-side state.
		Store:   param.NewOpt(false),
		Include: []responses.ResponseIncludable{responses.ResponseIncludableReasoningEncryptedContent},
	}
	if joined := strings.Join(instructions, "\n\n"); joined != "" {
		req.Instructions = param.NewOpt(joined)
	}
	if effort != "" {
		req.Reasoning.Effort = shared.ReasoningEffort(effort)
	}
	if summary {
		req.Reasoning.Summary = shared.ReasoningSummaryAuto
	}

	if len(tools) > 0 {
		req.Tools = make([]responses.ToolUnionParam, 0, len(tools))
		for _, t := range tools {
			fn := responses.FunctionToolParam{
				Name:       t.Function.Name,
				Parameters: t.Function.Parameters,
				// Responses defaults strict to true, which rejects tool schemas
				// that aren't strict-mode valid; match chat behavior.
				Strict: param.NewOpt(false),
			}
			if t.Function.Description != nil {
				fn.Description = param.NewOpt(*t.Function.Description)
			}
			req.Tools = append(req.Tools, responses.ToolUnionParam{OfFunction: &fn})
		}
		// Same rationale as the chat transport: some providers only emit tool
		// calls when tool_choice is explicit.
		req.ToolChoice = responses.ResponseNewParamsToolChoiceUnion{
			OfToolChoiceMode: param.NewOpt(responses.ToolChoiceOptionsAuto),
		}
	}

	return req
}

// HasResponsesOutput reports whether any message carries raw provider output to replay.
func HasResponsesOutput(messages []parallelworks.ChatMessage) bool {
	for _, msg := range messages {
		if len(msg.ResponsesOutput) > 0 {
			return true
		}
	}
	return false
}

// ResponseError is a failure the provider reports inside a Responses stream, whose HTTP status is 200.
type ResponseError struct {
	Code    string
	Message string
}

func (e *ResponseError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return "response stream failed"
}

// OnlyThinking reports output that holds Anthropic thinking blocks, which unlike
// Responses items leave a turn's text and tool calls to the message itself.
func OnlyThinking(items []any) bool {
	for _, item := range items {
		block, ok := item.(map[string]any)
		if !ok || (block["type"] != "thinking" && block["type"] != "redacted_thinking") {
			return false
		}
	}
	return true
}

// WithoutResponsesOutput returns a copy of messages with cached Responses
// output items removed, so history falls back to plain chat shape.
func WithoutResponsesOutput(messages []parallelworks.ChatMessage) []parallelworks.ChatMessage {
	out := make([]parallelworks.ChatMessage, len(messages))
	copy(out, messages)
	for i := range out {
		out[i].ResponsesOutput = nil
	}
	return out
}

// replayResponsesOutput converts raw output items captured from a prior
// response back into typed input items.
func replayResponsesOutput(items []any) []responses.ResponseInputItemUnionParam {
	replayed := make([]responses.ResponseInputItemUnionParam, 0, len(items))
	for _, item := range items {
		raw, err := json.Marshal(item)
		if err != nil {
			continue
		}
		typed, err := replayResponsesItem(raw)
		if err != nil {
			log.Debug().Err(err).Msg("piko: dropping unreplayable responses item")
			continue
		}
		replayed = append(replayed, typed)
	}
	return replayed
}

// An assistant message needs the output-message variant explicitly: the union
// resolves type:"message" to the easy-input shape, which has no output_text
// content variant and so drops the text.
func replayResponsesItem(raw []byte) (responses.ResponseInputItemUnionParam, error) {
	var head struct {
		Type string `json:"type"`
		Role string `json:"role"`
	}
	if err := json.Unmarshal(raw, &head); err == nil && head.Type == "message" && head.Role == "assistant" {
		var msg responses.ResponseOutputMessageParam
		if err := json.Unmarshal(raw, &msg); err != nil {
			return responses.ResponseInputItemUnionParam{}, err
		}
		return responses.ResponseInputItemUnionParam{OfOutputMessage: &msg}, nil
	}
	var typed responses.ResponseInputItemUnionParam
	if err := typed.UnmarshalJSON(raw); err != nil {
		return responses.ResponseInputItemUnionParam{}, err
	}
	return typed, nil
}

// responsesUserMessage builds a user message item, preserving image parts.
func responsesUserMessage(content any) responses.ResponseInputItemUnionParam {
	var parts responses.ResponseInputMessageContentListParam
	chatcontent.EachPart(content,
		func(text string) {
			parts = append(parts, responses.ResponseInputContentParamOfInputText(text))
		},
		func(url string) {
			parts = append(parts, responses.ResponseInputContentUnionParam{
				OfInputImage: &responses.ResponseInputImageParam{
					Detail:   responses.ResponseInputImageDetailAuto,
					ImageURL: param.NewOpt(url),
				},
			})
		},
	)
	if len(parts) > 0 {
		return responses.ResponseInputItemParamOfMessage(parts, responses.EasyInputMessageRoleUser)
	}
	return responses.ResponseInputItemParamOfMessage(chatcontent.Text(content), responses.EasyInputMessageRoleUser)
}

// responsesToolResult builds a function_call_output item, preserving image
// parts (e.g. ReadFile on an image) as native input_image content.
func responsesToolResult(callID string, content any) responses.ResponseInputItemUnionParam {
	var parts responses.ResponseFunctionCallOutputItemListParam
	chatcontent.EachPart(content,
		func(text string) {
			parts = append(parts, responses.ResponseFunctionCallOutputItemParamOfInputText(text))
		},
		func(url string) {
			parts = append(parts, responses.ResponseFunctionCallOutputItemUnionParam{
				OfInputImage: &responses.ResponseInputImageContentParam{
					Detail:   "auto",
					ImageURL: param.NewOpt(url),
				},
			})
		},
	)
	var item responses.ResponseInputItemUnionParam
	if len(parts) > 0 {
		item = responses.ResponseInputItemParamOfFunctionCallOutput(parts)
	} else {
		item = responses.ResponseInputItemParamOfFunctionCallOutput(chatcontent.Text(content))
	}
	item.OfFunctionCallOutput.CallID = param.NewOpt(callID)
	return item
}

func startResponsesStream(ctx context.Context, client *parallelworks.Client, model string, messages []parallelworks.ChatMessage, tools []parallelworks.Tool, allocation, effort string, summary bool, opts ...parallelworks.StreamOption) <-chan Event {
	ch := make(chan Event, 64)

	go func() {
		defer close(ch)

		to, err := resolveTarget(client, model, allocation)
		if err != nil {
			ch <- Event{Err: err}
			return
		}

		req := buildResponsesRequest(to.model, messages, tools, effort, summary)
		jsonBody, err := marshalResponsesRequest(req)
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
			Msg("piko: sending responses request")

		headers := to.headers

		resp, err := to.client.Stream(ctx, "POST", to.prefix+"/responses", bytes.NewReader(jsonBody), headers, opts...)
		if err != nil {
			log.Debug().Err(err).Msg("piko: responses stream request failed")
			ch <- Event{Err: MarkTransportError(err)}
			return
		}
		defer resp.Body.Close()

		emitInferenceHeaders(resp.Header, ch)

		contentType := resp.Header.Get("Content-Type")
		if contentType != "" && !strings.Contains(contentType, "text/event-stream") {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4000))
			ch <- Event{Err: fmt.Errorf("expected an event-stream response, got content-type %q: %s", contentType, strings.TrimSpace(string(body)))}
			return
		}

		readResponsesStream(resp.Body, ch)
	}()

	return ch
}

// marshalResponsesRequest serializes the typed params with stream:true, which
// the SDK normally injects at its own transport layer.
func marshalResponsesRequest(req responses.ResponseNewParams) ([]byte, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	m["stream"] = json.RawMessage("true")
	return json.Marshal(m)
}

// readResponsesStream translates typed Responses SSE events into the same
// Event shape the chat transport emits, so Collect and the
// tool-call accumulator work unchanged.
func readResponsesStream(r io.Reader, ch chan<- Event) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	reasoningParts := 0
	for scanner.Scan() {
		line := scanner.Bytes()
		data, ok := bytes.CutPrefix(line, []byte("data: "))
		if !ok || bytes.HasPrefix(data, []byte("[DONE]")) {
			continue
		}

		var event responses.ResponseStreamEventUnion
		if err := json.Unmarshal(data, &event); err != nil {
			log.Debug().Err(err).Msg("piko: unparseable responses SSE event")
			continue
		}

		switch event.Type {
		case "response.output_text.delta", "response.refusal.delta":
			if event.Delta != "" {
				ch <- Event{Content: event.Delta}
			}

		case "response.reasoning_summary_part.added":
			reasoningParts++
			if reasoningParts > 1 {
				ch <- Event{Reasoning: "\n\n"}
			}

		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			if event.Delta != "" {
				ch <- Event{Reasoning: event.Delta}
			}

		case "response.output_item.added":
			if event.Item.Type == "reasoning" {
				ch <- Event{ThinkingStarted: true}
				continue
			}
			if event.Item.Type != "function_call" {
				continue
			}
			idx := event.OutputIndex
			callID := event.Item.CallID
			callType := "function"
			ch <- Event{ToolCallDeltas: []parallelworks.ToolCall{{
				Index: &idx,
				ID:    &callID,
				Type:  &callType,
				Function: parallelworks.FunctionCall{
					Name:      event.Item.Name,
					Arguments: event.Item.Arguments.OfString,
				},
			}}}

		case "response.function_call_arguments.delta":
			if event.Delta == "" {
				continue
			}
			idx := event.OutputIndex
			ch <- Event{ToolCallDeltas: []parallelworks.ToolCall{{
				Index:    &idx,
				Function: parallelworks.FunctionCall{Arguments: event.Delta},
			}}}

		case "response.output_item.done":
			if event.Item.Type != "function_call" || event.Item.CallID == "" || event.Item.Name == "" {
				continue
			}
			idx := event.OutputIndex
			callID := event.Item.CallID
			callType := "function"
			ch <- Event{DoneToolCalls: []parallelworks.ToolCall{{
				Index: &idx,
				ID:    &callID,
				Type:  &callType,
				Function: parallelworks.FunctionCall{
					Name:      event.Item.Name,
					Arguments: event.Item.Arguments.OfString,
				},
			}}}

		case "response.completed", "response.incomplete":
			evt := Event{
				ResponsesOutput:    rawOutputItems(event.Response.Output),
				CompletedToolCalls: responseitems.CompletedToolCalls(event.Response.Output),
				FinishReason:       strings.TrimPrefix(event.Type, "response."),
			}
			switch event.Response.IncompleteDetails.Reason {
			case "max_output_tokens":
				evt.FinishReason = "length"
			case "content_filter":
				evt.FinishReason = "content_filter"
			}
			if u := event.Response.Usage; u.TotalTokens > 0 {
				evt.Usage = &parallelworks.Usage{
					PromptTokens:        u.InputTokens,
					CompletionTokens:    u.OutputTokens,
					TotalTokens:         u.TotalTokens,
					PromptTokensDetails: &parallelworks.PromptTokensDetails{CachedTokens: u.InputTokensDetails.CachedTokens},
				}
				evt.ReasoningTokens = u.OutputTokensDetails.ReasoningTokens
			}
			ch <- evt
			ch <- Event{Done: true}
			return

		case "response.failed":
			msg := event.Response.Error.Message
			ch <- Event{Err: &ResponseError{Code: string(event.Response.Error.Code), Message: msg}}
			return

		case "error":
			msg := event.Message
			code := event.Code
			if msg == "" || code == "" {
				var nested struct {
					Error struct {
						Code    string `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				if json.Unmarshal(data, &nested) == nil {
					if msg == "" {
						msg = nested.Error.Message
					}
					if code == "" {
						code = nested.Error.Code
					}
				}
			}
			ch <- Event{Err: &ResponseError{Code: code, Message: msg}}
			return
		}
	}

	if err := scanner.Err(); err != nil {
		ch <- Event{Err: MarkTransportError(err)}
		return
	}
	ch <- Event{Err: MarkTransportError(io.ErrUnexpectedEOF)}
}

// rawOutputItems captures the byte-exact output items for verbatim replay on
// the next turn: reasoning (with encrypted_content), messages, and function
// calls, in their original order.
func rawOutputItems(output []responses.ResponseOutputItemUnion) []any {
	var items []any
	for _, item := range output {
		switch item.Type {
		case "reasoning", "message", "function_call":
			items = append(items, json.RawMessage(item.RawJSON()))
		}
	}
	return items
}
