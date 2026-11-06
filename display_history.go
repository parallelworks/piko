package code

import (
	"context"
	"slices"

	parallelworks "github.com/parallelworks/sdk/go/v7"
)

const displayKindProperty = "pw_display_kind"
const terminalTurnIdProperty = "pw_terminal_turn_id"

type terminalTurnContextKey struct{}

func withTerminalTurn(ctx context.Context, turnId string) context.Context {
	return context.WithValue(ctx, terminalTurnContextKey{}, turnId)
}

func terminalTurnId(ctx context.Context) string {
	id, _ := ctx.Value(terminalTurnContextKey{}).(string)
	return id
}

func messageTerminalTurnId(message parallelworks.ChatMessage) string {
	id, _ := message.AdditionalProperties[terminalTurnIdProperty].(string)
	return id
}

func markTerminalTurn(message *parallelworks.ChatMessage, turnId string) {
	if turnId != "" {
		setMessageProperty(message, terminalTurnIdProperty, turnId)
	}
}

// displayHistoryMessage follows After provider messages, without joining their context.
type displayHistoryMessage struct {
	After   int
	Message parallelworks.ChatMessage
}

func messageEntryType(message parallelworks.ChatMessage) string {
	if messageDisplayKind(message) != "" {
		return "display"
	}
	return "message"
}

func conversationEntries(entries []SessionMessage) []SessionMessage {
	return slices.DeleteFunc(slices.Clone(entries), func(entry SessionMessage) bool { return entry.DisplayKind != "" })
}

func messageDisplayKind(message parallelworks.ChatMessage) string {
	kind, _ := message.AdditionalProperties[displayKindProperty].(string)
	return kind
}

func splitDisplayHistory(messages []parallelworks.ChatMessage) ([]parallelworks.ChatMessage, []displayHistoryMessage) {
	var display []displayHistoryMessage
	conversation := make([]parallelworks.ChatMessage, 0, len(messages))
	for _, message := range messages {
		if messageDisplayKind(message) != "" {
			display = append(display, displayHistoryMessage{After: len(dropLeadingSystem(conversation)), Message: message})
		} else {
			conversation = append(conversation, message)
		}
	}
	return conversation, display
}

func mergeDisplayHistory(messages []parallelworks.ChatMessage, display []displayHistoryMessage, skip int) []parallelworks.ChatMessage {
	messages = dropLeadingSystem(messages)
	var merged []parallelworks.ChatMessage
	d := 0
	for i := 0; i <= len(messages); i++ {
		for d < len(display) && display[d].After <= i {
			if i >= skip {
				merged = append(merged, display[d].Message)
			}
			d++
		}
		if i < len(messages) && i >= skip {
			merged = append(merged, messages[i])
		}
	}
	return merged
}

func (a *Agent) transcriptTailLocked() *parallelworks.ChatMessage {
	if n := len(a.displayHistory); n > 0 && a.displayHistory[n-1].After == len(dropLeadingSystem(a.messages)) {
		return &a.displayHistory[n-1].Message
	}
	if len(a.messages) > 0 {
		return &a.messages[len(a.messages)-1]
	}
	return nil
}

func (a *Agent) appendDisplayMessage(message parallelworks.ChatMessage, kind string) {
	setMessageProperty(&message, displayKindProperty, kind)
	a.messagesMu.Lock()
	a.displayHistory = append(a.displayHistory, displayHistoryMessage{After: len(dropLeadingSystem(a.messages)), Message: message})
	a.messagesMu.Unlock()
	if a.sessionId != "" {
		a.ensureSessionHeader()
		_ = AppendMessageAs(a.sessionId, message, a.messageAuthor(message))
	}
}

func (a *Agent) recordTurnError(ctx context.Context, prompt string, pastes []pasteRecord, images []ImageAttachment, err error) {
	if a.promptDropped && (prompt != "" || len(images) > 0) {
		message := parallelworks.ChatMessage{Role: "user", Content: multimodalContent(prompt, images)}
		markPasteRecords(&message, pastes)
		a.appendDisplayMessage(message, "user")
	}
	message := parallelworks.ChatMessage{Role: "assistant", Content: err.Error()}
	markTerminalTurn(&message, terminalTurnId(ctx))
	a.appendDisplayMessage(message, "error")
	if a.sessionId != "" {
		_ = a.saveHeader()
	}
}

func displayHistoryFromEntries(entries []SessionMessage) []displayHistoryMessage {
	_, display := splitDisplayHistory(entriesToTranscriptMessages(entries))
	return display
}

func (a *Agent) snapshotTranscript() []parallelworks.ChatMessage {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	return mergeDisplayHistory(slices.Clone(a.conversationLocked()), a.displayHistory, 0)
}
