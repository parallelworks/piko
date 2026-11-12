package code

import "github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"

// streamedReply is the main conversation's reply as far as its numbered chunks carry it, with the assistant
// messages the conversation held when it began: once it holds more, the history has the whole reply.
type streamedReply struct {
	replies int64
	// Only ever appended to, never truncated: a detail's copy shares its array outside the lock.
	text []byte
}

// emitReplyChunk numbers a chunk of the main conversation's reply and adds it to the streamed reply in one step,
// so a detail reads the reply exactly as far as the cursor it gives.
func (ls *liveSession) emitReplyChunk(ev serverapi.StreamEvent, replies int64) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.reply.replies != replies {
		ls.reply = streamedReply{replies: replies}
	}
	ls.reply.text = append(ls.reply.text, ev.Content...)
	ls.emitEventLocked(ev, true)
}

// endsStreamedReply reports a main-conversation event after which no reply is streaming: a retract takes the
// text back, and a turn's start or end leaves none in flight.
func endsStreamedReply(eventType string) bool {
	switch eventType {
	case "retract", "done", "error", serverapi.EventUserMessage, serverapi.EventTurnStart, serverapi.EventCleared:
		return true
	}
	return false
}

// withStreamedReply ends history with the reply still streaming, unless the history, holding replies, has it.
func (r streamedReply) withStreamedReply(history []serverapi.HistoryItem, replies int64) []serverapi.HistoryItem {
	if len(r.text) == 0 || r.replies != replies {
		return history
	}
	return append(history, serverapi.HistoryItem{Kind: "assistant", Text: string(r.text)})
}
