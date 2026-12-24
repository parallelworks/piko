package piko

import (
	"cmp"
	"strings"

	parallelworks "github.com/parallelworks/sdk/go/v8"

	"github.com/parallelworks/piko/internal/chatcontent"
)

// replyIdProperty names the reply a recorded message is drawn in, so a history read draws it in the row its live frames did.
const replyIdProperty = "pw_reply_id"

func messageReplyId(m parallelworks.ChatMessage) string {
	id, _ := m.AdditionalProperties[replyIdProperty].(string)
	return id
}

// opensReply marks m as beginning a reply: a prompt's or note's own id, or a new one for a ! run.
func opensReply(m *parallelworks.ChatMessage, id string) string {
	id = cmp.Or(id, newMessageId())
	setMessageProperty(m, replyIdProperty, id)
	return id
}

// closesReply is a recorded slash command, which a reader draws as the person's message, so what follows begins a new reply.
func closesReply(m parallelworks.ChatMessage) bool {
	if m.Role != "user" {
		return false
	}
	parts := chatcontent.TextParts(m.Content)
	return len(parts) > 0 && strings.HasPrefix(strings.TrimSpace(parts[0]), "<command-input>")
}

// replyLocked is the reply the next recorded message joins: the last one's, or with none named yet a new one.
func (a *Agent) replyLocked() string {
	if tail := a.transcriptTailLocked(); tail != nil {
		if id := messageReplyId(*tail); id != "" {
			return id
		}
	}
	if a.nextReply == "" {
		a.nextReply = newMessageId()
	}
	return a.nextReply
}

// joinReplyLocked names the reply m is drawn in as it is recorded; a command, which closes a reply, names the one after it.
func (a *Agent) joinReplyLocked(m *parallelworks.ChatMessage) {
	switch {
	case messageReplyId(*m) != "":
	case closesReply(*m):
		setMessageProperty(m, replyIdProperty, newMessageId())
	default:
		setMessageProperty(m, replyIdProperty, a.replyLocked())
	}
	a.nextReply = ""
}

func (a *Agent) currentReply() string {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	return a.replyLocked()
}

// leadingPrompt is the prompt of a turn that has not recorded it yet: what is recorded meanwhile goes ahead of it.
func (a *Agent) leadingPrompt() string {
	a.noticesMu.Lock()
	defer a.noticesMu.Unlock()
	if a.noticesHeld {
		return a.heldPrompt
	}
	return ""
}

// frameReply is the reply a frame sent now is drawn in; while notices wait for the turn's prompt, it is the prompt's.
func (a *Agent) frameReply() string {
	if prompt := a.leadingPrompt(); prompt != "" {
		return prompt
	}
	return a.currentReply()
}

// endReply is the reply a turn's end is recorded in: the last recorded message's.
func (a *Agent) endReply() string {
	a.messagesMu.Lock()
	defer a.messagesMu.Unlock()
	if tail := a.transcriptTailLocked(); tail != nil {
		return messageReplyId(*tail)
	}
	return ""
}

// elidesReply is a frame the feed sends without its reply when the frame before it named the same one: those the turn
// sends, which always name one, so a frame of another kind that names none was never named.
func elidesReply(eventType string) bool {
	switch eventType {
	case "chunk", "reasoning", "retract", "tool_start", "tool_end":
		return true
	}
	return false
}

// drawnInReply is a frame a reader draws in a reply rather than as a message of its own.
func drawnInReply(eventType string) bool {
	switch eventType {
	case "chunk", "reasoning", "retract", "tool_start", "tool_end", "notice", "warning", "error", "done", "subagent_delivered":
		return true
	}
	return false
}

// keepReply names, on what a compaction keeps, the reply a read draws next: past a /compact, which a read draws as the
// person's message, a new one; otherwise the one the compaction cut through, which the turn goes on with.
func keepReply(compacted []parallelworks.ChatMessage, cut string, manual bool) {
	if len(compacted) == 0 {
		return
	}
	tail := &compacted[len(compacted)-1]
	if !manual {
		if isCompactSummaryMessage(*tail) {
			setMessageProperty(tail, replyIdProperty, cut)
		}
		return
	}
	kept, carried := messageReplyId(*tail), newMessageId()
	for i := range compacted {
		if kept != "" && messageReplyId(compacted[i]) == kept {
			setMessageProperty(&compacted[i], replyIdProperty, carried)
		}
	}
}
