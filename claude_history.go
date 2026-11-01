package code

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func (s *Session) clearClaudeRuntime() {
	s.ClaudeSessionID, s.ClaudeTranscriptPath, s.ClaudeHistoryDigest = "", "", ""
}

func claudeHistoryDigest(messages []parallelworks.ChatMessage) string {
	portable := make([]parallelworks.ChatMessage, 0, len(messages))
	for _, message := range messages {
		if message.Role == "system" {
			continue
		}
		message.ResponsesOutput, message.ReasoningContent = nil, nil
		// A turn's end line and recap land on its last message after the digest is recorded.
		if message.AdditionalProperties != nil {
			message.AdditionalProperties = maps.Clone(message.AdditionalProperties)
			delete(message.AdditionalProperties, turnEndProperty)
			delete(message.AdditionalProperties, recapProperty)
		}
		portable = append(portable, message)
	}
	data, err := json.Marshal(portable)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func claudeHistory(messages []parallelworks.ChatMessage) ([]claudecode.HistoryMessage, error) {
	var history []claudecode.HistoryMessage
	for _, message := range repairToolCallPairing(messages) {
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
			if exact := claudecode.ToolInputNumberContext(json.RawMessage(call.Function.Arguments)); exact != "" {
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
	var parts []contentPart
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
	var parts []contentPart
	for _, block := range blocks {
		switch block.Type {
		case "text":
			parts = append(parts, contentPart{Type: "text", Text: block.Text})
		case "image":
			if block.Source.Type != "base64" {
				return string(content)
			}
			parts = append(parts, contentPart{Type: "image_url", ImageURL: &imageURLPart{URL: "data:" + block.Source.MediaType + ";base64," + block.Source.Data}})
		default:
			return string(content)
		}
	}
	return parts
}
