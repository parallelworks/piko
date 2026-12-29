package piko

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/internal/process"
	"github.com/parallelworks/piko/internal/statedirs"
)

// claimIdle closes a hosted session that nothing is using: nothing running,
// nobody waiting on an approval, nobody watching, and quiet for long enough.
// The verdict and the close land under one hold of the session lock, so a
// message arriving in between refreshes lastActive and keeps the session
// instead of starting a turn on one the sweep has already unloaded. The agent
// is asked first, before the session lock, because a detached subagent keeps
// working after the turn that spawned it ended, and so does a background
// command, which keeps the session for commandIdleTimeout; the caller holds the
// registry lock across all of it, which is why the probe stays cheap.
func (ls *liveSession) claimIdle(now time.Time) bool {
	if ls.schedules != nil && ls.schedules.active() {
		return false
	}
	// Asked before busy, which counts a command's result from the moment the command settles.
	timeout := sessionIdleTimeout
	if ls.agent.shellTasks.unsettled() {
		timeout = commandIdleTimeout
	}
	if ls.agent.busy() {
		return false
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if now.Sub(ls.lastActive) < timeout {
		return false
	}
	return ls.claimEvictableLocked()
}

func (ls *liveSession) claimEvictableLocked() bool {
	if ls.closed || ls.turnActive || ls.goalPending || len(ls.watchers) > 0 || len(ls.queued) > 0 {
		return false
	}
	for _, p := range ls.approvals {
		if !p.answered {
			return false
		}
	}
	ls.closed = true
	return true
}

// sweepIdle releases sessions nobody is using, so a client that opens many of
// them doesn't pin an agent, its MCP subprocesses, and a heartbeating lease for
// each one until the daemon exits. Eviction is not destructive: the transcript
// stays on disk and the next message or watcher re-adopts the session.
func (s *appServer) sweepIdle(now time.Time) {
	s.mu.Lock()
	// Unload records for sessions never re-adopted would otherwise accumulate
	// for the daemon's life; past this age the header idle eviction saved (or
	// plain staleness, for a panic drop) is the better record anyway.
	var handoffs []string
	for id, prev := range s.unloaded {
		if prev.hasTaskHandoff() {
			handoffs = append(handoffs, id)
		} else if now.Sub(prev.at) > unloadedRecordTTL {
			delete(s.unloaded, id)
		}
	}
	candidates := make([]*liveSession, 0, len(s.sessions))
	for _, ls := range s.sessions {
		// A cheap quiet check up front, so the common all-active sweep spawns no
		// goroutines and takes no create claims; claimIdle re-verifies under the
		// session lock before anything is torn down.
		ls.mu.Lock()
		quiet := now.Sub(ls.lastActive) >= sessionIdleTimeout
		ls.mu.Unlock()
		if quiet {
			candidates = append(candidates, ls)
		}
	}
	s.mu.Unlock()
	if len(candidates) == 0 && len(handoffs) == 0 {
		return
	}

	// Each eviction waits on that session's hooks (up to 5s) and MCP
	// subprocesses, as in shutdownAll; serialized, one sweep of a machine with a
	// handful of idle sessions outlasts the interval between sweeps.
	var wg sync.WaitGroup
	for _, id := range handoffs {
		wg.Go(func() {
			defer recoverDaemonGoroutine("task handoff adoption")
			s.retryTaskAdoption(id, now)
		})
	}
	for _, ls := range candidates {
		wg.Go(func() {
			// Teardown runs the user's SessionEnd hooks; unguarded, a panic there
			// would end every session on the machine, not just this one.
			defer ls.guardSession("the idle sweep")
			s.evictIfIdle(ls, now)
		})
	}
	wg.Wait()
}

// A sender stops heartbeating while it commits, so a stale heartbeat alone doesn't rule out a later commit.
func taskHandoffSenderGone(id, senderToken string) bool {
	path, err := leaseFilePath(id)
	if err != nil {
		return false
	}
	lease, err := readLeaseFile(path)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	return lease.Token != senderToken || lease.local() && !process.Alive(lease.Pid)
}

// The sender can no longer resume a committed wait if its /adopt request failed.
func (s *appServer) retryTaskAdoption(id string, now time.Time) {
	prev, ok := s.peekUnload(id)
	if !ok || !prev.hasTaskHandoff() {
		return
	}
	// Check the lease before the header: the sender commits before releasing it.
	expired := now.Sub(prev.at) > leaseStaleAfter && taskHandoffSenderGone(id, prev.taskLeaseToken)
	header, err := lastSessionHeader(id)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	if header != nil && header.TaskHandoff == prev.taskHandoff && !header.UpdatedAt.After(prev.at) {
		if current, ok := s.peekUnload(id); ok && current.taskHandoff == prev.taskHandoff {
			_, _ = s.ensureLive(id, "", false)
		}
		return
	}
	if expired {
		s.forgetTaskHandoff(id, prev.taskHandoff)
	}
}

// evictIfIdle unloads one session if nothing is using it. It is its own function
// so the per-id create claim can be deferred: it is held across teardown, which
// runs the user's SessionEnd hooks and reaps MCP subprocesses, and any early
// return that skipped a manual release would block that id's adoptions, deletes,
// and sweeps forever.
//
// A session waiting on a question or permission prompt is never evicted, however
// long nobody watches it: the web or a resumed piko can still answer it, and
// denying it would stop the turn in the user's name.
func (s *appServer) evictIfIdle(ls *liveSession, now time.Time) {
	// Taken before the registry lock so the order matches createSession's: an
	// adoption starting while this session is still closing would otherwise build
	// a second agent over the transcript the first is still writing on its way out.
	release := s.beginCreate(ls.id)
	defer release()

	if s.claimForUnload(ls, func() bool { return ls.claimIdle(now) }) {
		s.unloadIdle(ls)
	}
}

// unloadIdle tears down an evicted session, then deletes it if nobody ever
// used it: the header is written at creation so the caller's id survives
// eviction, and a window closed before its first message would otherwise
// leave an "(empty session)" in every list for good.
func (s *appServer) unloadIdle(ls *liveSession) {
	id := ls.currentId()
	ls.teardown(reasonIdle)
	if !untouchedSession(id) {
		return
	}
	s.forgetUnload(id)
	if err := deleteSession(id); err != nil {
		return
	}
	s.closePending(id)
	s.lists.notify(id)
}

// untouchedSession reports whether a session holds nothing anyone put there:
// no message, name, goal, schedule or pin, and no worktree made for it.
func untouchedSession(id string) bool {
	header, _, _, hasContent, err := loadSessionEntries(id)
	if err != nil || header == nil || hasContent {
		return false
	}
	if header.Name != "" || header.Goal != nil || len(header.Crons) > 0 || header.Worktree != nil || !readSessionView(id).empty() {
		return false
	}
	worktrees, err := statedirs.SessionWorktrees()
	return err == nil && !strings.HasPrefix(header.Workspace, worktrees+string(filepath.Separator))
}

// claimForUnload deregisters ls when claim reports it evictable, under one
// hold of the registry lock — so a session that took a message or a watcher in
// the meantime is not torn down out from under it, and no caller can still be
// handed a session the sweep has decided to unload. The unlock is deferred so
// a panic inside claim unwinds into the sweep's guard instead of wedging the
// registry.
func (s *appServer) claimForUnload(ls *liveSession, claim func() bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, ok := s.sessions[ls.id]; !ok || current != ls {
		return false
	}
	if !claim() {
		return false
	}
	s.noteSeqFloorLocked(ls)
	s.unregisterLocked(ls)
	s.lists.notify(ls.id)
	return true
}

// unloadedRecordTTL bounds how long an eviction's unload record waits for a
// re-adoption before the sweep drops it.
const unloadedRecordTTL = 24 * time.Hour

func (s *appServer) sweepIdleLoop(ctx context.Context) {
	func() {
		defer recoverDaemonGoroutine("loading sessions with background commands")
		s.loadSessionsWithCommands(ctx)
	}()
	ticker := time.NewTicker(idleSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			func() {
				defer recoverDaemonGoroutine("idle sweep")
				s.sweepIdle(now)
				s.loadForEndedCommands(ctx)
			}()
		}
	}
}
