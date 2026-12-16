package piko

import (
	"slices"

	"github.com/parallelworks/piko/internal/chrome"
	"github.com/parallelworks/piko/serverapi"
)

const (
	archiveDeferredNotice    = "This session will be archived when this turn ends. Sending a message or stopping the turn cancels the archive."
	archiveCanceledByMessage = "Archive canceled: a message came in before the turn ended."
	archiveCanceledByStop    = "Archive canceled: the turn was stopped."
	archiveCanceledByError   = "Archive canceled: the turn ended with an error."
	archiveCanceledByGoal    = "Archive canceled: a goal was started before the turn ended."
)

// archive marks the session archived and shuts it down: nothing runs in it,
// its schedules included, until opening it restores it.
func (s *appServer) archive(id string, origin archiveOrigin) error {
	// Held across the drop, as delete does: a restore adopting the session meanwhile
	// would build a second agent over a transcript the dropped one still writes to.
	release := s.beginCreate(id)
	defer release()
	// Archiving promises the work stopped, which only the holder can do.
	if err := requireNotLiveElsewhere(id); err != nil {
		return err
	}
	pending, _ := s.peekUnload(id)
	if err := archiveSessionView(id, origin); err != nil {
		return err
	}
	s.forgetTaskHandoff(id, pending.taskHandoff)
	// A window open on the session redials its closed feed, which then opens with the archive.
	s.closePending(id)
	// An archived session is shut down, not just hidden, so nothing keeps running where nobody sees it.
	s.dropHoldingClaim(id, reasonArchive)
	s.lists.notify(id)
	_ = s.browser.client.End(id, chrome.EndLeave)
	return nil
}

// deferArchive has the running turn's end archive the session, reporting false
// when no turn is running to wait for.
func (ls *liveSession) deferArchive(origin archiveOrigin) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.archiving {
		return true
	}
	if ls.closed || !ls.turnActive {
		return false
	}
	ls.archiveAfterTurn = origin
	// Under the lock, so a cancel or the turn's end can't be told before it. The
	// agent's own call shows in the transcript as the tool call it is.
	if origin != archiveAgent {
		ls.emitEventLocked(serverapi.StreamEvent{Type: "notice", Content: archiveDeferredNotice}, true)
	}
	return true
}

func (ls *liveSession) cancelArchive(why string) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.cancelArchiveLocked(why)
}

// archiveBlockedLocked says why a turn's end must not carry out the archive it waited for, or "" when it may.
func (ls *liveSession) archiveBlockedLocked() string {
	switch {
	case ls.lastError != "":
		// The archive was to follow finished work, and would hide the error from whoever reads the session.
		return archiveCanceledByError
	case slices.ContainsFunc(ls.queued, func(p turnPrompt) bool { return p.scheduleID == "" }):
		// A message sent before the archive was asked for waits for a turn the archive would never start.
		return archiveCanceledByMessage
	case len(ls.childTurns) > 0:
		// A subagent prompted before the archive was asked for is still answering, and the archive would stop it.
		return archiveCanceledByMessage
	}
	return ""
}

func (ls *liveSession) cancelArchiveLocked(why string) {
	if ls.archiveAfterTurn == 0 {
		return
	}
	ls.archiveAfterTurn = 0
	ls.emitEventLocked(serverapi.StreamEvent{Type: "notice", Content: why}, true)
}

func (ls *liveSession) archiveAtTurnEnd(id string, origin archiveOrigin) {
	defer ls.guardSession("the archive at the turn's end")
	err := ls.server.archive(id, origin)
	if err == nil {
		return
	}
	ls.resumeAfterFailedArchive()
	ls.emit(serverapi.StreamEvent{Type: "warning", Content: "could not archive the session: " + err.Error()})
}

// resumeAfterFailedArchive frees the turn slot the archive held, as finishTurn
// would have. The unlock is deferred so a panic in startTurnLocked leaves the
// lock to guardSession's report.
func (ls *liveSession) resumeAfterFailedArchive() {
	ls.lockSettled()
	defer ls.mu.Unlock()
	ls.archiving = false
	ls.nextTurnLocked()
}
