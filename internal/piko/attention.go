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

// turnAttention is what a turn's last event calls for: done, failed, or nothing for a turn someone stopped.
func turnAttention(ev AgentStreamEvent) string {
	switch {
	case ev.Type == "done":
		return attentionDone
	case !ev.Interrupted:
		return attentionFailed
	}
	return ""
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

// awaitUnwatched reports whether the session went unwatched for watchGrace before stop or the deadline, and whether the session or
// the daemon ended first.
func (n *attentionNotifier) awaitUnwatched(ls *liveSession, stop <-chan struct{}, deadline time.Time) (settled, over bool) {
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
			return true, false
		}
		select {
		case <-unwatched:
		case <-rewatched:
		case <-graceUp:
		case <-stop:
			return false, false
		case <-timer.C:
			return false, false
		case <-sessionDone:
			return false, true
		case <-n.server.ctx.Done():
			return false, true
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
			if waiting && settled {
				ls.approvalPushedLocked(pending)
			}
			id := ls.id
			ls.mu.Unlock()
			if !waiting {
				return
			}
			if settled {
				n.push(ls, id, attentionKind(pending.req))
				return
			}
			settled, over := n.awaitUnwatched(ls, pending.resolved, giveUp)
			if settled {
				continue
			}
			if !over {
				// Watched past the cap, unless it was answered meanwhile.
				ls.mu.Lock()
				if !pending.answered && ls.approvals[pending.req.Id] == pending {
					ls.approvalPushedLocked(pending)
				}
				ls.mu.Unlock()
			}
			return
		}
	})
}

// approvalPushedLocked lets turn ends push again once pending's own push goes out, or gives up on a watcher who stayed: that
// push, or the watching, takes the place of what ended turns answered, though not of a failure, which pushes on its own. The caller
// holds ls.mu.
func (ls *liveSession) approvalPushedLocked(pending *pendingApproval) {
	pending.notified = true
	ls.reportedInput = ls.answeredInput
}

// readUsersInputLocked counts input of the user's that a turn has read; a failure before it gives way to the end of the turn
// reading it. The caller holds ls.mu.
func (ls *liveSession) readUsersInputLocked() {
	ls.usersInput++
	ls.pushFailed = false
}

// readTaskInputLocked counts input of the user's that the turn they prompted on task has read, which that turn's end answers
// rather than the main session's. The caller holds ls.mu.
func (ls *liveSession) readTaskInputLocked(task string) {
	// Only a turn still in flight settles what it counts.
	if !ls.childTurns[task] {
		return
	}
	if ls.taskInput == nil {
		ls.taskInput = map[string]int64{}
	}
	ls.taskInput[task]++
	ls.readUsersInputLocked()
}

// tookUsersInput counts input read by the turn the user prompted on task, or by the main session's when task is empty.
func (ls *liveSession) tookUsersInput(task string) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if task == "" {
		ls.readUsersInputLocked()
		return
	}
	ls.readTaskInputLocked(task)
}

// mainAnsweredLocked answers everything read but what turns the user prompted on tasks have yet to answer; the caller holds ls.mu.
func (ls *liveSession) mainAnsweredLocked() {
	ls.answeredInput = ls.usersInput
	for _, n := range ls.taskInput {
		ls.answeredInput -= n
	}
}

// taskTurnEndedLocked answers what the turn the user prompted on task read and arms the session's push for it, kind being what its
// end calls for, empty for a turn someone stopped; the caller holds ls.mu.
func (ls *liveSession) taskTurnEndedLocked(task, kind string) {
	ls.answeredInput += ls.taskInput[task]
	delete(ls.taskInput, task)
	switch {
	case kind == "":
		ls.reportedLocked()
	case ls.server != nil:
		ls.server.attention.armLocked(ls, kind)
	}
}

// mainTurnEndedLocked counts what the main turn that just ended answered and arms the session's push for it, before the next turn
// starts; the caller holds ls.mu.
func (ls *liveSession) mainTurnEndedLocked() {
	// Direction the turn ends without reading waits on the user, as if it had read it. This end answers it, so a failure that waited
	// for this end still pushes.
	ls.leftDirection = nil
	for _, n := range ls.agent.pendingUserNotes() {
		ls.leftDirection = append(ls.leftDirection, n.id)
	}
	if len(ls.leftDirection) > 0 {
		failed := ls.pushFailed
		ls.readUsersInputLocked()
		ls.pushFailed = failed
	}
	switch {
	case ls.agent.handedOffWait.Load() != nil:
		// The turn goes on in the next daemon, or in a turn resuming it here, which answers what it read.
	case ls.turnOutcome == "":
		ls.turnStoppedLocked()
	default:
		ls.mainAnsweredLocked()
		if ls.server != nil {
			ls.server.attention.armLocked(ls, ls.turnOutcome)
		}
	}
}

// turnStoppedLocked counts everything read so far as reported: whoever stopped the turn, or cleared the conversation, has the
// session in front of them.
func (ls *liveSession) turnStoppedLocked() {
	ls.mainAnsweredLocked()
	ls.reportedLocked()
}

// reportedLocked counts what ended turns answered as reported; the caller holds ls.mu.
func (ls *liveSession) reportedLocked() {
	ls.reportedInput, ls.pushFailed = ls.answeredInput, false
}

// directionToRunningTurn reports whether direction a take-back names went to the main turn still running, not to one that ended
// without reading it.
func (ls *liveSession) directionToRunningTurn() func(id string) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	running, left := ls.turnRunningLocked(), slices.Clone(ls.leftDirection)
	return func(id string) bool { return running && !slices.Contains(left, id) }
}

// taskTurnEnd is what a turn the user prompted on a task leaves as it ends for the window that prompted it, which clears it on its
// own: the direction the turn never read, which the window takes back, and the stop the window relays for the turn's end.
type taskTurnEnd struct {
	unread []string
	relay  bool
}

// taskTurnEnding records what the turn the user prompted on task leaves as it ends, before the window that prompted it hears of
// the end, so its clearing up counts as no act of the person's even while another run of the task goes on. A window relays the
// stop of a turn someone stopped as they stop it, so such a turn leaves none to come.
func (ls *liveSession) taskTurnEnding(task string, child *Agent, status serverapi.SubagentStatus) {
	end := taskTurnEnd{relay: status != serverapi.SubagentStopped}
	for _, n := range child.pendingUserNotes() {
		end.unread = append(end.unread, n.id)
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.taskTurnEnds == nil {
		ls.taskTurnEnds = map[string]taskTurnEnd{}
	}
	ls.taskTurnEnds[task] = end
}

// directionToRunningTask reports whether direction a take-back names went to a run of task still going, not to the turn the user
// prompted on it that ended without reading it.
func (ls *liveSession) directionToRunningTask(task string) func(id string) bool {
	running := ls.agent.taskRunning(task)
	ls.mu.Lock()
	unread := slices.Clone(ls.taskTurnEnds[task].unread)
	ls.mu.Unlock()
	return func(id string) bool { return running && !slices.Contains(unread, id) }
}

// stopRelayed reports, once, the stop of task that the window relays as the turn it prompted there ends.
func (ls *liveSession) stopRelayed(task string) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	end, ok := ls.taskTurnEnds[task]
	if !ok || !end.relay {
		return false
	}
	end.relay = false
	ls.taskTurnEnds[task] = end
	return true
}

// promptBlockedLocked takes back the count of a prompt of the user's that a hook blocked before the model read it, from the turn
// they prompted on task or the main session's when task is empty, and restores the failure that count took the place of; the
// caller holds ls.mu.
func (ls *liveSession) promptBlockedLocked(task string, failedBefore bool) {
	if task != "" {
		// A clear since has already answered and reported it.
		if ls.taskInput[task] == 0 {
			return
		}
		ls.taskInput[task]--
	} else if ls.usersInput <= ls.answeredInput {
		return
	}
	ls.usersInput--
	ls.pushFailed = ls.pushFailed || failedBefore
}

// usersActed counts what ended turns answered as reported for a person who answered an approval, stopped or cleared tasks, took back
// direction or a queued message, or paused or cleared a goal: they have the session in front of them, and what held its push back
// may go with no end left to report it.
func (ls *liveSession) usersActed() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.reportedLocked()
}

// armLocked arms the session's push for the end of a main turn, a goal, or a turn the user prompted on a task. Every end arms the
// same one, which decides once nobody watches; the caller holds ls.mu.
func (n *attentionNotifier) armLocked(ls *liveSession, kind string) {
	if n == nil {
		return
	}
	if kind == attentionFailed {
		ls.pushFailed = true
	}
	ls.pushDeadline = time.Now().Add(n.turnEndWait)
	if ls.pushArmed {
		return
	}
	ls.pushArmed = true
	n.waits.Go(func() {
		defer recoverDaemonGoroutine("the attention push")
		if id, kind := n.awaitTurnEndPush(ls); kind != "" {
			n.push(ls, id, kind)
		}
	})
}

// awaitTurnEndPush waits for the session to go unwatched and reports the push then due. It gives up once the latest end that armed
// it has waited turnEndWait, someone having watched all along.
func (n *attentionNotifier) awaitTurnEndPush(ls *liveSession) (id, kind string) {
	over := false
	for {
		ls.mu.Lock()
		settled, deadline := n.settledLocked(ls), ls.pushDeadline
		over = over || ls.closed
		if over || settled || !time.Now().Before(deadline) {
			ls.pushArmed = false
			switch {
			case over:
			case settled:
				kind = ls.pushDueLocked()
			default:
				ls.reportedLocked()
			}
			id = ls.id
			ls.mu.Unlock()
			return id, kind
		}
		ls.mu.Unlock()
		_, over = n.awaitUnwatched(ls, nil, deadline)
	}
}

// pushDueLocked is the push the session's ends call for once nobody watches, if any, and marks what it reports; the caller holds
// ls.mu.
func (ls *liveSession) pushDueLocked() string {
	// A turn still answering the user's input, or a message of theirs queued for one, reports at its own end, and a failure waits for
	// that end unless input read since takes its place. An approval's own push still to come goes in a done's place, not a failure's.
	if ls.usersInput > ls.answeredInput || slices.ContainsFunc(ls.queued, turnPrompt.readsUsersInput) {
		return ""
	}
	kind := attentionFailed
	if !ls.pushFailed {
		if ls.approvalPushDueLocked() || ls.answeredInput <= ls.reportedInput || ls.usersWorkWaitsLocked() {
			return ""
		}
		kind = attentionDone
	}
	ls.reportedLocked()
	return kind
}

// usersWorkWaitsLocked reports what of the user's a later end reports: their own work still unread, direction the running turn has
// yet to read, or a goal of theirs still pursued.
func (ls *liveSession) usersWorkWaitsLocked() bool {
	return ls.agent.pendingUsersWork() || ls.turnActive && ls.agent.personsDirectionWaits() || ls.agent.usersGoalPursued()
}

// approvalPushDueLocked reports an approval whose own push is still to come.
func (ls *liveSession) approvalPushDueLocked() bool {
	for _, p := range ls.approvals {
		if !p.answered && !p.notified {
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
