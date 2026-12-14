package piko

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// newGoalRig hosts the daemon and scripted model inside the caller's synctest bubble.
func newGoalRig(t *testing.T, verdicts ...string) (*clientTestRig, *[]string) {
	t.Helper()
	handler, bodies := verdictHandler(verdicts...)
	return newGoalRigWithHandler(t, handler), bodies
}

func newGoalRigWithHandler(t *testing.T, handler http.Handler) *clientTestRig {
	t.Helper()
	srv := httptest.NewTestServer(t, handler)
	client := srv.Client()
	rig := newClientTestRigWithModel(t, srv.URL, parallelworks.WithHTTPClient(client))
	// Drain final event handlers before removing their session files.
	t.Cleanup(synctest.Wait)
	return rig
}

// checkerHandler answers like verdictHandler, but first hands each completion
// check's request to before, which may hold it.
func checkerHandler(before func(r *http.Request), verdicts ...string) (http.Handler, *[]string) {
	respond, bodies := verdictResponder(verdicts...)
	answer := sseHandler(respond)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "completion checker") {
			before(r)
			if r.Context().Err() != nil {
				return
			}
		}
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		answer(w, r)
	}), bodies
}

// holdFirstCheck answers like verdictHandler but holds the first completion check until release closes.
func holdFirstCheck(release <-chan struct{}, verdicts ...string) (handler http.Handler, bodies *[]string, held func() bool) {
	var holding atomic.Bool
	handler, bodies = checkerHandler(func(*http.Request) {
		if holding.CompareAndSwap(false, true) {
			<-release
		}
	}, verdicts...)
	return handler, bodies, holding.Load
}

// awaitGoalSettled waits for the loop to stop running, so a test asserts on a
// finished loop rather than racing its turns.
func awaitGoalSettled(t *testing.T, ls *liveSession) {
	t.Helper()
	testwait.Within(t, 20*time.Second, "the goal loop to settle", func() bool {
		status := ls.agent.GoalStatus()
		return !status.Active && !status.Checking && !ls.goalBusy()
	})
}

// Two attached clients must not each run their own copy of the loop: the check
// is armed once per turn end, by the session.
func TestDaemonGoalLoopIsNotDoubledByTwoWatchers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newGoalRig(t,
			`{"ok": false, "reason": "not yet"}`,
			`{"ok": true, "reason": "done"}`,
		)
		id := rig.newSession(t)
		rig.runner(t, id)
		rig.runner(t, id)
		ls := rig.server.get(id)

		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		awaitGoalSettled(t, ls)

		checks, continuations := countGoalRequests(*bodies)
		if checks != 2 || continuations != 1 {
			t.Fatalf("two watchers made %d checks and %d continuation turns, want 2 and 1", checks, continuations)
		}
	})
}

// /goal files its own invocation rather than leaving it to the caller, so the
// session has to announce that the transcript grew: without it a window that
// did not run the command shows turns with nothing explaining what started them.
// The announcement names the window that asked, which already echoed the block
// itself and would otherwise reseed a duplicate over its own notices.
func TestGoalCommandAnnouncesItsRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, _ := newGoalRig(t, `{"ok": true, "reason": "done"}`)
		ls := rig.server.get(rig.newSession(t))

		if _, err := ls.goalCommand("the tests pass", false, "window-1"); err != nil {
			t.Fatal(err)
		}
		awaitGoalSettled(t, ls)
		ev, ok := emittedEvent(ls, serverapi.EventHistoryChanged)
		if !ok {
			t.Fatal("/goal recorded its invocation without announcing it")
		}
		if ev.Client != "window-1" {
			t.Errorf("announcement names client %q, want the window that asked", ev.Client)
		}
	})
}

// A window reads the goal mid-run through the edit form, which records nothing
// and leaves the check it lands on to finish the loop.
func TestGoalReadReportsTheRunSoFar(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var checks atomic.Int32
		var held atomic.Bool
		handler, _ := checkerHandler(func(*http.Request) {
			if checks.Add(1) == 2 {
				held.Store(true)
				<-release
			}
		}, `{"ok": false, "reason": "b.md is still missing"}`, `{"ok": true, "reason": "both exist"}`)
		rig := newGoalRigWithHandler(t, handler)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, err := ls.goalCommand("a.md and b.md exist", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 20*time.Second, "the second goal check to reach the model", held.Load)

		resp, err := newDaemonConn(rig.dial).goalCommand(t.Context(), id, "edit", "")
		if err != nil {
			t.Fatal(err)
		}
		if resp.Condition != "a.md and b.md exist" || resp.Turns != 1 || resp.Reason != "b.md is still missing" || resp.Tokens == 0 || !resp.Status.Active {
			t.Fatalf("goal read mid-run = %+v", resp)
		}

		close(release)
		awaitGoalSettled(t, ls)
		if steps := goalEvents(ls); len(steps) == 0 || steps[len(steps)-1].Outcome != serverapi.GoalOutcomeAchieved {
			t.Fatalf("the check the read landed on did not finish the loop: %+v", steps)
		}
		resp, err = newDaemonConn(rig.dial).goalCommand(t.Context(), id, "edit", "")
		if err != nil {
			t.Fatal(err)
		}
		if resp.Condition != "" || resp.Turns != 0 || resp.Reason != "" || resp.Tokens != 0 {
			t.Fatalf("an achieved goal still reads as unfinished: %+v", resp)
		}
	})
}

// emittedEvent reads the replay buffer a reconnecting watcher would catch up
// from, so a test sees what a late window would.
func emittedEvent(ls *liveSession, kind string) (serverapi.StreamEvent, bool) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for _, ev := range ls.events {
		if ev.Type == kind {
			return ev, true
		}
	}
	return serverapi.StreamEvent{}, false
}

// Interrupting stops the work without forgetting the condition, and only
// /goal resume picks it back up: an ordinary message runs its own turn and
// leaves the goal paused, with no check behind it.
func TestDaemonGoalPauseStopsTheLoopAndAMessageLeavesItPaused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newGoalRig(t)
		id := rig.newSession(t)
		ls := rig.server.get(id)

		// Set on the agent rather than through the route, so no first turn races the
		// pause this asserts on.
		if _, _, err := ls.agent.setGoal("the tests pass"); err != nil {
			t.Fatal(err)
		}
		if _, err := ls.goalCommand("pause", false, ""); err != nil {
			t.Fatal(err)
		}
		ls.interrupt()
		if status := ls.agent.GoalStatus(); !status.Paused || status.Active {
			t.Fatalf("status after a pause = %+v, want paused", status)
		}

		if _, err := newDaemonConn(rig.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "continue"}); err != nil {
			t.Fatal(err)
		}
		awaitTurnsSettled(t, ls)
		if status := ls.agent.GoalStatus(); !status.Paused || status.Active {
			t.Fatalf("status after an ordinary message = %+v, want still paused", status)
		}
		if checks, _ := countGoalRequests(*bodies); checks != 0 {
			t.Errorf("an ordinary message led to %d goal checks on a paused goal", checks)
		}

		if _, err := ls.goalCommand("resume", false, ""); err != nil {
			t.Fatal(err)
		}
		if !ls.agent.GoalStatus().Active {
			t.Fatal("/goal resume did not pick the goal back up")
		}
	})
}

// A client cancels the turn context when a turn ends normally, and ClientRunner
// relays that cancellation to the interrupt route. Interrupting must therefore
// mean "stop the work", never "stop the goal" — inferring intent from a cancel
// killed the loop after its first turn, since armGoalCheck then found no active
// goal and armed nothing.
func TestDaemonGoalSurvivesTheInterruptATurnTeardownRelays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newGoalRig(t,
			`{"ok": false, "reason": "b.md is still missing"}`,
			`{"ok": true, "reason": "both exist"}`,
		)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, err := ls.goalCommand("a.md and b.md exist", false, ""); err != nil {
			t.Fatal(err)
		}
		awaitTurnsSettled(t, ls)

		// What a finished turn's teardown does: the client's turn context is done, so
		// relayInterrupt posts to the interrupt route. Through the route, not
		// ls.interrupt() — the goal semantics that broke this lived in the handler.
		if err := newDaemonConn(rig.dial).interrupt(t.Context(), id, "", false); err != nil {
			t.Fatal(err)
		}

		if status := ls.agent.GoalStatus(); !status.Active {
			t.Fatalf("a finished turn's interrupt stopped the goal: %+v", status)
		}
		awaitGoalReported(t, ls)
		if checks, continuations := countGoalRequests(*bodies); checks < 2 || continuations < 1 {
			t.Fatalf("loop made %d checks and %d continuation turns; it stopped at the teardown", checks, continuations)
		}
	})
}

// A plain interrupt leaves a goal to start its next turn, so a stop pauses the
// goal as well, and nothing the loop owed runs after it.
func TestDaemonStopDuringAGoalTurnPausesTheGoal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		respond, bodies := verdictResponder(`{"ok": false, "reason": "not yet"}`)
		answer := sseHandler(respond)
		var held atomic.Bool
		rig := newGoalRigWithHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "Work toward this goal") && held.CompareAndSwap(false, true) {
				<-r.Context().Done()
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			answer(w, r)
		}))
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 20*time.Second, "the goal's first turn to reach the model", held.Load)

		if err := newDaemonConn(rig.dial).stop(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		awaitTurnsSettled(t, ls)
		synctest.Wait()
		if status := ls.agent.GoalStatus(); !status.Paused {
			t.Fatalf("goal after a stop = %+v, want paused", status)
		}
		if got := ls.status(); got != serverapi.SessionStatusIdle {
			t.Fatalf("status after a stop = %q, want idle", got)
		}
		if checks, continuations := countGoalRequests(*bodies); checks != 0 || continuations != 0 {
			t.Fatalf("the loop made %d checks and %d continuation turns after the stop", checks, continuations)
		}
	})
}

// A stop that lands while the check runs strands it, so a verdict that would
// have continued starts no turn.
func TestDaemonStopDuringAGoalCheckPausesTheGoal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		handler, bodies, held := holdFirstCheck(release, `{"ok": false, "reason": "not yet"}`)
		rig := newGoalRigWithHandler(t, handler)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 20*time.Second, "the goal check to reach the model", held)

		if err := newDaemonConn(rig.dial).stop(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		close(release)
		awaitGoalReported(t, ls)
		synctest.Wait()
		if status := ls.agent.GoalStatus(); !status.Paused {
			t.Fatalf("goal after a stop = %+v, want paused", status)
		}
		if got := ls.status(); got != serverapi.SessionStatusIdle {
			t.Fatalf("status after a stop = %q, want idle", got)
		}
		if _, continuations := countGoalRequests(*bodies); continuations != 0 {
			t.Fatalf("the stranded check started %d continuation turns", continuations)
		}
	})
}

// A goal lists as running between its turns too, while its check waits to run
// and while it runs, and as idle once the loop ends.
func TestDaemonGoalListsAsRunningUntilItsLoopEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		handler, _, held := holdFirstCheck(release, `{"ok": true, "reason": "done"}`)
		rig := newGoalRigWithHandler(t, handler)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		// Armed by hand, so the check is all that keeps the session busy.
		if _, _, err := ls.agent.setGoal("the tests pass"); err != nil {
			t.Fatal(err)
		}
		ls.armGoalCheck()
		if got := ls.status(); got != serverapi.SessionStatusRunning {
			t.Fatalf("status while the check waits to run = %q, want running", got)
		}

		testwait.Within(t, 20*time.Second, "the goal check to reach the model", held)
		rows, err := newDaemonConn(rig.dial).listSessions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(rows, func(row serverapi.Session) bool { return row.Id == id })
		if i < 0 || rows[i].Status != serverapi.SessionStatusRunning {
			t.Fatalf("listing while the check runs = %+v, want the session running", rows)
		}

		close(release)
		awaitGoalReported(t, ls)
		if got := ls.status(); got != serverapi.SessionStatusIdle {
			t.Fatalf("status once the goal is achieved = %q, want idle", got)
		}
	})
}

// The daemon says it is busy while any session works or waits between turns, which is what keeps the machine up.
func TestDaemonStatusIsBusyWhileASessionWorks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		handler, _, held := holdFirstCheck(release, `{"ok": true, "reason": "done"}`)
		rig := newGoalRigWithHandler(t, handler)
		ls := rig.server.get(rig.newSession(t))
		if rig.server.daemonStatus(t.Context()).Busy {
			t.Fatal("an idle session made the daemon busy")
		}

		ls.agent.subagentsMu.Lock()
		ls.agent.backgroundRuns = map[string]bool{"agent-1": true}
		ls.agent.subagentsMu.Unlock()
		if !rig.server.daemonStatus(t.Context()).Busy {
			t.Fatal("a background agent left the daemon idle")
		}
		ls.agent.subagentsMu.Lock()
		ls.agent.backgroundRuns = nil
		ls.agent.subagentsMu.Unlock()

		ls.mu.Lock()
		ls.queued = append(ls.queued, turnPrompt{text: "next"})
		ls.mu.Unlock()
		if !rig.server.daemonStatus(t.Context()).Busy {
			t.Fatal("a queued message left the daemon idle")
		}
		ls.mu.Lock()
		ls.queued = nil
		ls.mu.Unlock()

		if _, _, err := ls.agent.setGoal("the tests pass"); err != nil {
			t.Fatal(err)
		}
		ls.armGoalCheck()
		testwait.Within(t, 20*time.Second, "the goal check to reach the model", held)
		if !rig.server.daemonStatus(t.Context()).Busy {
			t.Fatal("a goal between turns left the daemon idle")
		}
		close(release)
		awaitGoalReported(t, ls)
		if rig.server.daemonStatus(t.Context()).Busy {
			t.Fatal("the daemon stayed busy once the goal was met")
		}
	})
}

// Two turns proves only that the loop can continue once. A goal bounded by turns
// has to keep going until the condition says stop.
// The loop belongs to the session, so it runs to completion with no client
// attached at any point — the case a TUI exiting mid-goal used to strand — and
// it keeps going for as many turns as the condition needs.
func TestDaemonGoalLoopRunsUntilTheConditionSaysStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newGoalRig(t,
			`{"ok": false, "reason": "1 of 4"}`,
			`{"ok": false, "reason": "2 of 4"}`,
			`{"ok": false, "reason": "3 of 4"}`,
			`{"ok": true, "reason": "all four exist"}`,
		)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, err := ls.goalCommand("four files exist", false, ""); err != nil {
			t.Fatal(err)
		}
		awaitGoalReported(t, ls)

		checks, continuations := countGoalRequests(*bodies)
		if checks != 4 || continuations != 3 {
			t.Fatalf("loop made %d checks and %d continuation turns, want 4 and 3", checks, continuations)
		}
		if status := ls.agent.GoalStatus(); status.Active {
			t.Errorf("goal still active after the condition was met: %+v", status)
		}
	})
}

// awaitGoalHeld waits for the goal's turn to end and its check to come due, then
// returns with whatever the check did about it.
func awaitGoalHeld(t *testing.T, ls *liveSession) {
	t.Helper()
	testwait.Within(t, 20*time.Second, "the goal's turn to end", func() bool { return !ls.goalBusy() })
	time.Sleep(10 * goalCheckDebounce) //nolint:forbidigo // outlasting the production check debounce, on synctest's clock
	synctest.Wait()
}

// A turn that ends with background agents out ended to wait for them. A check
// there finds the goal unmet and starts a turn that can only end on the same
// wait, over and over until an agent reports; the check holds until the last
// result is read instead.
func TestDaemonGoalCheckWaitsForBackgroundAgents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newGoalRig(t, `{"ok": true, "reason": "done"}`)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		epoch := ls.agent.currentSubagentEpoch()
		ls.agent.registerBackgroundRun("task-1", func() {}, epoch)
		ls.agent.registerBackgroundRun("task-2", func() {}, epoch)

		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		awaitGoalHeld(t, ls)
		if checks, continuations := countGoalRequests(*bodies); checks != 0 || continuations != 0 {
			t.Fatalf("with two agents running the loop made %d checks and %d continuation turns, want none", checks, continuations)
		}
		if got := ls.status(); got != serverapi.SessionStatusRunning {
			t.Fatalf("status while the check waits on agents = %q, want running", got)
		}

		// One of two reports: its result wakes a turn, which ends on the other still out.
		ls.agent.queueSubagentOutcome(subagentOutcome{id: "task-1", description: "build", content: "built"}, epoch)
		testwait.Within(t, 20*time.Second, "the first result to be read", func() bool { return ls.agent.pendingBackgroundAgents() == 1 })
		awaitGoalHeld(t, ls)
		if checks, continuations := countGoalRequests(*bodies); checks != 0 || continuations != 0 {
			t.Fatalf("with one agent still running the loop made %d checks and %d continuation turns, want none", checks, continuations)
		}

		ls.agent.queueSubagentOutcome(subagentOutcome{id: "task-2", description: "test", content: "passed"}, epoch)
		events := awaitGoalReported(t, ls)
		if got := events[len(events)-1].Outcome; got != serverapi.GoalOutcomeAchieved {
			t.Fatalf("outcome once the last agent reported = %q, want achieved", got)
		}
		if checks, continuations := countGoalRequests(*bodies); checks != 1 || continuations != 0 {
			t.Fatalf("the loop made %d checks and %d continuation turns, want 1 and 0", checks, continuations)
		}
	})
}

// An agent the user stops wakes no turn, so the held check has to notice on its
// own that the wait is over; a goal left waiting for a turn end would never run again.
func TestDaemonGoalCheckRunsOnceAStoppedAgentEndsTheWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newGoalRig(t,
			`{"ok": false, "reason": "the agent was stopped before the tests ran"}`,
			`{"ok": true, "reason": "done"}`,
		)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		epoch := ls.agent.currentSubagentEpoch()
		ls.agent.registerBackgroundRun("task-1", func() {}, epoch)

		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		awaitGoalHeld(t, ls)
		if checks, _ := countGoalRequests(*bodies); checks != 0 {
			t.Fatalf("the goal was checked %d times while its agent ran", checks)
		}

		ls.agent.queueSubagentOutcome(subagentOutcome{id: "task-1", description: "build", err: context.Canceled}, epoch)
		awaitGoalReported(t, ls)
		if checks, continuations := countGoalRequests(*bodies); checks != 2 || continuations != 1 {
			t.Fatalf("after the stop the loop made %d checks and %d continuation turns, want 2 and 1", checks, continuations)
		}
	})
}

// fakeBackgroundCommand registers a running background command with no process
// behind it, which a synctest bubble cannot wait on; exit ends it as a process's exit would.
func fakeBackgroundCommand(a *Agent, command string) (task *shellTask, exit func(code int)) {
	task = &shellTask{command: command, epoch: a.currentSubagentEpoch(), started: time.Now(), status: shellRunning, cancel: func() {}, done: make(chan struct{})}
	a.shellTasks.add(task)
	return task, func(code int) {
		task.mu.Lock()
		task.status, task.exitCode = shellCompleted, code
		task.mu.Unlock()
		a.queueShellExit(task)
	}
}

// A build left running in the background is the wait an agent's is: the turn
// ended to wait for it. A command that exits wakes a turn; one the user stops
// wakes none, and the check has to see that the wait is over without one.
func TestDaemonGoalCheckWaitsForBackgroundCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newGoalRig(t, `{"ok": true, "reason": "done"}`)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		_, exit := fakeBackgroundCommand(ls.agent, "go test ./...")
		server, _ := fakeBackgroundCommand(ls.agent, "npm run dev")

		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		awaitGoalHeld(t, ls)
		exit(0)
		testwait.Within(t, 20*time.Second, "the exit to be read", func() bool { return !ls.agent.PendingSubagentWork() })
		awaitGoalHeld(t, ls)
		if checks, continuations := countGoalRequests(*bodies); checks != 0 || continuations != 0 {
			t.Fatalf("with a command running the loop made %d checks and %d continuation turns, want none", checks, continuations)
		}

		ls.agent.StopShell(server.id)
		events := awaitGoalReported(t, ls)
		if got := events[len(events)-1].Outcome; got != serverapi.GoalOutcomeAchieved {
			t.Fatalf("outcome once the last command was stopped = %q, want achieved", got)
		}
		if checks, _ := countGoalRequests(*bodies); checks != 1 {
			t.Fatalf("the goal was checked %d times, want once", checks)
		}
	})
}

// A WebFetch that send now left running is a wait like an agent's: its result
// arrives on its own and wakes a turn. A check before then could only find the
// goal unmet and start a turn with nothing to do. A /clear drops the call's
// result, but the call still runs until it ends, so it counts until then.
func TestDaemonGoalCheckWaitsForACallSendNowLeftRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newGoalRig(t, `{"ok": true, "reason": "done"}`)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		deliver := ls.agent.detachFunc()("call_1", "WebFetch")
		if got := ls.agent.runningBackgroundWork(); !slices.Equal(got, []backgroundTask{{id: "call_1", kind: "call", label: "WebFetch"}}) {
			t.Fatalf("running work = %+v, want the detached call", got)
		}

		if _, err := ls.goalCommand("the page is summarized", false, ""); err != nil {
			t.Fatal(err)
		}
		awaitGoalHeld(t, ls)
		if checks, continuations := countGoalRequests(*bodies); checks != 0 || continuations != 0 {
			t.Fatalf("with the call running the loop made %d checks and %d continuation turns, want none", checks, continuations)
		}

		deliver("<html>the page</html>")
		events := awaitGoalReported(t, ls)
		if got := events[len(events)-1].Outcome; got != serverapi.GoalOutcomeAchieved {
			t.Fatalf("outcome once the call's result was read = %q, want achieved", got)
		}
		if checks, continuations := countGoalRequests(*bodies); checks != 1 || continuations != 0 {
			t.Fatalf("the loop made %d checks and %d continuation turns, want 1 and 0", checks, continuations)
		}

		finish := ls.agent.detachFunc()("call_2", "WebFetch")
		ls.agent.ClearSubagents(t.Context())
		if got := ls.agent.runningBackgroundWork(); len(got) != 1 || got[0].id != "call_2" {
			t.Fatalf("running work after /clear = %+v, want the call still running", got)
		}
		finish("<html>a page nobody reads</html>")
		if got := ls.agent.runningBackgroundWork(); len(got) != 0 {
			t.Fatalf("running work once the call ended = %+v, want none", got)
		}
		if ls.agent.PendingSubagentWork() {
			t.Fatal("the result of a call from before /clear was queued for the new conversation")
		}
	})
}

// goalCheckins lists how long each check-in said the check had waited.
func goalCheckins(ls *liveSession) []time.Duration {
	var waited []time.Duration
	for _, p := range goalEvents(ls) {
		if p.WaitedMs > 0 {
			waited = append(waited, (time.Duration(p.WaitedMs) * time.Millisecond).Round(time.Minute))
		}
	}
	return waited
}

// A wait that runs long gets a turn that checks on the work: 30 minutes in, then 60 and 120 minutes apart, and no more than three
// until the user writes, after which the next comes a full interval later.
func TestDaemonGoalChecksInOnALongWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newGoalRig(t, `{"ok": true, "reason": "done"}`)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		// The lease heartbeat fsyncs every 20s of fake time, real I/O that was most of this test's run time.
		ls.lease.Release()
		ls.agent.registerBackgroundRun("task-1", func() {}, ls.agent.currentSubagentEpoch())
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		awaitGoalHeld(t, ls)

		after := func(d time.Duration, want ...time.Duration) {
			t.Helper()
			time.Sleep(d) //nolint:forbidigo // waiting out production check-in intervals, on synctest's clock
			awaitGoalHeld(t, ls)
			if got := goalCheckins(ls); !slices.Equal(got, want) {
				t.Fatalf("check-ins = %v, want %v", got, want)
			}
		}
		after(29 * time.Minute)
		after(time.Minute, 30*time.Minute)
		after(60*time.Minute, 30*time.Minute, 90*time.Minute)
		after(120*time.Minute, 30*time.Minute, 90*time.Minute, 210*time.Minute)
		after(121*time.Minute, 30*time.Minute, 90*time.Minute, 210*time.Minute)

		last := (*bodies)[len(*bodies)-1]
		if !strings.Contains(last, "task-1 · agent") || !strings.Contains(last, "No further check-in wakes this session") {
			t.Errorf("the third check-in's prompt named neither the work nor that it was the last:\n%s", last)
		}
		if checks, _ := countGoalRequests(*bodies); checks != 0 {
			t.Fatalf("the goal was checked %d times while its agent ran", checks)
		}

		if _, err := ls.submit(turnPrompt{text: "how is it going?", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		awaitGoalHeld(t, ls)
		after(119*time.Minute, 30*time.Minute, 90*time.Minute, 210*time.Minute)
		after(time.Minute, 30*time.Minute, 90*time.Minute, 210*time.Minute, 7*time.Hour+31*time.Minute)
	})
}

// A message restarts the check-in clock when its turn ends, not when it was
// sent: a long turn the user started must not end straight into a check-in.
func TestDaemonGoalCheckinClockRestartsWhenTheUsersTurnEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var held atomic.Bool
		respond, _ := verdictResponder()
		answer := sseHandler(respond)
		rig := newGoalRigWithHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			// The turn's own request carries tools; the session-naming probe that also quotes the message has none.
			if strings.Contains(string(body), "a long question") && strings.Contains(string(body), `"tools":`) && held.CompareAndSwap(false, true) {
				<-release
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			answer(w, r)
		}))
		ls := rig.server.get(rig.newSession(t))
		ls.agent.registerBackgroundRun("task-1", func() {}, ls.agent.currentSubagentEpoch())
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		awaitGoalHeld(t, ls)

		time.Sleep(10 * time.Minute) //nolint:forbidigo // into the wait, on synctest's clock
		if _, err := ls.submit(turnPrompt{text: "a long question", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(45 * time.Minute) //nolint:forbidigo // a turn longer than the check-in interval, on synctest's clock
		close(release)
		awaitGoalHeld(t, ls)
		if got := goalCheckins(ls); len(got) != 0 {
			t.Fatalf("the user's turn ended straight into check-ins %v", got)
		}

		time.Sleep(30 * time.Minute) //nolint:forbidigo // the full interval after the turn ended, on synctest's clock
		awaitGoalHeld(t, ls)
		if got := goalCheckins(ls); len(got) != 1 {
			t.Fatalf("check-ins once a full interval followed the user's turn = %v, want one", got)
		}
	})
}

// A goal outlives the session being unloaded: adopting the transcript again
// restarts the loop instead of waiting for someone to send a prompt.
func TestDaemonGoalRestartsWhenTheSessionIsAdoptedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newGoalRig(t, `{"ok": true, "reason": "already satisfied"}`)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, _, err := ls.agent.setGoal("the tests pass"); err != nil {
			t.Fatal(err)
		}
		if err := ls.agent.saveHeader(); err != nil {
			t.Fatal(err)
		}
		before, _ := countGoalRequests(*bodies)

		rig.server.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
		if rig.server.get(id) != nil {
			t.Fatal("an idle unwatched session should have been evicted")
		}

		revived, err := rig.server.ensureLive(id, rig.ws, false)
		if err != nil {
			t.Fatal(err)
		}
		if !revived.agent.GoalStatus().Active {
			t.Fatal("adoption did not restore the active goal")
		}
		awaitGoalSettled(t, revived)
		if checks, _ := countGoalRequests(*bodies); checks <= before {
			t.Errorf("adoption armed no check: %d checks, was %d", checks, before)
		}
	})
}

// Permission origin is a property of the turn, and a goal turn was asked for by
// the request that set it. Inheriting lastRemote would decide its authority by
// whoever last drove the session, which would withhold the owner's standing
// grants from their own goal after any remote turn, and hand a remotely-set goal
// those grants after any local one.
func TestDaemonGoalTurnsCarryTheOriginThatSetTheGoal(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "remote"}[remote], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rig, _ := newGoalRig(t)
				id := rig.newSession(t)
				ls := rig.server.get(id)

				// Drive one turn from the opposite origin, so an inherited lastRemote
				// would be provably wrong rather than accidentally right.
				if _, err := ls.submit(turnPrompt{text: "hello", remote: !remote, turnId: newTurnId()}); err != nil {
					t.Fatal(err)
				}
				awaitTurnsSettled(t, ls)

				if _, err := ls.goalCommand("the tests pass", remote, ""); err != nil {
					t.Fatal(err)
				}
				awaitGoalSettled(t, ls)
				if ls.lastRemote != remote {
					t.Errorf("goal turn ran with remote=%v, want %v", ls.lastRemote, remote)
				}
			})
		})
	}
}

// Reading the status changes nothing, so it must not invalidate the check the
// running loop is waiting on — /goal is how a user watches progress.
func TestDaemonGoalStatusReadKeepsTheArmedCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, _ := newGoalRig(t)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, _, err := ls.agent.setGoal("the tests pass"); err != nil {
			t.Fatal(err)
		}

		for _, args := range []string{"", "edit"} {
			ls.mu.Lock()
			before := ls.goalGen
			ls.mu.Unlock()
			if _, err := ls.goalCommand(args, false, ""); err != nil {
				t.Fatal(err)
			}
			ls.mu.Lock()
			after := ls.goalGen
			ls.mu.Unlock()
			if after != before {
				t.Errorf("reading the goal with %q stranded the armed check: goalGen %d -> %d", args, before, after)
			}
		}
	})
}

// The continuation directive is the harness talking to the model, not the user
// talking to the agent: echoing it puts raw system-reminder markup in every
// watcher's transcript as something the user appears to have typed.
func TestDaemonGoalContinuationIsNotEchoedAsAUserMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newGoalRig(t,
			`{"ok": false, "reason": "not yet"}`,
			`{"ok": true, "reason": "done"}`,
		)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		awaitGoalSettled(t, ls)
		if _, continuations := countGoalRequests(*bodies); continuations != 1 {
			t.Fatalf("the loop ran %d continuation turns, so there was no directive to echo", continuations)
		}

		ls.mu.Lock()
		defer ls.mu.Unlock()
		for _, ev := range ls.events {
			if ev.Type == serverapi.EventUserMessage && strings.Contains(ev.Content, "Keep working toward this goal") {
				t.Fatalf("the goal's own directive was echoed as a user message: %q", ev.Content)
			}
		}
	})
}

// No message opens a goal step, so a watcher shows it running only if the feed says it started.
func TestDaemonGoalTurnsOpenOnTheFeed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, _ := newGoalRig(t,
			`{"ok": false, "reason": "not yet"}`,
			`{"ok": true, "reason": "done"}`,
		)
		ls := rig.server.get(rig.newSession(t))
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		awaitGoalReported(t, ls)
		openers := turnOpeners(ls)
		if len(openers) != 2 {
			t.Fatalf("the loop ran %d turns, want 2: %v", len(openers), openers)
		}
		for turnId, opener := range openers {
			if opener != serverapi.EventTurnStart {
				t.Errorf("goal turn %s opened with %q, want %q", turnId, opener, serverapi.EventTurnStart)
			}
		}
	})
}

// A message's turn already opens with its echo; a second opener would start it twice in a watcher.
func TestDaemonMessageTurnOpensWithItsMessageAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, _ := newGoalRig(t)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		sent, err := newDaemonConn(rig.dial).sendMessage(t.Context(), id, serverapi.MessageRequest{Text: "hello"})
		if err != nil {
			t.Fatal(err)
		}
		awaitTurnsSettled(t, ls)
		if opener := turnOpeners(ls)[sent.TurnId]; opener != serverapi.EventUserMessage {
			t.Errorf("the message's turn opened with %q, want %q", opener, serverapi.EventUserMessage)
		}
		if _, ok := emittedEvent(ls, serverapi.EventTurnStart); ok {
			t.Error("a message's turn also sent turn_start")
		}
	})
}

// A watcher that ends whichever turn is open on a done must hear a cancelled turn end before the next one opens.
func TestDaemonCancelledTurnEndsBeforeTheQueuedTurnOpens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, _ := newGoalRig(t)
		ls := rig.server.get(rig.newSession(t))
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(nil)
		ls.mu.Lock()
		ls.turnActive = true
		ls.turnId = "tn-cancelled"
		ls.queued = []turnPrompt{{resolve: func(context.Context) string { return "keep going" }, turnId: "tn-next"}}
		ls.mu.Unlock()
		ls.pumpTurn(ctx, cancel, turnPrompt{turnId: "tn-cancelled"})
		awaitTurnsSettled(t, ls)
		ls.mu.Lock()
		events := slices.Clone(ls.events)
		ls.mu.Unlock()
		ended := slices.IndexFunc(events, func(ev serverapi.StreamEvent) bool {
			return ev.Type == "done" && ev.TurnId == "tn-cancelled"
		})
		opened := slices.IndexFunc(events, func(ev serverapi.StreamEvent) bool {
			return ev.Type == serverapi.EventTurnStart && ev.TurnId == "tn-next"
		})
		if ended < 0 || opened < 0 || ended > opened {
			t.Fatalf("cancelled turn's done at %d, next turn's turn_start at %d; want the done first", ended, opened)
		}
	})
}

// The page opened mid-loop reads the goal from the detail; state events only carry later changes.
func TestDaemonSessionDetailCarriesTheGoal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, _ := newGoalRig(t)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		// Set on the agent rather than through the route, so no turn races the read.
		if _, _, err := ls.agent.setGoal("the tests pass"); err != nil {
			t.Fatal(err)
		}
		if _, err := ls.goalCommand("pause", false, ""); err != nil {
			t.Fatal(err)
		}
		detail, err := newDaemonConn(rig.dial).sessionDetail(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if !detail.Goal.Paused || detail.Goal.Active {
			t.Errorf("detail goal = %+v, want paused", detail.Goal)
		}
	})
}

// turnOpeners names the first event each turn sent, keyed by turn id.
func turnOpeners(ls *liveSession) map[string]string {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	openers := map[string]string{}
	for _, ev := range ls.events {
		if _, seen := openers[ev.TurnId]; ev.TurnId != "" && !seen {
			openers[ev.TurnId] = ev.Type
		}
	}
	return openers
}

// awaitGoalReported waits for the loop's closing event, which lands after the
// goal itself has settled: the verdict stops the goal, then reports it.
func awaitGoalReported(t *testing.T, ls *liveSession) []serverapi.GoalProgress {
	t.Helper()
	var events []serverapi.GoalProgress
	testwait.Within(t, 20*time.Second, "the loop to report an outcome", func() bool {
		events = goalEvents(ls)
		return len(events) > 0 && events[len(events)-1].Outcome != ""
	})
	return events
}

// awaitGoalReportedPastALimit is awaitGoalReported for a loop that first waits out an hour's
// usage limit, looking once a second of synctest's clock: every 5ms costs seconds of real time.
func awaitGoalReportedPastALimit(t *testing.T, ls *liveSession) []serverapi.GoalProgress {
	t.Helper()
	var events []serverapi.GoalProgress
	testwait.Every(t, time.Second, 2*time.Hour, "the loop to report an outcome", func() bool {
		events = goalEvents(ls)
		return len(events) > 0 && events[len(events)-1].Outcome != ""
	})
	return events
}

// goalEvents collects the loop's progress payloads off the replay buffer.
func goalEvents(ls *liveSession) []serverapi.GoalProgress {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	var out []serverapi.GoalProgress
	for _, ev := range ls.events {
		if ev.Type == serverapi.EventGoal && ev.Goal != nil {
			out = append(out, *ev.Goal)
		}
	}
	return out
}

// A goal event carries the run, not a line formatted for one terminal: every
// client renders the finish in its own idiom from the same numbers.
func TestDaemonGoalEventsCarryTheRunRatherThanARenderedLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, _ := newGoalRig(t,
			`{"ok": false, "reason": "DONE.md is still missing"}`,
			`{"ok": true, "reason": "DONE.md exists"}`,
		)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, err := ls.goalCommand("DONE.md exists", false, ""); err != nil {
			t.Fatal(err)
		}
		events := awaitGoalReported(t, ls)
		if len(events) != 2 {
			t.Fatalf("loop emitted %d goal events, want 2: %+v", len(events), events)
		}
		if got := events[0]; got.Outcome != "" || got.Turns != 1 || got.Reason != "DONE.md is still missing" {
			t.Errorf("continuing event = %+v", got)
		}
		done := events[1]
		if done.Outcome != serverapi.GoalOutcomeAchieved || done.Turns != 2 {
			t.Errorf("achieved event = %+v", done)
		}
		if done.ElapsedMs <= 0 {
			t.Errorf("achieved event reports no working time: %+v", done)
		}
		if done.Tokens <= 0 {
			t.Errorf("achieved event reports no token spend: %+v", done)
		}
		for _, ev := range events {
			if ev.Err != "" {
				t.Errorf("a healthy loop reported a check failure: %q", ev.Err)
			}
		}
	})
}

// A check that fails names the failure on the event, so a client can warn about
// it and say the goal still stands rather than reading it as a quiet stop.
func TestDaemonGoalCheckFailureIsNamedOnTheEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, _ := newGoalRig(t, `not a verdict at all`)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, err := ls.goalCommand("DONE.md exists", false, ""); err != nil {
			t.Fatal(err)
		}
		events := awaitGoalReported(t, ls)

		got := events[len(events)-1]
		if got.Outcome != serverapi.GoalOutcomeStopped || got.Err == "" {
			t.Fatalf("failed check emitted %+v, want a stopped outcome naming the error", got)
		}
		if status := ls.agent.GoalStatus(); !status.Active {
			t.Error("a failed check cleared the goal; it must stay set for the next turn")
		}
		if got := ls.status(); got != serverapi.SessionStatusIdle {
			t.Errorf("status after a failed check = %q, want idle: nothing runs until the next turn", got)
		}
	})
}

// awaitTurnsSettled waits for the session to go idle between turns.
func awaitTurnsSettled(t *testing.T, ls *liveSession) {
	t.Helper()
	testwait.Within(t, 20*time.Second, "the session to go idle between turns", func() bool { return !ls.goalBusy() })
}

// A check the gateway never answers must not hold the loop: the session sits
// idle with the goal active and nothing left to start its next turn.
func TestDaemonGoalCheckThatNeverAnswersIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var held atomic.Bool
		handler, bodies := checkerHandler(func(r *http.Request) {
			if held.CompareAndSwap(false, true) {
				<-r.Context().Done()
			}
		},
			`{"ok": false, "reason": "not yet"}`,
			`{"ok": true, "reason": "done"}`,
		)
		rig := newGoalRigWithHandler(t, handler)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 2*goalCheckStallTimeout, "the goal loop to settle", func() bool {
			status := ls.agent.GoalStatus()
			return !status.Active && !status.Checking && !ls.goalBusy()
		})

		if checks, continuations := countGoalRequests(*bodies); checks != 2 || continuations != 1 {
			t.Fatalf("loop made %d answered checks and %d continuation turns, want 2 and 1", checks, continuations)
		}
	})
}

// A check that ends while something else holds the slot cannot count on that
// something arming the next check: a fork window ends without a turn.
func TestDaemonGoalCheckThatLosesTheSlotToAForkStillContinues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var ls *liveSession
		var forked atomic.Bool
		handler, bodies := checkerHandler(func(*http.Request) {
			if forked.CompareAndSwap(false, true) {
				ls.mu.Lock()
				ls.forking = true
				ls.mu.Unlock()
			}
		},
			`{"ok": false, "reason": "not yet"}`,
			`{"ok": true, "reason": "done"}`,
		)
		rig := newGoalRigWithHandler(t, handler)
		id := rig.newSession(t)
		ls = rig.server.get(id)
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 20*time.Second, "the first check to report", func() bool { return len(goalEvents(ls)) > 0 })
		ls.endFork()
		awaitGoalSettled(t, ls)

		if status := ls.agent.GoalStatus(); status.Active {
			t.Fatalf("goal left active with nothing armed after the fork: %+v", status)
		}
		if checks, continuations := countGoalRequests(*bodies); checks != 2 || continuations != 1 {
			t.Fatalf("loop made %d checks and %d continuation turns, want 2 and 1", checks, continuations)
		}
		if events := goalEvents(ls); len(events) != 2 || events[1].Turns != 2 {
			t.Fatalf("loop reported %+v, want one continuing step and an achieved one at 2 turns", events)
		}
	})
}

// A check that never gets an answer gives up after its attempts and says so,
// leaving the goal set rather than holding the loop.
func TestDaemonGoalCheckThatNeverAnswersFailsAfterItsAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		handler, _ := checkerHandler(func(r *http.Request) {
			attempts.Add(1)
			<-r.Context().Done()
		})
		rig := newGoalRigWithHandler(t, handler)
		ls := rig.server.get(rig.newSession(t))
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		var last serverapi.GoalProgress
		testwait.Within(t, 2*goalCheckAttempts*goalCheckStallTimeout, "the check to give up", func() bool {
			events := goalEvents(ls)
			if len(events) == 0 {
				return false
			}
			last = events[len(events)-1]
			return last.Outcome != ""
		})

		if last.Outcome != serverapi.GoalOutcomeStopped || last.Err != errGoalCheckStalled.Error() {
			t.Fatalf("an unanswered check ended %+v, want a stopped outcome naming the stall", last)
		}
		if got := attempts.Load(); got != goalCheckAttempts {
			t.Errorf("check made %d attempts, want %d", got, goalCheckAttempts)
		}
		if !ls.agent.GoalStatus().Active {
			t.Error("an unanswered check cleared the goal; it must stay set for the next turn")
		}
	})
}

// Only silence counts against a check: a model still answering is not cut off
// for taking long.
func TestDaemonGoalCheckThatKeepsStreamingIsNotCutOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler, bodies := checkerHandler(func(*http.Request) {}, `{"ok": true, "reason": "done"}`)
		rig := newGoalRigWithHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "completion checker") {
				w.Header().Set("Content-Type", "text/event-stream")
				for range 3 {
					fmt.Fprint(w, `data: {"choices":[{"delta":{"content":" "}}]}`+"\n\n")
					w.(http.Flusher).Flush()
					time.Sleep(goalCheckStallTimeout / 2) //nolint:forbidigo // outlasting a production constant: each gap is under the stall timeout, the whole stream over it
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			handler.ServeHTTP(w, r)
		}))
		ls := rig.server.get(rig.newSession(t))
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 2*goalCheckStallTimeout, "the goal loop to settle", func() bool {
			status := ls.agent.GoalStatus()
			return !status.Active && !status.Checking && !ls.goalBusy()
		})

		if checks, _ := countGoalRequests(*bodies); checks != 1 {
			t.Fatalf("a check still streaming made %d requests, want 1", checks)
		}
	})
}

// A check stranded while it waits on a silent gateway has nothing left to
// report: the turn that stranded it armed the check that owns the loop now.
func TestDaemonGoalCheckStrandedWhileUnansweredStopsQuietly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var held atomic.Bool
		handler, _ := checkerHandler(func(r *http.Request) {
			if held.CompareAndSwap(false, true) {
				<-r.Context().Done()
			}
		}, `{"ok": true, "reason": "done"}`)
		rig := newGoalRigWithHandler(t, handler)
		ls := rig.server.get(rig.newSession(t))
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 20*time.Second, "the first check to start", held.Load)
		if _, err := ls.submit(turnPrompt{text: "hello", turnId: newTurnId()}); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 2*goalCheckStallTimeout, "the stranded check to stop", func() bool {
			return len(goalEvents(ls)) == 2 && !ls.agent.GoalStatus().Checking
		})

		for _, ev := range goalEvents(ls) {
			if ev.Err != "" {
				t.Fatalf("a stranded check reported a failure over the loop that replaced it: %+v", goalEvents(ls))
			}
		}
	})
}

// A gateway error a fresh request can fix must not stop an unattended loop on
// its first blip.
func TestDaemonGoalCheckRetriesATransientGatewayError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var failed atomic.Bool
		respond, _ := verdictResponder(`{"ok": true, "reason": "done"}`)
		rig := newGoalRigWithHandler(t, sseHandler(func(body string) (int, string) {
			if strings.Contains(body, "completion checker") && failed.CompareAndSwap(false, true) {
				return http.StatusBadGateway, `{"error": {"message": "upstream connect error"}}`
			}
			return respond(body)
		}))
		ls := rig.server.get(rig.newSession(t))
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		events := awaitGoalReported(t, ls)

		if got := events[len(events)-1]; got.Outcome != serverapi.GoalOutcomeAchieved {
			t.Fatalf("a check that hit one gateway error ended %+v, want achieved on the retry", got)
		}
	})
}

// limitFirstCheck answers the first completion check with an hour's usage limit
// and every other request as verdictHandler does.
func limitFirstCheck(verdicts ...string) http.Handler {
	var limited atomic.Bool
	respond, _ := verdictResponder(verdicts...)
	return sseHandler(func(body string) (int, string) {
		if strings.Contains(body, "completion checker") && limited.CompareAndSwap(false, true) {
			return http.StatusTooManyRequests, `{"error": {"message": "credit allowance reached", "code": "rate_limit_exceeded", "retry_after_seconds": 3600}}`
		}
		return respond(body)
	})
}

// A check that hits a usage limit releases the session and checks again once
// the provider's wait is up, so an unattended loop outlasts the limit.
func TestDaemonGoalCheckResumesAfterAUsageLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := newGoalRigWithHandler(t, limitFirstCheck(`{"ok": true, "reason": "done"}`))
		ls := rig.server.get(rig.newSession(t))
		start := time.Now()
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		events := awaitGoalReportedPastALimit(t, ls)

		if len(events) != 2 || events[0].ResumeAt == nil || events[0].Err != "" {
			t.Fatalf("events = %+v, want a usage-limit pause then the verdict", events)
		}
		if got := events[0].ResumeAt.Sub(start); got < time.Hour {
			t.Fatalf("resumes %s after the start, want the provider's hour", got)
		}
		if got := events[1].Outcome; got != serverapi.GoalOutcomeAchieved {
			t.Fatalf("outcome after the limit = %q, want achieved", got)
		}
		if time.Since(start) < time.Hour {
			t.Fatal("the check ran again before the limit was up")
		}
	})
}

// overloadChecksUntil answers completion checks with an overloaded gateway until the clock passes until, and every
// request as verdictHandler does after that. failedAt lists when it failed each check's request.
func overloadChecksUntil(until time.Time, verdicts ...string) (handler http.Handler, failedAt func() []time.Time) {
	respond, _ := verdictResponder(verdicts...)
	var mu sync.Mutex
	var failed []time.Time
	handler = sseHandler(func(body string) (int, string) {
		if now := time.Now(); strings.Contains(body, "completion checker") && now.Before(until) {
			mu.Lock()
			failed = append(failed, now)
			mu.Unlock()
			return http.StatusServiceUnavailable, `{"error": {"message": "upstream overloaded"}}`
		}
		return respond(body)
	})
	return handler, func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(failed)
	}
}

// An outage that outlasts the check's own quick retries releases the session and checks again after a widening wait,
// so a /goal run outlasts the outage; one that outlasts maxOutageWait still stops the loop.
func TestDaemonGoalCheckWaitsOutAnOutage(t *testing.T) {
	t.Run("recovers", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			handler, failedAt := overloadChecksUntil(time.Now().Add(2*time.Minute), `{"ok": true, "reason": "done"}`)
			rig := newGoalRigWithHandler(t, handler)
			ls := rig.server.get(rig.newSession(t))
			if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
				t.Fatal(err)
			}
			events := awaitGoalReportedPastALimit(t, ls)

			pauses, last := events[:len(events)-1], events[len(events)-1]
			if last.Outcome != serverapi.GoalOutcomeAchieved {
				t.Fatalf("events = %+v, want pauses through the outage, then achieved", events)
			}
			if len(pauses) != 2 {
				t.Fatalf("events = %+v, want two pauses before the outage ends", events)
			}
			for _, p := range pauses {
				if p.ResumeAt == nil || !strings.Contains(p.Err, "upstream overloaded") || p.Outcome != "" {
					t.Fatalf("pause = %+v, want why the check failed, when it runs again, and no outcome", p)
				}
			}
			// Each wait runs from the failed request that ended the check's quick retries, and is jittered ±20%.
			failed := failedAt()
			for i, want := range []time.Duration{time.Minute, 2 * time.Minute} {
				resumeAt := *pauses[i].ResumeAt
				var gaveUp time.Time
				for _, at := range failed {
					if at.Before(resumeAt) {
						gaveUp = at
					}
				}
				if wait := resumeAt.Sub(gaveUp); wait < want*4/5 || wait >= want*6/5 {
					t.Fatalf("pause %d waited %s after the check gave up, want %s ±20%%", i+1, wait, want)
				}
			}
		})
	})
	t.Run("outlasts the wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			handler, _ := overloadChecksUntil(time.Now().Add(24*time.Hour), `{"ok": true, "reason": "done"}`)
			rig := newGoalRigWithHandler(t, handler)
			ls := rig.server.get(rig.newSession(t))
			if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
				t.Fatal(err)
			}
			testwait.Every(t, time.Second, time.Hour, "the first pause", func() bool {
				events := goalEvents(ls)
				return len(events) > 0 && events[len(events)-1].ResumeAt != nil
			})
			ls.mu.Lock()
			ls.goalOutage.since = time.Now().Add(-maxOutageWait)
			ls.mu.Unlock()
			events := awaitGoalReportedPastALimit(t, ls)

			if last := events[len(events)-1]; last.Outcome != serverapi.GoalOutcomeStopped || last.Err == "" || last.ResumeAt != nil {
				t.Fatalf("events = %+v, want the loop stopped with why", events)
			}
		})
	})
}

// A goal waiting out a usage limit is still working, so the idle sweep leaves
// it hosted with no window open, and the loop carries on once the limit lifts.
func TestDaemonGoalWaitingOutAUsageLimitIsNotSwept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := newGoalRigWithHandler(t, limitFirstCheck(`{"ok": true, "reason": "done"}`))
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 20*time.Second, "the check to wait out the limit", func() bool {
			events := goalEvents(ls)
			return len(events) > 0 && events[len(events)-1].ResumeAt != nil
		})

		rig.server.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
		if rig.server.get(id) != ls {
			t.Fatal("the idle sweep unloaded a goal waiting out a usage limit")
		}
		if got := ls.status(); got != serverapi.SessionStatusRunning {
			t.Fatalf("status while the goal waits out the limit = %q, want running", got)
		}
		events := awaitGoalReportedPastALimit(t, ls)
		if got := events[len(events)-1].Outcome; got != serverapi.GoalOutcomeAchieved {
			t.Fatalf("outcome after the limit = %q, want achieved", got)
		}
	})
}

// A /clear drops the goal, so a check still waiting out a usage limit leaves the
// fresh conversation idle and free to unload.
func TestDaemonClearDuringAUsageLimitWaitEndsTheLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := newGoalRigWithHandler(t, limitFirstCheck(`{"ok": true, "reason": "done"}`))
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 20*time.Second, "the check to wait out the limit", func() bool {
			events := goalEvents(ls)
			return len(events) > 0 && events[len(events)-1].ResumeAt != nil
		})

		newId, _, err := rig.server.clearSession(t.Context(), id, false, "")
		if err != nil {
			t.Fatal(err)
		}
		if got := ls.status(); got != serverapi.SessionStatusIdle {
			t.Fatalf("status after a /clear = %q, want idle", got)
		}
		rig.server.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
		if rig.server.get(newId) != nil {
			t.Fatal("the idle sweep kept a cleared session whose goal check was waiting out a usage limit")
		}
	})
}

// A goal paused during a turn that took the slot from a check waiting out a
// usage limit stops listing as running when that turn ends.
func TestDaemonGoalPausedMidTurnStopsListingAsRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := newGoalRigWithHandler(t, limitFirstCheck(`{"ok": true, "reason": "done"}`))
		ls := rig.server.get(rig.newSession(t))
		if _, err := ls.goalCommand("the tests pass", false, ""); err != nil {
			t.Fatal(err)
		}
		testwait.Within(t, 20*time.Second, "the check to wait out the limit", func() bool {
			events := goalEvents(ls)
			return len(events) > 0 && events[len(events)-1].ResumeAt != nil
		})

		if _, err := ls.agent.PauseGoalForModel(); err != nil {
			t.Fatal(err)
		}
		ls.armGoalCheck()
		if got := ls.status(); got != serverapi.SessionStatusIdle {
			t.Fatalf("status after the goal paused = %q, want idle", got)
		}
	})
}
