package piko

import (
	"slices"
	"time"

	"github.com/parallelworks/piko/serverapi"
)

// streamedReply is the main conversation's reply as far as its numbered chunks carry it, with the assistant
// messages the conversation held when it began: once it holds more, the history has the whole reply.
type streamedReply struct {
	replies       int64
	replyId       string
	thinkingSince time.Time
	// Only ever appended to, never truncated: a detail's copy shares their arrays outside the lock.
	thinking []byte
	text     []byte
	// calls are the reply's calls that started or ended before it was saved.
	calls []serverapi.HistoryItem
}

// emitReplyChunk numbers a chunk of a reply's thinking or text, the main conversation's reply or the one a subagent
// gives a turn the user prompted on it, and adds it to that streamed reply in one step, so a detail reads the reply
// exactly as far as the cursor it gives.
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
	reply.replyId = ev.ReplyId
	if ev.Type == "reasoning" {
		if reply.thinkingSince.IsZero() {
			// The clients time a thought from its request's start, before its first chunk; a subagent's reply has no step clock.
			reply.thinkingSince = time.Now()
			if ev.Id == "" && !ls.stepStartedAt.IsZero() {
				reply.thinkingSince = ls.stepStartedAt
			}
		}
		reply.thinking = append(reply.thinking, ev.Content...)
	} else {
		reply.text = append(reply.text, ev.Content...)
	}
	if ev.Id != "" {
		ls.childReplies[ev.Id] = reply
	} else {
		ls.reply = reply
	}
	ls.emitEventLocked(ev, true)
}

// emitReplyCall records a call event sent before its reply was saved, so a detail read meanwhile shows it.
func (ls *liveSession) emitReplyCall(ev serverapi.StreamEvent, replies int64) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	reply := ls.reply
	if reply.replies != replies {
		reply = streamedReply{replies: replies}
	}
	item := serverapi.HistoryItem{Kind: "tool_call", ToolName: ev.Name, ToolArgs: ev.Args, CallId: ev.CallId, StartLine: ev.StartLine, ReplyId: ev.ReplyId}
	if ev.Type == "tool_end" {
		item = serverapi.HistoryItem{Kind: "tool_result", Text: ev.Result, CallId: ev.CallId, ReplyId: ev.ReplyId}
	}
	reply.calls = append(slices.Clip(reply.calls), item)
	ls.reply = reply
	ls.emitEventLocked(ev, true)
}

// endsStreamedReply reports an event after which its conversation streams no reply: a retract takes the reply
// back, a steered note is handed over only between requests, and a turn's start or end leaves none in flight.
func endsStreamedReply(eventType string) bool {
	switch eventType {
	case "retract", "done", "error", serverapi.EventUserMessage, serverapi.EventUserNote, "subagent_user_note", serverapi.EventTurnStart, serverapi.EventCleared:
		return true
	}
	return false
}

// startsStep reports an event after which the main conversation's next model request begins: a turn's opening, a
// call's end, or a steered note, which is handed over between requests.
func startsStep(eventType string) bool {
	switch eventType {
	case "tool_end", serverapi.EventUserMessage, serverapi.EventUserNote, serverapi.EventTurnStart:
		return true
	}
	return false
}

// withStreamedReply ends history with the reply still streaming, its thinking timed up to now then its text and
// calls, unless the history, holding replies, has it. Each of its items names turnId, the turn streaming it, so a reader
// tells it from what the history records: the feed past the read goes on with it alone.
func (r streamedReply) withStreamedReply(history []serverapi.HistoryItem, replies int64, now time.Time, turnId string) []serverapi.HistoryItem {
	if r.replies != replies {
		return history
	}
	if len(r.thinking) > 0 {
		history = append(history, serverapi.HistoryItem{Kind: "thinking", Text: string(r.thinking), DurationMs: now.Sub(r.thinkingSince).Milliseconds(), ReplyId: r.replyId, TurnId: turnId})
	}
	if len(r.text) > 0 {
		history = append(history, serverapi.HistoryItem{Kind: "assistant", Text: string(r.text), ReplyId: r.replyId, TurnId: turnId})
	}
	for _, call := range r.calls {
		call.TurnId = turnId
		history = append(history, call)
	}
	return history
}
