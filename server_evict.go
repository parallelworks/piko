package code

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// claimIdle closes a hosted session that nothing is using: nothing running,
// nobody waiting on an approval, nobody watching, and quiet for long enough.
// The verdict and the close land under one hold of the session lock, so a
// message arriving in between refreshes lastActive and keeps the session
// instead of starting a turn on one the sweep has already unloaded. The agent
// is asked first, before the session lock, because a detached subagent keeps
// working after the turn that spawned it ended; the caller holds the registry
// lock across all of it, which is why the probe stays cheap.
func (ls *liveSession) claimIdle(now time.Time) bool {
	if ls.schedules != nil && ls.schedules.active() {
		return false
	}
	if ls.agent.busy() {
		return false
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if now.Sub(ls.lastActive) < sessionIdleTimeout {
		return false
	}
	return ls.claimEvictableLocked()
}

// claimEvictable is claimIdle without the quiet window, for the abandoned-
// approval path: the denial that made the session evictable just refreshed
// lastActive itself.
func (ls *liveSession) claimEvictable() bool {
	if ls.schedules != nil && ls.schedules.active() {
		return false
	}
	if ls.agent.busy() {
		return false
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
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
	for id, prev := range s.unloaded {
		if now.Sub(prev.at) > unloadedRecordTTL {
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
	if len(candidates) == 0 {
		return
	}

	// Each eviction waits on that session's hooks (up to 5s) and MCP
	// subprocesses, as in shutdownAll; serialized, one sweep of a machine with a
	// handful of idle sessions outlasts the interval between sweeps.
	var wg sync.WaitGroup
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

// evictIfIdle unloads one session if nothing is using it. It is its own function
// so the per-id create claim can be deferred: it is held across teardown, which
// runs the user's SessionEnd hooks and reaps MCP subprocesses, and any early
// return that skipped a manual release would block that id's adoptions, deletes,
// and sweeps forever.
func (s *appServer) evictIfIdle(ls *liveSession, now time.Time) {
	// Taken before the registry lock so the order matches createSession's: an
	// adoption starting while this session is still closing would otherwise build
	// a second agent over the transcript the first is still writing on its way out.
	release := s.beginCreate(ls.id)
	defer release()

	if s.claimForUnload(ls, func() bool { return ls.claimIdle(now) }) {
		s.unloadIdle(ls)
		return
	}
	// An approval nobody is left to answer would otherwise pin the agent, its
	// MCP subprocesses, and the heartbeating lease for the daemon's life: deny
	// it, let the turn unwind, then evict as usual — the transcript survives
	// and the next message or watcher re-adopts.
	if !ls.abandonedApprovals(now) {
		return
	}
	ls.denyForEviction()
	// The claim cannot succeed while the writers are unwinding, so a wait that
	// times out gives the eviction up to the next sweep instead of retrying a
	// claim that provably fails.
	if !ls.agent.WaitTurnsSettled(abandonedSettleWait) {
		return
	}
	// The agent frees its turn slot before the pump clears the session's own
	// turn flag, so the claim is retried across that gap rather than sampled
	// once and lost until lastActive quiets down again. The deadline starts
	// after the settle wait: measured before it, the wait could consume the
	// whole budget and leave the retry exactly one doomed sample.
	deadline := time.Now().Add(abandonedSettleWait)
	for {
		if s.claimForUnload(ls, ls.claimEvictable) {
			s.unloadIdle(ls)
			return
		}
		if !time.Now().Before(deadline) {
			return
		}
		time.Sleep(25 * time.Millisecond)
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
	if header.Name != "" || header.Goal != nil || len(header.Crons) > 0 || !readSessionView(id).empty() {
		return false
	}
	worktrees, err := sessionWorktreesDir()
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
	delete(s.sessions, ls.id)
	s.lists.notify(ls.id)
	return true
}

// abandonedSettleWait bounds how long the sweep waits for a denied turn to
// unwind before giving the eviction up until the next sweep.
const abandonedSettleWait = 5 * time.Second

// unloadedRecordTTL bounds how long an eviction's unload record waits for a
// re-adoption before the sweep drops it.
const unloadedRecordTTL = 24 * time.Hour

func (s *appServer) sweepIdleLoop(ctx context.Context) {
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
			}()
		}
	}
}
