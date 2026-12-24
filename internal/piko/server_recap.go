package piko

import (
	"context"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/serverapi"
)

// recap writes the recap a window asked for while its user is away; the request's context is its lifetime, so the window closing or turning recaps off stops it.
func (ls *liveSession) recap(ctx context.Context) {
	conversation := ls.agent.snapshotMessages()
	// A web page can't read this machine's settings, so the daemon holds every window to the recap setting.
	if !config.Load(ls.agent.workspace).RecapEnabled() {
		return
	}
	// Work that will start a turn on its own is about to outdate the recap.
	if !recapDue(conversation) || ls.agent.pendingBackgroundAgents() > 0 || ls.agent.GoalStatus().Active ||
		ls.schedules != nil && ls.schedules.active() {
		return
	}
	ls.mu.Lock()
	if ls.closed || ls.turnActive || ls.forking || ls.recapCancel != nil || ls.recapFailures >= recapMaxFailures {
		ls.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ls.recapGen++
	gen := ls.recapGen
	ls.recapCancel = cancel
	// The session lock guards this id; /clear swaps the agent's own copy unlocked.
	id := ls.id
	ls.mu.Unlock()

	text, err := ls.agent.generateRecap(ctx, conversation)
	ls.mu.Lock()
	// A recap stopped, by its window or by work that changes the conversation, is neither kept nor a failure; a stop cancels under this lock.
	stopped := ctx.Err() != nil
	if ls.recapGen == gen {
		ls.recapCancel = nil
		if err != nil && !stopped {
			ls.recapFailures++
		}
	}
	// Under the lock, so a turn starting now can't put its prompt ahead of the recap, in the conversation or on the feed.
	if err == nil && !stopped && text != "" {
		if replyId, ok := ls.agent.recordRecap(text, id, len(conversation)); ok {
			ls.emitEventLocked(serverapi.StreamEvent{Type: serverapi.EventRecap, Content: text, ReplyId: replyId}, true)
		}
	}
	ls.mu.Unlock()
}

// stopRecapLocked drops the recap being written, as what it read is about to change.
func (ls *liveSession) stopRecapLocked() {
	ls.recapGen++
	if ls.recapCancel != nil {
		ls.recapCancel()
		ls.recapCancel = nil
	}
}
