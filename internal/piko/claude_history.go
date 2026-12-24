package piko

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/google/uuid"
	"github.com/parallelworks/piko/internal/bridgetool"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/claudecode"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// claudeResumedReplyNote answers the "No response requested." reply Claude Code adds when it resumes a transcript that ends on a user message.
const claudeResumedReplyNote = `If the reply "No response requested." appears just above, Claude Code added it when PW resumed the conversation here. You did not write it. Continue from the messages above.`

// claudeMissedNoteReminder follows a reply Claude Code finished before it passed on a message the user sent during it.
const claudeMissedNoteReminder = `You replied before receiving the user's message above. Address it now.`

// claudeTaskBatchReminder resumes Claude Code after a Task batch, whose results may only say that a subagent started or took a message mid-task.
const claudeTaskBatchReminder = `PW ran the Task calls above. Continue the existing task from what they returned. A subagent started in the background, or sent a message while mid-task, is still working: its result arrives in a later message, and the notice above is not that result.`

// claudeExchangeInput splits the conversation into the transcript Claude Code resumes, the messages it holds and the input sent after it.
func claudeExchangeInput(messages []parallelworks.ChatMessage, prompt *parallelworks.ChatMessage) ([]claudecode.HistoryMessage, []parallelworks.ChatMessage, []map[string]any, error) {
	var input []map[string]any
	if prompt != nil {
		content, err := claudeHistoryContent(prompt.Content)
		if err != nil {
			return nil, nil, nil, err
		}
		input = content
	} else {
		// Claude Code resumes a transcript that ends on a tool call as cut off, so tool results stay in the transcript.
		cut := len(messages)
		for cut > 0 && messages[cut-1].Role == "user" {
			cut--
		}
		for _, message := range messages[cut:] {
			content, err := claudeHistoryContent(message.Content)
			if err != nil {
				return nil, nil, nil, err
			}
			input = append(input, content...)
		}
		messages = messages[:cut]
	}
	history, err := claudeHistory(messages)
	if err != nil {
		return nil, nil, nil, err
	}
	resumesOnUser := len(history) > 0 && history[len(history)-1].Role == "user"
	if prompt == nil && len(input) == 0 && !resumesOnUser {
		return nil, nil, nil, errors.New("there is no pending user or tool result to continue")
	}
	if resumesOnUser {
		input = append([]map[string]any{{"type": "text", "text": systemReminder(claudeResumedReplyNote)}}, input...)
	}
	return history, messages, input, nil
}

// claudeUserMessages converts user messages for a running Claude Code, each with the UUID it echoes when the model receives it.
func claudeUserMessages(messages []parallelworks.ChatMessage) ([]claudecode.UserMessage, bool) {
	input := make([]claudecode.UserMessage, 0, len(messages))
	for _, message := range messages {
		if message.Role != "user" {
			return nil, false
		}
		content, err := claudeHistoryContent(message.Content)
		if err != nil || len(content) == 0 {
			return nil, false
		}
		input = append(input, claudecode.UserMessage{UUID: uuid.NewString(), Content: content})
	}
	return input, true
}

func (s *Session) clearClaudeRuntime() {
	s.ClaudeSessionID, s.ClaudeTranscriptPath, s.ClaudeHistoryDigest = "", "", ""
}

func (s *Session) hasClaudeRuntime() bool {
	return s.ClaudeSessionID != "" || s.ClaudeTranscriptPath != "" || s.ClaudeHistoryDigest != ""
}

// portableMessage is message as an external agent's history holds it, leaving out what only pw keeps; a system message has none.
func portableMessage(message parallelworks.ChatMessage) (parallelworks.ChatMessage, bool) {
	if message.Role == "system" {
		return message, false
	}
	message.ResponsesOutput, message.ReasoningContent = nil, nil
	// A turn's end line and recap land on its last message after the digest is recorded; the reply a message is drawn in is pw's alone.
	if message.AdditionalProperties != nil {
		message.AdditionalProperties = maps.Clone(message.AdditionalProperties)
		delete(message.AdditionalProperties, turnEndProperty)
		delete(message.AdditionalProperties, recapProperty)
		delete(message.AdditionalProperties, reasoningMsProperty)
		delete(message.AdditionalProperties, replyIdProperty)
	}
	return message, true
}

func claudeHistoryDigest(messages []parallelworks.ChatMessage) string {
	portable := make([]parallelworks.ChatMessage, 0, len(messages))
	for _, message := range messages {
		if message, ok := portableMessage(message); ok {
			portable = append(portable, message)
		}
	}
	data, err := json.Marshal(portable)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func claudeHistory(messages []parallelworks.ChatMessage) ([]claudecode.HistoryMessage, error) {
	var history []claudecode.HistoryMessage
	for _, message := range keepRepliesWhole(repairToolCallPairing(messages)) {
		if message.Role == "system" {
			continue
		}
		blocks, err := claudeHistoryContent(message.Content)
		if err != nil {
			return nil, err
		}
		role := message.Role
		if role == "tool" {
			role = "user"
			if blocks == nil {
				blocks = []map[string]any{}
			}
			blocks = []map[string]any{{"type": "tool_result", "tool_use_id": *message.ToolCallID, "content": blocks}}
			if failed, _ := message.AdditionalProperties["claude_tool_error"].(bool); failed {
				blocks[0]["is_error"] = true
			}
		}
		for _, call := range message.ToolCalls {
			var input map[string]any
			decoder := json.NewDecoder(strings.NewReader(call.Function.Arguments))
			decoder.UseNumber()
			if err := decoder.Decode(&input); err != nil || input == nil || !json.Valid([]byte(call.Function.Arguments)) {
				return nil, fmt.Errorf("cannot transfer arguments for tool %s", call.Function.Name)
			}
			name := claudecode.ToolName(call.Function.Name)
			blocks = append(blocks, map[string]any{"type": "tool_use", "id": *call.ID, "name": name, "input": input})
			if exact := bridgetool.InputNumberContext(json.RawMessage(call.Function.Arguments)); exact != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": "Tool " + call.Function.Name + " (" + *call.ID + "): " + exact})
			}
		}
		if len(blocks) == 0 {
			continue
		}
		if role != "assistant" && role != "user" {
			return nil, fmt.Errorf("cannot transfer conversation role %q", role)
		}
		// Claude emits assistant blocks separately but resumes a tool batch as one message.
		if len(history) > 0 && history[len(history)-1].Role == role && (role == "assistant" || message.Role == "tool") {
			last := &history[len(history)-1]
			last.Content = append(last.Content.([]map[string]any), blocks...)
		} else {
			history = append(history, claudecode.HistoryMessage{Role: role, Content: blocks})
		}
	}
	return history, nil
}

// keepRepliesWhole moves a result recorded mid-reply to after the reply's last block, where Claude Code expects it.
func keepRepliesWhole(messages []parallelworks.ChatMessage) []parallelworks.ChatMessage {
	out := make([]parallelworks.ChatMessage, 0, len(messages))
	var held []parallelworks.ChatMessage
	unanswered := map[string]bool{}
	for _, message := range messages {
		if message.Role == "tool" {
			delete(unanswered, *message.ToolCallID)
			held = append(held, message)
			continue
		}
		// No reply starts while a call of the last one waits for its result, so a block arriving then is still that reply's.
		if message.Role != "assistant" || len(unanswered) == 0 {
			out = append(out, held...)
			held = nil
			clear(unanswered)
		}
		for _, call := range message.ToolCalls {
			unanswered[*call.ID] = true
		}
		out = append(out, message)
	}
	return append(out, held...)
}

func claudeHistoryContent(content any) ([]map[string]any, error) {
	if content == nil {
		return nil, nil
	}
	if text, ok := content.(string); ok {
		if text == "" {
			return nil, nil
		}
		return []map[string]any{{"type": "text", "text": text}}, nil
	}
	data, err := json.Marshal(content)
	if err != nil {
		return nil, err
	}
	var parts []chatcontent.Part
	if err := json.Unmarshal(data, &parts); err != nil {
		return nil, fmt.Errorf("cannot transfer conversation content: %w", err)
	}
	var blocks []map[string]any
	for _, part := range parts {
		switch part.Type {
		case "text":
			if part.Text != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": part.Text})
			}
		case "image_url":
			if part.ImageURL == nil {
				return nil, errors.New("cannot transfer an image without a URL")
			}
			media, image, ok := strings.Cut(strings.TrimPrefix(part.ImageURL.URL, "data:"), ";base64,")
			if !ok || !strings.HasPrefix(media, "image/") {
				return nil, errors.New("only embedded images can be transferred to Claude Code")
			}
			blocks = append(blocks, map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": media, "data": image}})
		default:
			return nil, fmt.Errorf("cannot transfer conversation content type %q", part.Type)
		}
	}
	return blocks, nil
}

func claudeResultContent(content json.RawMessage) any {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var blocks []struct {
		Type   string `json:"type"`
		Text   string `json:"text"`
		Source struct {
			Type      string `json:"type"`
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
		} `json:"source"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return string(content)
	}
	var parts []chatcontent.Part
	for _, block := range blocks {
		switch block.Type {
		case "text":
			parts = append(parts, chatcontent.Part{Type: "text", Text: block.Text})
		case "image":
			if block.Source.Type != "base64" {
				return string(content)
			}
			parts = append(parts, chatcontent.Part{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: "data:" + block.Source.MediaType + ";base64," + block.Source.Data}})
		default:
			return string(content)
		}
	}
	return parts
}
