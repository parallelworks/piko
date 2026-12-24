package piko

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const (
	// recapBudgetTokens caps what a recap reads: the newest prompts and replies, which carry the goal and the task at hand.
	recapBudgetTokens = int64(4_000)
	recapMaxChars     = 400
	recapMaxFailures  = 3
	// A recap needs this many user-side messages, tool results included, and this many since the last recap.
	recapMinMessages      = 3
	recapMinMessagesSince = 2
)

const recapPrompt = "The user has been away and is returning to this session. In one or two plain sentences of fewer than 40 words, with no markdown, say what the session is working toward and what it is doing now, then the single next step. Leave out how the cause was found, the details of any fix, side tasks, and asides set off with dashes."

const recapProperty = "pw_recap"

func (a *Agent) generateRecap(ctx context.Context, conversation []parallelworks.ChatMessage) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, serverapi.RecapTimeout)
	defer cancel()
	messages := []parallelworks.ChatMessage{{Role: "user", Content: recapRequest(conversation)}}
	content, err := a.completeAtCheapestEffort(ctx, "", messages, a.usageRecorder(ctx, "recap"))
	if err != nil {
		return "", err
	}
	return capRecap(content), nil
}

// recapRequest reads prose only: tool calls and their results are the fix internals the prompt says to skip, and the bulk of the cost.
func recapRequest(conversation []parallelworks.ChatMessage) string {
	prose := make([]parallelworks.ChatMessage, 0, len(conversation))
	for _, msg := range conversation {
		if msg.Role == "tool" {
			continue
		}
		msg.ToolCalls = nil
		prose = append(prose, msg)
	}
	var b strings.Builder
	b.WriteString("--- Conversation ---\n\n")
	entries, dropped := selectSummaryMessages(prose, recapBudgetTokens-estimateTextTokens(recapPrompt))
	if dropped > 0 {
		fmt.Fprintf(&b, "[... %d earlier messages omitted ...]\n\n", dropped)
	}
	for _, entry := range entries {
		b.WriteString(entry)
		b.WriteString("\n\n")
	}
	b.WriteString("--- End of conversation ---\n\n")
	b.WriteString(recapPrompt)
	return b.String()
}

// capRecap keeps a recap to one short paragraph, cut after the last whole word that fits.
func capRecap(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= recapMaxChars {
		return text
	}
	cut := string(runes[:recapMaxChars])
	if i := strings.LastIndexByte(cut, ' '); i > 0 && runes[recapMaxChars] != ' ' {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:") + "…"
}

// recapDue reports whether enough happened since the last recap for another to say something new.
func recapDue(conversation []parallelworks.ChatMessage) bool {
	total, since := 0, -1
	for _, msg := range slices.Backward(conversation) {
		if since < 0 && messageRecap(msg) != "" {
			since = total
		}
		if msg.Role == "tool" || isPersonsMessage(msg) {
			total++
		}
	}
	if since < 0 {
		since = total
	}
	return total >= recapMinMessages && since >= recapMinMessagesSince
}

func hasRecapContent(msg parallelworks.ChatMessage) bool {
	if msg.Role == "assistant" {
		return strings.TrimSpace(chatcontent.Text(msg.Content)) != ""
	}
	return isCompactSummaryMessage(msg) || isPersonsMessage(msg)
}

func isPersonsMessage(msg parallelworks.ChatMessage) bool {
	if msg.Role != "user" {
		return false
	}
	text := userVisibleText(msg)
	return text != "" && !isSyntheticUserMessage(text) && !isCompactSummaryMessage(msg)
}

// recordRecap keeps the recap with the message it follows, unless the conversation grew from the length it was written for.
func (a *Agent) recordRecap(text, sessionId string, length int) (replyId string, ok bool) {
	a.messagesMu.Lock()
	last := a.transcriptTailLocked()
	if len(a.messages) != length || last == nil || last.Role == "system" || messageRecap(*last) != "" {
		a.messagesMu.Unlock()
		return "", false
	}
	markRecap(last, text)
	replyId = messageReplyId(*last)
	a.messagesMu.Unlock()
	_ = appendRecap(sessionId, text)
	return replyId, true
}

func markRecap(m *parallelworks.ChatMessage, text string) {
	setMessageProperty(m, recapProperty, text)
}

func messageRecap(m parallelworks.ChatMessage) string {
	text, _ := m.AdditionalProperties[recapProperty].(string)
	return text
}
