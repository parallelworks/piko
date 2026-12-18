package piko

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/parallelworks/piko/serverapi"
)

// goalCheckDebounce lets a finished turn settle — its last events, a hook, an
// approval resolving — before the checker looks at the session.
const goalCheckDebounce = 300 * time.Millisecond

// goalCheckStallTimeout bounds how long an evaluation may go with the model
// sending nothing. A gateway that never answers would otherwise hold the loop
// with the session idle and nothing left to start its next turn.
const goalCheckStallTimeout = 3 * time.Minute

// goalCheckAttempts is how many stalled or transiently failed evaluations a
// check makes before it fails like any other broken check.
const goalCheckAttempts = 3

var errGoalCheckStalled = fmt.Errorf("no answer from the model for %s", goalCheckStallTimeout)

// goalCheckinAfter is how long the check waits on background work before a turn
// checks on it. Each check-in in the same wait doubles it, up to four times as long.
const goalCheckinAfter = 30 * time.Minute

// goalCheckinLimit is how many check-ins a wait starts before the user next sends
// a message, so a session nobody is watching does not spend a turn every two hours.
const goalCheckinLimit = 3

// goalWait is a check waiting on background work. A check there could only find
// the goal unmet and start a turn with nothing to do but end on the same wait.
type goalWait struct {
	began time.Time // zero while the check is not waiting
	// last is the wait's start, its latest check-in, or the end of the user's latest
	// turn, which the next one is due from. Zero restarts it at the next poll.
	last       time.Time
	checkins   int
	unanswered int // check-ins since the user last sent a message
}

func (w goalWait) checkinDue(now time.Time) bool {
	return w.unanswered < goalCheckinLimit && now.Sub(w.last) >= goalCheckinAfter<<min(w.checkins, 2)
}

func (ls *liveSession) armGoalCheck() {
	ls.resetGoalOutage()
	if !ls.agent.GoalStatus().Active {
		// A goal the turn paused must not stay listed as working behind a check waiting out a usage limit.
		ls.abandonGoalCheck()
		return
	}
	ls.scheduleGoalCheck()
}

// scheduleGoalCheck (re)arms the checker. The generation bump strands any check
// in flight, so a cleared, replaced, or paused goal cannot have the check it
// armed start a turn for it.
func (ls *liveSession) scheduleGoalCheck() {
	ls.mu.Lock()
	if ls.closed {
		ls.mu.Unlock()
		return
	}
	ls.goalGen++
	gen := ls.goalGen
	if !ls.goalPending {
		ls.goalPending = true
		ls.notifyList()
	}
	ls.mu.Unlock()
	time.AfterFunc(goalCheckDebounce, func() { ls.runGoalCheck(gen) })
}

// abandonGoalCheck strands a check in flight without arming another.
func (ls *liveSession) abandonGoalCheck() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.goalGen++
	ls.goalWait = goalWait{}
	if ls.goalPending {
		ls.goalPending = false
		ls.notifyList()
	}
}

// endGoalCheck records that this check ended the loop, unless a newer one owns it.
func (ls *liveSession) endGoalCheck(gen int64) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if gen == ls.goalGen && ls.goalPending {
		ls.goalPending = false
		ls.notifyList()
	}
}

// goalEnded arms the session's push for a goal loop the check ended.
func (ls *liveSession) goalEnded(kind string) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.closed || ls.archiving || ls.server == nil {
		return
	}
	// The failed turn the check followed has already reported the failure.
	if kind == attentionFailed && ls.turnOutcome == attentionFailed {
		return
	}
	ls.server.attention.armLocked(ls, kind)
}

// runGoalCheck evaluates outside the session lock, the check being a model call;
// a session that turned busy in the meantime re-arms rather than racing the turn
// it would have to queue behind.
func (ls *liveSession) runGoalCheck(gen int64) {
	defer ls.guardSession("the goal check")
	// Active as well as armed: nothing has judged the goal yet, so a check on one
	// already stopped has nothing to report.
	if !ls.goalCheckArmed(gen) || !ls.agent.GoalStatus().Active {
		ls.endGoalCheck(gen)
		return
	}
	if ls.goalBusy() {
		ls.scheduleGoalCheck()
		return
	}
	if ls.waitOnBackgroundWork(gen) {
		return
	}
	// Marked as checking for the whole step, not just the model call: the verdict
	// stops the goal before the step is recorded, so a session that reported itself
	// idle in between would hand a /clear a conversation still being written to.
	ls.agent.setGoalChecking(true)
	ls.maybeEmitState()
	defer func() {
		ls.agent.setGoalChecking(false)
		ls.maybeEmitState()
	}()
	verdict, err := ls.evaluateGoal(gen)
	if wait, ok := providerRetryAfter(err); ok && waitsOutUsageLimit(wait, &streamRetryState{}) && ls.goalCheckArmed(gen) {
		// Released rather than slept on, so the session takes messages while it waits.
		resumeAt := time.Now().Add(wait)
		ls.emitGoal(serverapi.GoalProgress{ResumeAt: &resumeAt})
		go ls.resumeGoalCheckAt(gen, resumeAt, waitForUsageLimit)
		return
	}
	if err != nil && outageFailure(err) && ls.goalCheckArmed(gen) {
		if resumeAt, waits := ls.nextGoalOutageTry(); waits {
			ls.emitGoal(serverapi.GoalProgress{Err: err.Error(), ResumeAt: &resumeAt})
			go ls.resumeGoalCheckAt(gen, resumeAt, waitForOutage)
			return
		}
	}
	ls.resetGoalOutage()
	if err != nil {
		// A failed check leaves the goal set and simply stops continuing, so a
		// broken evaluator can never spin the session. The next turn's end arms
		// a fresh check. A stranded one stops quietly: whatever stranded it owns
		// the loop now, and a warning would land in the middle of its work.
		progress := serverapi.GoalProgress{Outcome: serverapi.GoalOutcomeStopped}
		if ls.goalCheckArmed(gen) {
			progress.Err = err.Error()
		}
		ls.endGoalCheck(gen)
		ls.emitGoal(progress)
		if progress.Err != "" {
			ls.goalEnded(attentionFailed)
		}
		return
	}
	progress := serverapi.GoalProgress{
		Turns:     verdict.Turns,
		Condition: verdict.Condition,
		Reason:    verdict.Reason,
	}
	switch {
	case verdict.Met:
		// Reported whether or not this check is still the armed one: the verdict
		// already stopped the goal, so a check stranded by a turn that started
		// under it would otherwise end the run in silence.
		progress.Outcome = serverapi.GoalOutcomeAchieved
		elapsed, _, in, out := ls.agent.goalRun()
		progress.ElapsedMs, progress.Tokens = elapsed.Milliseconds(), in+out
		ls.endGoalCheck(gen)
		ls.emitGoal(progress)
		ls.goalEnded(attentionDone)
	case !ls.goalCheckArmed(gen):
		// Stranded: the goal was replaced, or a turn started under this check and
		// its own end arms a fresh one. Nothing here advanced the loop.
		ls.emitGoal(serverapi.GoalProgress{Outcome: serverapi.GoalOutcomeStopped})
	case verdict.ContinuePrompt == "":
		// Cleared or paused while the check ran; the loop is over, not advanced.
		progress.Outcome = serverapi.GoalOutcomeStopped
		ls.endGoalCheck(gen)
		ls.emitGoal(progress)
	default:
		ls.continueGoal(gen, progress, verdict.ContinuePrompt)
	}
}

// waitOnBackgroundWork holds the check while background work is out, reporting
// whether it did. It re-arms rather than leaving the check to the turn the work's
// results wake, since work the user stops wakes none. A long wait gets a turn
// that checks on the work still running.
func (ls *liveSession) waitOnBackgroundWork(gen int64) bool {
	running := ls.agent.runningBackgroundWork()
	waiting := len(running) > 0 || ls.agent.PendingSubagentWork()
	now := time.Now()
	ls.mu.Lock()
	if !waiting {
		ls.goalWait = goalWait{unanswered: ls.goalWait.unanswered}
		ls.mu.Unlock()
		return false
	}
	if ls.goalWait.began.IsZero() {
		ls.goalWait.began = now
	}
	if ls.goalWait.last.IsZero() {
		ls.goalWait.last = now
	}
	// A result still to be read wakes a turn of its own; a check-in names work still running.
	due := len(running) > 0 && ls.goalWait.checkinDue(now)
	wait := ls.goalWait
	if due {
		ls.goalWait.last = now
		ls.goalWait.checkins++
		ls.goalWait.unanswered++
	}
	ls.mu.Unlock()
	if !due {
		ls.scheduleGoalCheck()
		return true
	}
	condition, _ := ls.agent.GoalCondition()
	waited := now.Sub(wait.began)
	prompt := goalCheckinPrompt(condition, waited, running, wait.unanswered+1 == goalCheckinLimit)
	ls.continueGoal(gen, serverapi.GoalProgress{Condition: condition, WaitedMs: waited.Milliseconds()}, prompt)
	return true
}

// continueGoal reports a step and starts the turn it decided on once the session
// is free.
func (ls *liveSession) continueGoal(gen int64, progress serverapi.GoalProgress, prompt string) {
	ls.emitGoal(progress)
	switch {
	case ls.startGoalTurn(gen, prompt):
	case ls.goalCheckArmed(gen):
		ls.awaitGoalSlot(gen, prompt)
	default:
		// A client following the loop must not wait for a turn that is not coming.
		ls.emitGoal(serverapi.GoalProgress{Turns: progress.Turns, Outcome: serverapi.GoalOutcomeStopped})
	}
}

// awaitGoalSlot starts the turn a check already decided on once the session
// frees up. A turn that takes the slot meanwhile arms a fresh check at its end,
// stranding this one, but a fork window arms nothing. Judging the goal again
// instead would count a turn that never ran.
func (ls *liveSession) awaitGoalSlot(gen int64, prompt string) {
	time.AfterFunc(goalCheckDebounce, func() {
		defer ls.guardSession("the goal check")
		if !ls.agent.GoalStatus().Active {
			ls.endGoalCheck(gen)
			return
		}
		if !ls.goalCheckArmed(gen) || ls.startGoalTurn(gen, prompt) {
			return
		}
		ls.awaitGoalSlot(gen, prompt)
	})
}

// evaluateGoal retries an evaluation that stalled or failed in a way a fresh
// request can fix, and stops once the check is stranded.
func (ls *liveSession) evaluateGoal(gen int64) (goalVerdict, error) {
	for attempt := 0; ; attempt++ {
		ctx, touch, stop := withStallTimeout(ls.ctx, goalCheckStallTimeout)
		verdict, err := ls.agent.EvaluateGoal(ctx, touch)
		stalled := errors.Is(context.Cause(ctx), context.DeadlineExceeded)
		stop()
		switch {
		case err == nil:
			return verdict, nil
		case stalled:
			err = errGoalCheckStalled
		case !outageFailure(err):
			return goalVerdict{}, err
		}
		wait, rateLimited := providerRetryAfter(err)
		if attempt+1 == goalCheckAttempts || !ls.goalCheckArmed(gen) || wait > maxProviderRetryAfter {
			return goalVerdict{}, err
		}
		if !rateLimited {
			wait = streamRetryDelay(attempt, rand.Float64())
		}
		if waitForStreamRetry(ls.ctx, wait) != nil {
			return goalVerdict{}, err
		}
	}
}

// resumeGoalCheckAt runs the check a usage limit or an outage held back, unless a turn or a
// goal change armed another meanwhile.
func (ls *liveSession) resumeGoalCheckAt(gen int64, at time.Time, wait func(context.Context, time.Time, func() bool) error) {
	defer ls.guardSession("the goal check")
	if wait(ls.ctx, at, func() bool { return ls.goalCheckArmed(gen) }) != nil {
		return
	}
	ls.runGoalCheck(gen)
}

// nextGoalOutageTry is when to check the goal again through an outage, or false once the checks have waited it out
// for maxOutageWait.
func (ls *liveSession) nextGoalOutageTry() (time.Time, bool) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.goalOutage.next()
}

// resetGoalOutage starts the next outage's waits afresh, once the model has answered or a turn has run.
func (ls *liveSession) resetGoalOutage() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.goalOutage = outageWait{}
}

// emitGoal records as well as sends, and from one place so the two cannot
// diverge: a window attaching later rebuilds the same steps a live one was shown.
func (ls *liveSession) emitGoal(progress serverapi.GoalProgress) {
	replyId := ls.agent.recordGoalProgress(progress)
	ls.emit(serverapi.StreamEvent{Type: serverapi.EventGoal, Goal: &progress, ReplyId: replyId})
}

// goalCheckArmed reports whether this check is still the one the session is
// waiting on.
func (ls *liveSession) goalCheckArmed(gen int64) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return !ls.closed && gen == ls.goalGen
}

// goalBusy's blockers are all transient, so callers re-arm rather than give up:
// a goal turn must never jump the queue or race a fork.
func (ls *liveSession) goalBusy() bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.turnActive || ls.forking || len(ls.queued) > 0
}

// startGoalTurn bypasses submit, which would resume a paused goal, and rides in
// resolve rather than text so the directive is not echoed as something the user
// typed. It carries the goal's own origin: inheriting lastRemote would decide
// this turn's authority by whoever last drove the session.
func (ls *liveSession) startGoalTurn(gen int64, prompt string) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.closed || gen != ls.goalGen {
		return false
	}
	if ls.turnActive || ls.forking || len(ls.queued) > 0 {
		return false
	}
	ls.lastActive = time.Now()
	ls.goalPending = false
	ls.startTurnLocked(turnPrompt{
		resolve:   func(context.Context) string { return prompt },
		remote:    ls.agent.goalRemote(),
		scheduled: ls.agent.goalScheduled(),
		turnId:    newTurnId(),
	})
	return true
}

// goalCommand starts the turn a set or resumed goal owes, which is why /goal has
// a route of its own rather than riding /commands. remote is the origin the whole
// loop then runs at; client is the window that asked.
func (ls *liveSession) goalCommand(args string, remote bool, client string) (string, error) {
	output, prompt, err := ls.agent.setGoalFrom(args, remote)
	if err != nil {
		return "", err
	}
	// Filed here rather than by the caller: the invocation is the only record of
	// what started the run, and a client that dies between this reply and its own
	// follow-up call would leave the session with turns and nothing explaining
	// them. A bare edit only fetches the condition for the asker to rewrite.
	if !goalWord(strings.TrimSpace(args), "edit") {
		ls.recordCommandOutput("goal", args, output, client)
	}
	// A replaced, cleared, or paused goal must not have the previous one's check
	// start a turn for it. A bare read decides nothing, so it must not strand the
	// check the running loop is waiting on.
	if !goalReadOnly(args) {
		ls.abandonGoalCheck()
	}
	ls.maybeEmitState()
	if prompt == "" {
		if !goalReadOnly(args) {
			ls.usersActed()
		}
		return output, nil
	}
	// The archive would shut the session down before the goal's turn runs.
	ls.cancelArchive(archiveCanceledByGoal)
	ls.mu.Lock()
	gen := ls.goalGen
	ls.mu.Unlock()
	if !ls.startGoalTurn(gen, prompt) {
		ls.goalWaitsOnTurn()
	}
	return output, nil
}

// goalWaitsOnTurn counts a goal waiting on the turn holding the slot, whose end answers it; with none, as in a fork's window, the
// goal's own turn counts it once it runs.
func (ls *liveSession) goalWaitsOnTurn() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.turnActive || len(ls.queued) > 0 {
		ls.readUsersInputLocked()
	}
}
