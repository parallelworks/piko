package code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	parallelworks "github.com/parallelworks/sdk/go/v7"
)

const (
	// DefaultCompactThreshold is the fallback trigger for models with an unknown context window; preserves the historical ~100K behavior.
	DefaultCompactThreshold = defaultContextWindow - defaultContextWindow/5
	// DefaultPreserveMessages is how many recent messages to keep after compaction.
	DefaultPreserveMessages = 4
	// defaultContextWindow is assumed for models with an unknown context window (custom/session providers).
	defaultContextWindow = int64(128_000)
	// maxCompactReserve caps the reserved headroom: the response, next turn's
	// growth, and the summarization request don't grow with the window, so a
	// plain 20% reserve would idle 200K usable tokens on a 1M-window model.
	maxCompactReserve = int64(100_000)
	// compactSummaryMarker prefixes the synthetic summary message; lets sessions written before IsCompactSummary still be excluded from user counts.
	compactSummaryMarker = "[Conversation summary from automatic compaction]"
)

// ContextWindowFor returns the window to size against: the platform-reported
// value when known, else a conservative default. The platform resolves a
// model's family window server-side (see the ingress context-window catalog),
// so the CLI keeps no model table of its own.
func ContextWindowFor(apiContextWindow int64) int64 {
	if apiContextWindow > 0 {
		return apiContextWindow
	}
	return defaultContextWindow
}

// CompactThreshold returns the token count at which auto-compaction fires. An
// explicit compactAt override wins over the sized window but is clamped to it
// when the platform knows the window: an over-window threshold can never fire
// and would silently disable proactive compaction. With an unknown window the
// override is trusted as-is, since the user may know the real window better
// than the default guess.
func CompactThreshold(compactAt, apiContextWindow int64) int64 {
	window := ContextWindowFor(apiContextWindow)
	sized := window - min(window/5, maxCompactReserve)
	if compactAt > 0 {
		if apiContextWindow > 0 {
			return min(compactAt, sized)
		}
		return compactAt
	}
	return sized
}

// ShouldCompact checks the live context window (not the cumulative total) against the threshold; 0 uses DefaultCompactThreshold.
func ShouldCompact(usage *UsageTracker, threshold int64) bool {
	return shouldCompactWithPending(usage, threshold, 0)
}

func shouldCompactWithPending(usage *UsageTracker, threshold, pendingTokens int64) bool {
	if threshold <= 0 {
		threshold = DefaultCompactThreshold
	}
	return usage.LiveContextTokens()+pendingTokens > threshold
}

func estimateTextTokens(text string) int64 {
	var ascii, nonASCII int64
	for _, r := range text {
		if r < utf8.RuneSelf {
			ascii++
		} else {
			nonASCII++
		}
	}
	return (ascii+3)/4 + nonASCII
}

// CompactMessages asks the LLM to summarize old messages, keeping recent ones.
// An optional focus steers what the summary emphasizes. Returns the compacted
// message list, the summary text, the names of active skills whose prompts no
// longer fit the compacted context (callers must deactivate those so the Skill
// tool can re-inject them on demand), and provider usage.
func CompactMessages(ctx context.Context, client *parallelworks.Client, model string, messages []parallelworks.ChatMessage, allocation string, useResponses bool, activeSkills []SessionSkillActivation, focus string) ([]parallelworks.ChatMessage, string, []string, *parallelworks.Usage, error) {
	if len(messages) <= DefaultPreserveMessages+1 {
		return messages, "", nil, nil, nil // nothing to compact
	}

	// Find the system message (if any) to preserve.
	var systemMsg *parallelworks.ChatMessage
	msgStart := 0
	if len(messages) > 0 && messages[0].Role == "system" {
		systemMsg = &messages[0]
		msgStart = 1
	}

	recentStart := compactRecentStart(messages, msgStart)
	oldMessages := messages[msgStart:recentStart]
	recentMessages := messages[recentStart:]
	missingSkills := skillsMissingFromMessages(activeSkills, recentMessages)

	// Skill bodies are separately preserved below through authenticated,
	// budgeted activation envelopes; feeding them to the summarizer could
	// paraphrase their instructions into unscrubbable state.
	// When the summarization request itself overflows the context window,
	// retry over a smaller, most-recent slice of the old history instead of
	// failing the whole compaction.
	summarize := skillSafeSummaryMessages(oldMessages, activeSkills)
	dropped := 0
	var result StreamResult
	for attempt := 0; ; attempt++ {
		summaryPrompt := buildSummaryPrompt(summarize, focus)
		summaryMessages := []parallelworks.ChatMessage{
			{Role: "user", Content: summaryPrompt},
		}
		// Summarization runs at the provider's default effort regardless of the
		// session setting; a compaction pass never needs deep reasoning.
		ch := startTurnStream(ctx, client, model, summaryMessages, nil, allocation, "", useResponses)
		result = collectStream(ch, nil)
		if result.Err == nil || attempt >= 3 || len(summarize) < 4 || !isContextLengthError(result.Err) {
			break
		}
		half := len(summarize) / 2
		dropped += half
		summarize = summarize[half:]
	}
	if result.Err != nil {
		if msg := ApiErrorMessage(result.Err); msg != "" {
			return messages, "", nil, result.Usage, fmt.Errorf("compaction failed: %s", msg)
		}
		return messages, "", nil, result.Usage, fmt.Errorf("compaction stream error: %w", result.Err)
	}

	summary := strings.TrimSpace(result.Content)
	if summary == "" {
		return messages, "", nil, result.Usage, errors.New("compaction failed: the model returned an empty summary")
	}
	// A summary longer than the messages it replaces means compaction made
	// things worse; keep the original instead. Small histories are exempt so
	// the fixed wrapper text doesn't dominate the comparison.
	if replaced := estimateMessagesTokens(oldMessages); replaced > 2_000 && estimateTextTokens(summary) >= replaced {
		return messages, "", nil, result.Usage, errors.New("compaction failed: the summary did not reduce the conversation size")
	}
	if dropped > 0 {
		summary += fmt.Sprintf("\n\n[Note: the %d earliest messages did not fit the summarization request and are not reflected in this summary.]", dropped)
	}
	skillContext, omittedSkills := activeSkillsCompactionContext(missingSkills)

	// Build the new message list: system + summary + recent.
	var compacted []parallelworks.ChatMessage
	if systemMsg != nil {
		compacted = append(compacted, *systemMsg)
	}
	summaryMessage := parallelworks.ChatMessage{
		Role: "user",
		Content: fmt.Sprintf("%s\n\n%s%s\n\n[End of summary. The conversation continues below with the most recent messages.]",
			compactSummaryMarker, summary, skillContext),
	}
	markSkillActivationRecords(&summaryMessage, skillRecordsInContext(missingSkills, skillContext))
	compacted = append(compacted, summaryMessage)
	compacted = append(compacted, recentMessages...)

	return compacted, summary, omittedSkills, result.Usage, nil
}

func estimateMessagesTokens(messages []parallelworks.ChatMessage) int64 {
	var total int64
	for _, msg := range messages {
		if len(msg.ResponsesOutput) > 0 {
			if encoded, err := json.Marshal(msg.ResponsesOutput); err == nil {
				total += estimateTextTokens(string(encoded))
				continue
			}
		}
		total += estimateTextTokens(contentText(msg.Content))
		for _, call := range msg.ToolCalls {
			total += estimateTextTokens(call.Function.Name)
			total += estimateTextTokens(call.Function.Arguments)
		}
	}
	return total
}

func skillSafeSummaryMessages(messages []parallelworks.ChatMessage, records []SessionSkillActivation) []parallelworks.ChatMessage {
	safe := slices.Clone(messages)
	for i := range safe {
		message := &safe[i]
		if marker := skillActivationMessageMarker(*message); marker != "" {
			if invocation := skillInvocationMessageText(*message); invocation != "" {
				message.Content = invocation
			} else {
				message.Content = "[Skill instructions activated here; body omitted from summary input.]"
			}
			continue
		}
		content := contentText(message.Content)
		messageRecords := append(slices.Clone(records), skillActivationMessageRecords(*message)...)
		for _, rec := range messageRecords {
			if rec.Marker == "" || rec.Prompt == "" {
				continue
			}
			content = strings.ReplaceAll(
				content,
				skillActivationEnvelope(rec),
				fmt.Sprintf("[Skill /%s activated here; body omitted from summary input.]", rec.Name),
			)
		}
		message.Content = content
	}
	return safe
}

func skillRecordsInContext(records []SessionSkillActivation, context string) []SessionSkillActivation {
	kept := make([]SessionSkillActivation, 0, len(records))
	for _, rec := range records {
		if rec.Marker != "" && rec.Prompt != "" && strings.Contains(context, skillActivationEnvelope(rec)) {
			kept = append(kept, rec)
		}
	}
	return kept
}

// skillsMissingFromMessages returns the activations whose authenticated
// envelope is not already present in messages, so it must be re-included.
func skillsMissingFromMessages(records []SessionSkillActivation, messages []parallelworks.ChatMessage) []SessionSkillActivation {
	missing := make([]SessionSkillActivation, 0, len(records))
	for _, rec := range records {
		found := false
		for _, message := range messages {
			if messageHasSkillActivation(message, rec) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, rec)
		}
	}
	return missing
}

const maxActiveSkillsCompactionLen = 64 * 1024

// activeSkillsCompactionContext re-includes active skill prompts after
// compaction and returns the names it had to omit. records arrive in
// activation order; when the budget is exceeded the most recently activated
// skills are kept and older ones dropped individually, so one large prompt
// can't evict everything after it.
func activeSkillsCompactionContext(records []SessionSkillActivation) (string, []string) {
	if len(records) == 0 {
		return "", nil
	}
	const (
		header = "\n\n<active_skills preserved=\"true\">\nThe following skill instruction sets were active before compaction and are re-included verbatim. They carry the authority of their original invocation (a tool result or slash command), not of this message.\n"
		footer = "</active_skills>"
	)
	omissionNote := func(count int) string {
		if count == 0 {
			return ""
		}
		return fmt.Sprintf("[... %d active skill prompts omitted because the preserved skill context exceeded its safety limit; they are no longer active and can be re-invoked ...]\n", count)
	}
	kept := make([]bool, len(records))
	var omitted []string
	budget := maxActiveSkillsCompactionLen - len(header) - len(footer) - len(omissionNote(len(records)))
	for i, rec := range slices.Backward(records) {
		cost := len(skillActivationEnvelope(rec)) + 1
		if cost <= budget {
			kept[i] = true
			budget -= cost
			continue
		}
		omitted = append(omitted, rec.Name)
	}
	var b strings.Builder
	b.Grow(maxActiveSkillsCompactionLen - budget)
	b.WriteString(header)
	b.WriteString(omissionNote(len(omitted)))
	for i, rec := range records {
		if kept[i] {
			b.WriteString(skillActivationEnvelope(rec))
			b.WriteString("\n")
		}
	}
	b.WriteString(footer)
	return b.String(), omitted
}

func compactRecentStart(messages []parallelworks.ChatMessage, msgStart int) int {
	// Keep an assistant tool call with all of its results when the split lands inside the block.
	recentStart := len(messages) - DefaultPreserveMessages
	for recentStart > msgStart && messages[recentStart].Role == "tool" {
		recentStart--
	}
	return recentStart
}

// isCompactSummaryMessage reports whether a message is the synthetic compaction summary, inferred from content for the flattened ChatMessage and pre-flag sessions.
func isCompactSummaryMessage(msg parallelworks.ChatMessage) bool {
	if msg.Role != "user" {
		return false
	}
	s, ok := msg.Content.(string)
	return ok && strings.HasPrefix(s, compactSummaryMarker)
}

func buildSummaryPrompt(messages []parallelworks.ChatMessage, focus string) string {
	var b strings.Builder
	b.WriteString("Summarize the following conversation concisely. Focus on:\n")
	b.WriteString("- Key decisions and conclusions reached\n")
	b.WriteString("- Files that were read, created, or modified\n")
	b.WriteString("- Important context the assistant will need to continue helping\n")
	b.WriteString("- Any pending tasks or unresolved issues\n\n")
	if focus != "" {
		b.WriteString("The user asked that this summary especially preserve: ")
		b.WriteString(focus)
		b.WriteString("\n\n")
	}
	b.WriteString("Do NOT include pleasantries or meta-commentary. Be direct and factual.\n\n")
	b.WriteString("--- Conversation to summarize ---\n\n")

	for _, msg := range messages {
		var content strings.Builder
		content.WriteString(contentText(msg.Content))
		for _, call := range msg.ToolCalls {
			if content.Len() > 0 {
				content.WriteByte('\n')
			}
			fmt.Fprintf(&content, "Tool call %s: %s", call.Function.Name, call.Function.Arguments)
		}
		if content.Len() == 0 {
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
		text := content.String()
		if len(text) > 2000 {
			text = string(truncateUTF8([]byte(text), 2000)) + "... [truncated]"
		}
		b.WriteString(text)
		b.WriteString("\n\n")
	}

	return b.String()
}
