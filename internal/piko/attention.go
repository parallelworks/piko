package piko

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/rs/zerolog"
)

const (
	attentionPath    = "/api/code/attention"
	attentionTimeout = 10 * time.Second

	attentionApproval = "approval"
	attentionQuestion = "question"
	attentionDone     = "done"
	attentionFailed   = "failed"
)

type attentionRequest struct {
	Store   string `json:"store"`
	Session string `json:"session"`
	Kind    string `json:"kind"`
}

// attentionNotifier asks the platform to tell the user's phones that a session needs them.
type attentionNotifier struct {
	server *appServer
	// approvalDelay gives a client a chance to answer an approval before the phone hears of it.
	approvalDelay time.Duration
	// A locked phone or forgotten tab keeps watching, so a watched session's push waits this long for the last to leave.
	approvalGiveUp time.Duration
	turnEndWait    time.Duration
	// A reconnecting client leaves and comes back, so the session must stay unwatched this long before a push.
	watchGrace time.Duration
	send       func(ctx context.Context, client *parallelworks.Client, req attentionRequest)
	waits      sync.WaitGroup
}

func newAttentionNotifier(s *appServer) *attentionNotifier {
	return &attentionNotifier{
		server:         s,
		approvalDelay:  5 * time.Second,
		approvalGiveUp: 30 * time.Minute,
		turnEndWait:    2 * time.Minute,
		watchGrace:     5 * time.Second,
		send:           postAttention,
	}
}

// Older platforms answer 404, and a phone missing one push is no reason to bother anyone.
func postAttention(ctx context.Context, client *parallelworks.Client, req attentionRequest) {
	body, err := json.Marshal(req)
	if err != nil {
		return
	}
	if _, err := client.PostRaw(ctx, attentionPath, body); err != nil {
		zerolog.Ctx(ctx).Debug().Err(err).Str("kind", req.Kind).Msg("Could not ask the platform to notify the user's phones")
	}
}

func attentionKind(req serverapi.ApprovalRequest) string {
	if req.Kind == serverapi.ApprovalKindAsk {
		return attentionQuestion
	}
	return attentionApproval
}

// unwatchedLocked is a channel that closes once no client watches the session, or nil when none does now.
func (ls *liveSession) unwatchedLocked() <-chan struct{} {
	if len(ls.watchers) == 0 {
		return nil
	}
	if ls.unwatched == nil {
		ls.unwatched = make(chan struct{})
	}
	return ls.unwatched
}

// watchersLeftLocked wakes the waits on the last watcher leaving; every change that shrinks ls.watchers calls it.
func (ls *liveSession) watchersLeftLocked() {
	if len(ls.watchers) > 0 {
		return
	}
	if ls.hadWatchers {
		ls.hadWatchers = false
		ls.unwatchedAt = time.Now()
	}
	if ls.unwatched != nil {
		close(ls.unwatched)
		ls.unwatched = nil
	}
}

// rewatchedLocked is a channel that closes once a client watches the session, or nil when one does now.
func (ls *liveSession) rewatchedLocked() <-chan struct{} {
	if len(ls.watchers) > 0 {
		return nil
	}
	if ls.rewatched == nil {
		ls.rewatched = make(chan struct{})
	}
	return ls.rewatched
}

func (ls *liveSession) addWatcherLocked(ch chan serverapi.StreamEvent) {
	ls.watchers[ch] = struct{}{}
	ls.hadWatchers = true
	if ls.rewatched != nil {
		close(ls.rewatched)
		ls.rewatched = nil
	}
}

// graceLeftLocked is how much longer the session must stay unwatched before a push, from when its last watcher left.
func (n *attentionNotifier) graceLeftLocked(ls *liveSession) time.Duration {
	return n.watchGrace - time.Since(ls.unwatchedAt)
}

// settledLocked reports whether no client has watched the session for watchGrace.
func (n *attentionNotifier) settledLocked(ls *liveSession) bool {
	return len(ls.watchers) == 0 && n.graceLeftLocked(ls) <= 0
}

// awaitUnwatched reports whether the session went unwatched for watchGrace before stop, the deadline, the session's end or the daemon's.
func (n *attentionNotifier) awaitUnwatched(ls *liveSession, stop <-chan struct{}, deadline time.Time) bool {
	var sessionDone <-chan struct{}
	if ls.ctx != nil {
		sessionDone = ls.ctx.Done()
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	for {
		ls.mu.Lock()
		settled := n.settledLocked(ls)
		var unwatched, rewatched <-chan struct{}
		var graceUp <-chan time.Time
		if !settled {
			unwatched, rewatched = ls.unwatchedLocked(), ls.rewatchedLocked()
			if rewatched != nil {
				graceUp = time.After(n.graceLeftLocked(ls))
			}
		}
		ls.mu.Unlock()
		if settled {
			return true
		}
		select {
		case <-unwatched:
		case <-rewatched:
		case <-graceUp:
		case <-stop:
			return false
		case <-timer.C:
			return false
		case <-sessionDone:
			return false
		case <-n.server.ctx.Done():
			return false
		}
	}
}

// approvalRequestedLocked arms the push for an approval ls.approvals just took; the caller holds ls.mu.
func (n *attentionNotifier) approvalRequestedLocked(ls *liveSession, pending *pendingApproval) {
	if n == nil {
		return
	}
	giveUp := pending.req.CreatedAt.Add(n.approvalGiveUp)
	n.waits.Add(1)
	time.AfterFunc(n.approvalDelay, func() {
		defer n.waits.Done()
		defer recoverDaemonGoroutine("the attention push")
		for {
			ls.mu.Lock()
			waiting := !pending.answered && !ls.closed && ls.approvals[pending.req.Id] == pending
			settled := n.settledLocked(ls)
			id := ls.id
			ls.mu.Unlock()
			if !waiting {
				return
			}
			if settled {
				n.push(ls, id, attentionKind(pending.req))
				return
			}
			if !n.awaitUnwatched(ls, pending.resolved, giveUp) {
				return
			}
		}
	})
}

// turnEndedLocked pushes for a main turn or goal that ended with no turn but a scheduled run behind it; the caller holds ls.mu.
func (n *attentionNotifier) turnEndedLocked(ls *liveSession, kind string, scheduled bool) {
	if n == nil || kind == "" {
		return
	}
	// A schedule's every run would ring the phone; only one that fails is news.
	if scheduled && kind == attentionDone {
		return
	}
	// The check that ends a goal of the user's still pursued reports it, whether or not another turn follows.
	if kind == attentionDone && ls.agent.GoalStatus().Active && !ls.agent.goalScheduled() {
		return
	}
	if ls.nextTurn == nil {
		ls.nextTurn = make(chan struct{})
	}
	gen, nextTurn := ls.turnGen, ls.nextTurn
	deadline := time.Now().Add(n.turnEndWait)
	n.waits.Go(func() {
		defer recoverDaemonGoroutine("the attention push")
		var id string
		for {
			ls.mu.Lock()
			// An approval still waiting gets its own push, and "done" over it would tell the user nothing is left to do.
			current := ls.turnGen == gen && !ls.closed && !ls.awaitingApprovalLocked()
			settled := n.settledLocked(ls)
			// A message of yours queued behind a quiet turn, a promptless one too, is a newer turn of yours, which reports.
			if current && settled {
				current = !slices.ContainsFunc(ls.queued, func(p turnPrompt) bool { return p.scheduleID == "" })
			}
			// Your direction, or your work in the background, makes the turn that takes it yours, and its end the one to report; a
			// scheduled run's or a monitor's events report nothing. Read under ls.mu, where a turn taking either moves turnGen before
			// it leaves the queue. Direction with no turn running to read it waits on you, so this end reports.
			if current && settled && kind == attentionDone {
				_, current = ls.agent.pendingWorkQuiet()
				current = current && !(ls.turnActive && ls.agent.personsDirectionWaits())
			}
			id = ls.id
			ls.mu.Unlock()
			if !current {
				return
			}
			if settled {
				break
			}
			if !n.awaitUnwatched(ls, nextTurn, deadline) {
				return
			}
		}
		n.push(ls, id, kind)
	})
}

func (ls *liveSession) awaitingApprovalLocked() bool {
	for _, p := range ls.approvals {
		if !p.answered {
			return true
		}
	}
	return false
}

// push runs off the session lock: it reads the agent and the store, then waits on the platform.
func (n *attentionNotifier) push(ls *liveSession, id, kind string) {
	s := n.server
	if ls.agent == nil || !ls.agent.RemoteControl() {
		return
	}
	client := ls.agent.currentClient()
	if client == nil || client.PlatformHost() == "" {
		return
	}
	if readSessionView(id).ArchivedAt != nil {
		return
	}
	req := attentionRequest{Store: s.storeId(), Session: id, Kind: kind}
	ctx, cancel := context.WithTimeout(s.ctx, attentionTimeout)
	defer cancel()
	n.send(ctx, client, req)
}
