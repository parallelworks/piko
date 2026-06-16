package code

import (
	"context"
	"fmt"
	"strings"

	parallelworks "github.com/parallelworks/sdk/go/v7"
)

const (
	// DefaultCompactThreshold is the token count at which auto-compaction triggers.
	DefaultCompactThreshold = 100_000
	// DefaultPreserveMessages is how many recent messages to keep after compaction.
	DefaultPreserveMessages = 4
)

// ShouldCompact returns true if the live context window exceeds the token
// threshold. A threshold of 0 uses DefaultCompactThreshold, so the compactAt
// setting takes effect when configured. It reads the most recent context size,
// not the cumulative session total — otherwise compaction would fire on every
// turn forever once the lifetime total crossed the threshold, even though each
// post-compaction context is small.
func ShouldCompact(usage *UsageTracker, threshold int64) bool {
	if threshold <= 0 {
		threshold = DefaultCompactThreshold
	}
	return usage.LiveContextTokens() > threshold
}

// CompactMessages asks the LLM to summarize old messages, keeping recent ones.
// Returns the compacted message list and the summary text.
func CompactMessages(ctx context.Context, client *parallelworks.Client, model string, messages []parallelworks.ChatMessage, allocation string) ([]parallelworks.ChatMessage, string, error) {
	if len(messages) <= DefaultPreserveMessages+1 {
		return messages, "", nil // nothing to compact
	}

	// Find the system message (if any) to preserve.
	var systemMsg *parallelworks.ChatMessage
	msgStart := 0
	if len(messages) > 0 && messages[0].Role == "system" {
		systemMsg = &messages[0]
		msgStart = 1
	}

	// Split into "old" (to summarize) and "recent" (to preserve). A "tool"
	// message must immediately follow its assistant tool_calls message, so if the
	// preserved window would begin on an orphaned tool result (its assistant turn
	// is being summarized away) advance the boundary past it — otherwise the next
	// request is rejected with a dangling tool result.
	recentStart := len(messages) - DefaultPreserveMessages
	for recentStart < len(messages) && messages[recentStart].Role == "tool" {
		recentStart++
	}
	oldMessages := messages[msgStart:recentStart]
	recentMessages := messages[recentStart:]

	// Build a summary request.
	summaryPrompt := buildSummaryPrompt(oldMessages)

	summaryMessages := []parallelworks.ChatMessage{
		{Role: "user", Content: summaryPrompt},
	}

	ch := startStream(ctx, client, model, summaryMessages, nil, "", allocation)
	result := collectStream(ch, nil)
	if result.Err != nil {
		return messages, "", fmt.Errorf("compaction stream error: %w", result.Err)
	}

	summary := result.Content

	// Build the new message list: system + summary + recent.
	var compacted []parallelworks.ChatMessage
	if systemMsg != nil {
		compacted = append(compacted, *systemMsg)
	}
	compacted = append(compacted, parallelworks.ChatMessage{
		Role: "user",
		Content: fmt.Sprintf("[Conversation summary from automatic compaction]\n\n%s\n\n[End of summary. The conversation continues below with the most recent messages.]",
			summary),
	})
	compacted = append(compacted, recentMessages...)

	return compacted, summary, nil
}

func buildSummaryPrompt(messages []parallelworks.ChatMessage) string {
	var b strings.Builder
	b.WriteString("Summarize the following conversation concisely. Focus on:\n")
	b.WriteString("- Key decisions and conclusions reached\n")
	b.WriteString("- Files that were read, created, or modified\n")
	b.WriteString("- Important context the assistant will need to continue helping\n")
	b.WriteString("- Any pending tasks or unresolved issues\n\n")
	b.WriteString("Do NOT include pleasantries or meta-commentary. Be direct and factual.\n\n")
	b.WriteString("--- Conversation to summarize ---\n\n")

	for _, msg := range messages {
		content := ""
		switch v := msg.Content.(type) {
		case string:
			content = v
		}
		if content == "" {
			continue
		}

		switch msg.Role {
		case "user":
			b.WriteString("User: ")
		case "assistant":
			b.WriteString("Assistant: ")
		case "tool":
			b.WriteString("Tool result: ")
		default:
			continue
		}

		// Truncate very long messages in the summary input.
		if len(content) > 2000 {
			content = content[:2000] + "... [truncated]"
		}
		b.WriteString(content)
		b.WriteString("\n\n")
	}

	return b.String()
}
