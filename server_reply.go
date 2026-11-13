package code

import "github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"

// streamedReply is the main conversation's reply as far as its numbered chunks carry it, with the assistant
// messages the conversation held when it began: once it holds more, the history has the whole reply.
type streamedReply struct {
	replies int64
	// Only ever appended to, never truncated: a detail's copy shares its array outside the lock.
	text []byte
}

// emitReplyChunk numbers a chunk of a reply, the main conversation's or the one a subagent gives a turn the user
// prompted on it, and adds it to that streamed reply in one step, so a detail reads the reply exactly as far as
// the cursor it gives.
func (ls *liveSession) emitReplyChunk(ev serverapi.StreamEvent, replies int64) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	reply := ls.reply
	if ev.Id != "" {
		reply = ls.childReplies[ev.Id]
	}
	if reply.replies != replies {
		reply = streamedReply{replies: replies}
	}
	reply.text = append(reply.text, ev.Content...)
	if ev.Id != "" {
		ls.childReplies[ev.Id] = reply
	} else {
		ls.reply = reply
	}
	ls.emitEventLocked(ev, true)
}

// endsStreamedReply reports an event after which its conversation streams no reply: a retract takes the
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
