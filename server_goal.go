package code

import (
	"context"
	"strings"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// goalCheckDebounce lets a finished turn settle — its last events, a hook, an
// approval resolving — before the checker looks at the session.
const goalCheckDebounce = 300 * time.Millisecond

func (ls *liveSession) armGoalCheck() {
	if !ls.agent.GoalStatus().Active {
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
	ls.mu.Unlock()
	time.AfterFunc(goalCheckDebounce, func() { ls.runGoalCheck(gen) })
}

// abandonGoalCheck strands a check in flight without arming another.
func (ls *liveSession) abandonGoalCheck() {
	ls.mu.Lock()
	ls.goalGen++
	ls.mu.Unlock()
}

// runGoalCheck evaluates outside the session lock, the check being a model call;
// a session that turned busy in the meantime re-arms rather than racing the turn
// it would have to queue behind.
func (ls *liveSession) runGoalCheck(gen int64) {
	defer ls.guardSession("the goal check")
	// Active as well as armed: nothing has judged the goal yet, so a check on one
	// already stopped has nothing to report.
	if !ls.goalCheckArmed(gen) || !ls.agent.GoalStatus().Active {
		return
	}
	if ls.goalBusy() {
		ls.scheduleGoalCheck()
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
	verdict, err := ls.agent.EvaluateGoal(ls.ctx)
	if err != nil {
		// A failed check leaves the goal set and simply stops continuing, so a
		// broken evaluator can never spin the session. The next turn's end arms
		// a fresh check.
		ls.emitGoal(serverapi.GoalProgress{Outcome: serverapi.GoalOutcomeStopped, Err: err.Error()})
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
		ls.emitGoal(progress)
	case !ls.goalCheckArmed(gen):
		// Stranded: the goal was replaced, or a turn started under this check and
		// its own end arms a fresh one. Nothing here advanced the loop.
		ls.emitGoal(serverapi.GoalProgress{Outcome: serverapi.GoalOutcomeStopped})
	case verdict.ContinuePrompt == "":
		// Cleared or paused while the check ran; the loop is over, not advanced.
		progress.Outcome = serverapi.GoalOutcomeStopped
		ls.emitGoal(progress)
	default:
		ls.emitGoal(progress)
		if !ls.startGoalTurn(gen, verdict.ContinuePrompt) {
			// The slot went to another turn, whose end arms a fresh check; a client
			// following the loop must not wait for a turn that is not coming.
			ls.emitGoal(serverapi.GoalProgress{Turns: verdict.Turns, Outcome: serverapi.GoalOutcomeStopped})
		}
	}
}

// emitGoal records as well as sends, and from one place so the two cannot
// diverge: a window attaching later rebuilds the same steps a live one was shown.
func (ls *liveSession) emitGoal(progress serverapi.GoalProgress) {
	ls.agent.recordGoalProgress(progress)
	ls.emit(serverapi.StreamEvent{Type: serverapi.EventGoal, Goal: &progress})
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
// typed. It carries the origin that set the goal: inheriting lastRemote would
// decide this turn's authority by accident.
func (ls *liveSession) startGoalTurn(gen int64, prompt string) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.closed || gen != ls.goalGen {
		return false
	}
	if ls.turnActive || ls.forking || len(ls.queued) > 0 {
		// Busy again since the check: the turn that took the slot ends with its
		// own arm, so this one is not owed twice.
		return false
	}
	ls.lastActive = time.Now()
	ls.startTurnLocked(turnPrompt{
		resolve: func(context.Context) string { return prompt },
		remote:  ls.goalRemote,
		turnId:  newTurnId(),
	})
	return true
}

// goalCommand starts the turn a set or resumed goal owes, which is why /goal has
// a route of its own rather than riding /commands. remote is the origin the whole
// loop then runs at; client is the window that asked.
func (ls *liveSession) goalCommand(args string, remote bool, client string) (string, error) {
	output, prompt, err := ls.agent.setGoal(args)
	if err != nil {
		return "", err
	}
	// Filed here rather than by the caller: the invocation is the only record of
	// what started the run, and a client that dies between this reply and its own
	// follow-up call would leave the session with turns and nothing explaining
	// them. A record held back to the turn's boundary is not announced, since
	// nothing can read it yet.
	if ls.agent.RecordCommandOutput("goal", args, output) {
		ls.emit(serverapi.StreamEvent{Type: serverapi.EventHistoryChanged, Content: "command", Client: client})
	}
	// A replaced, cleared, or paused goal must not have the previous one's check
	// start a turn for it. A bare read decides nothing, so it must not strand the
	// check the running loop is waiting on.
	if strings.TrimSpace(args) != "" {
		ls.abandonGoalCheck()
	}
	ls.maybeEmitState()
	if prompt == "" {
		return output, nil
	}
	ls.mu.Lock()
	ls.goalRemote = remote
	gen := ls.goalGen
	ls.mu.Unlock()
	_ = ls.startGoalTurn(gen, prompt)
	return output, nil
}

// resumeGoalOnUserMessage makes a plain "continue" work like /goal resume.
// Guarded on the text: a promptless message is the background-work wake, and the
// goal's own continuations never come through a message route at all.
func (ls *liveSession) resumeGoalOnUserMessage(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if ls.agent.ResumeGoal() {
		ls.maybeEmitState()
	}
}
