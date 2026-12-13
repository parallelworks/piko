package code

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func runGoalTool(t *testing.T, tool ToolImpl, args string) (string, error) {
	t.Helper()
	return tool.Execute(t.Context(), json.RawMessage(args))
}

// The model's goal is the one /goal reads, edits, pauses and clears.
func TestCreateGoalToolSharesTheGoalCommand(t *testing.T) {
	setTestHome(t)
	srv, _ := verdictServer(t)
	a := goalAgent(t, srv.URL)
	create := &CreateGoalTool{host: a}

	if out, err := runGoalTool(t, &GetGoalTool{host: a}, `{}`); err != nil || out != "No goal is set." {
		t.Fatalf("get_goal with no goal = (%q, %v)", out, err)
	}
	if _, err := runGoalTool(t, create, `{"condition": "  "}`); err == nil {
		t.Fatal("create_goal accepted an empty condition")
	}
	if _, err := runGoalTool(t, create, `{"condition": "the tests pass"}`); err != nil {
		t.Fatal(err)
	}
	if status := a.GoalStatus(); !status.Active || goalConditionOf(a) != "the tests pass" {
		t.Fatalf("status after create_goal = %+v", status)
	}
	if out, _ := a.GoalCommand(""); !strings.Contains(out, "Condition:  the tests pass") {
		t.Errorf("/goal does not show the model's goal:\n%s", out)
	}
	if out, _ := runGoalTool(t, &GetGoalTool{host: a}, `{}`); !strings.Contains(out, "Goal active") {
		t.Errorf("get_goal = %q", out)
	}

	_, err := runGoalTool(t, create, `{"condition": "something else"}`)
	if err == nil || !strings.Contains(err.Error(), "unfinished goal") {
		t.Fatalf("create_goal over an active goal = %v, want an unfinished-goal refusal", err)
	}

	out, prompt, err := a.setGoal("edit the tests pass and vet is clean")
	if err != nil || out != "Goal updated: the tests pass and vet is clean" || prompt == "" {
		t.Fatalf("/goal edit = (%q, %q, %v)", out, prompt, err)
	}

	if out, _ := a.GoalCommand("clear"); !strings.HasPrefix(out, "Goal cleared") {
		t.Fatalf("/goal clear = %q", out)
	}
	if _, err := runGoalTool(t, create, `{"condition": "a fresh goal"}`); err != nil {
		t.Fatalf("create_goal after /goal clear: %v", err)
	}
}

func TestGoalEditKeepsTheRun(t *testing.T) {
	setTestHome(t)
	srv, _ := verdictServer(t, `{"ok": false, "reason": "vet still fails"}`)
	a := goalAgent(t, srv.URL)
	if _, _, err := a.setGoal("the tests pass"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.EvaluateGoal(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	a.PauseGoal()

	out, prompt, err := a.setGoal("edit the tests pass and vet is clean")
	if err != nil || prompt != "" || !strings.Contains(out, "paused") {
		t.Fatalf("/goal edit on a paused goal = (%q, %q, %v), want it to stay paused", out, prompt, err)
	}
	if _, turns, _, _ := a.goalRun(); turns != 1 {
		t.Errorf("edit reset the turn count to %d, want 1", turns)
	}
	if status := a.GoalStatus(); !status.Paused || goalConditionOf(a) != "the tests pass and vet is clean" {
		t.Errorf("status after edit = %+v", status)
	}

	if out, _, _ := a.setGoal("edit"); !strings.Contains(out, "Current goal: the tests pass and vet is clean") {
		t.Errorf("bare /goal edit = %q", out)
	}
}

// A remote edit of a paused goal hands its loop to the remote origin, so a later
// resume never runs a remotely written condition with local authority.
func TestGoalEditOfAPausedGoalTakesTheEditorsOrigin(t *testing.T) {
	setTestHome(t)
	srv, _ := verdictServer(t)
	a := goalAgent(t, srv.URL)
	if _, _, err := a.setGoalFrom("the tests pass", false); err != nil {
		t.Fatal(err)
	}
	a.PauseGoal()
	if _, prompt, err := a.setGoalFrom("edit the tests pass and vet is clean", true); err != nil || prompt != "" {
		t.Fatalf("/goal edit on a paused goal = (%q, %v)", prompt, err)
	}
	if !a.goalRemote() {
		t.Error("a remote edit of a paused goal kept the local origin")
	}
}

// With no goal standing, "edit" is just the first word of a condition, and a
// bare edit has nothing to load.
func TestGoalEditWithNoGoalSetsTheCondition(t *testing.T) {
	setTestHome(t)
	srv, _ := verdictServer(t)
	a := goalAgent(t, srv.URL)
	if out, prompt, err := a.setGoal("edit"); err != nil || out != "No goal set" || prompt != "" || a.GoalStatus().Active {
		t.Fatalf("bare /goal edit with no goal = (%q, %q, %v), status %+v", out, prompt, err, a.GoalStatus())
	}
	if out, _, err := a.setGoal("edit README.md until it has an install section"); err != nil || !strings.HasPrefix(out, "Goal set: edit README.md") {
		t.Fatalf("/goal edit with no goal = (%q, %v)", out, err)
	}
}

// A condition typed on the line after the verb is still an edit, not a new goal.
func TestGoalEditAcrossLinesKeepsTheRun(t *testing.T) {
	setTestHome(t)
	srv, _ := verdictServer(t)
	a := goalAgent(t, srv.URL)
	if _, _, err := a.setGoal("the tests pass"); err != nil {
		t.Fatal(err)
	}
	if out, _, err := a.setGoal("edit\nthe tests pass\nand vet is clean"); err != nil || !strings.HasPrefix(out, "Goal updated: the tests pass\nand vet") {
		t.Fatalf("/goal edit across lines = (%q, %v)", out, err)
	}
}

// A verdict belongs to the condition it judged, so an edit made while the check
// ran is not finished on evidence about the condition it replaced.
func TestGoalEditedDuringACheckKeepsItsOwnVerdict(t *testing.T) {
	setTestHome(t)
	var holder atomic.Pointer[Agent]
	srv := midCheckServer(t, func() {
		if _, _, err := holder.Load().setGoal("edit the tests pass and vet is clean"); err != nil {
			t.Error(err)
		}
	}, `{"ok": true, "reason": "the tests pass"}`)
	a := goalAgent(t, srv.URL)
	holder.Store(a)
	if _, _, err := a.setGoal("the tests pass"); err != nil {
		t.Fatal(err)
	}

	verdict, err := a.EvaluateGoal(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if verdict.Met || !a.GoalStatus().Active {
		t.Fatalf("the edited goal was finished by a verdict on the old condition: %+v", verdict)
	}
	if _, turns, _, _ := a.goalRun(); turns != 0 {
		t.Errorf("the old condition's verdict was scored: %d turns", turns)
	}
}

func TestGetGoalReportsAnAchievedGoal(t *testing.T) {
	setTestHome(t)
	srv, _ := verdictServer(t, `{"ok": true, "reason": "the tests pass"}`)
	a := goalAgent(t, srv.URL)
	if err := a.CreateGoal("the tests pass"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.EvaluateGoal(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if out, _ := runGoalTool(t, &GetGoalTool{host: a}, `{}`); !strings.Contains(out, "Goal achieved") {
		t.Errorf("get_goal after the goal was achieved = %q", out)
	}
}

func TestUpdateGoalToolOnlyPauses(t *testing.T) {
	setTestHome(t)
	srv, _ := verdictServer(t)
	a := goalAgent(t, srv.URL)
	update := &UpdateGoalTool{host: a}

	if _, err := runGoalTool(t, update, `{"status": "paused"}`); err == nil {
		t.Fatal("update_goal paused a goal that does not exist")
	}
	if err := a.CreateGoal("the tests pass"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGoalTool(t, update, `{"status": "complete"}`); err == nil {
		t.Fatal("update_goal let the model complete the goal")
	}
	if _, err := runGoalTool(t, update, `{"status": "paused"}`); err != nil {
		t.Fatal(err)
	}
	if !a.GoalStatus().Paused {
		t.Fatal("update_goal did not pause the goal")
	}
}

func TestGoalToolsAreRootOnly(t *testing.T) {
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), SessionId: NewSessionId()})
	if !root.hasTool(createGoalToolName) {
		t.Error("the root session has no create_goal")
	}
	child := NewAgent(AgentConfig{Workspace: t.TempDir(), SessionId: NewSessionId(), SubagentDepth: 1})
	if child.hasTool(createGoalToolName) {
		t.Error("a subagent has create_goal, but no session loop continues its turns")
	}
	verifier := NewAgent(AgentConfig{Workspace: t.TempDir()})
	if verifier.hasTool(createGoalToolName) {
		t.Error("an agent with no session has create_goal, but no session loop continues its turns")
	}
}

// goalToolCall is one call the scripted model makes, its arguments as JSON.
type goalToolCall struct{ name, args string }

// goalToolResponder has the model make calls, one per model request of a turn,
// then answers like verdictResponder.
func goalToolResponder(calls []goalToolCall, verdicts ...string) (func(string) (int, string), *[]string) {
	respond, bodies := verdictResponder(verdicts...)
	var next atomic.Int32
	return func(body string) (int, string) {
		// Only turn requests carry the tool schema; the checker and the title
		// probes must not claim a call.
		if strings.Contains(body, `"`+createGoalToolName+`"`) && !strings.Contains(body, "completion checker") {
			if i := int(next.Add(1)) - 1; i < len(calls) {
				call, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{
					"tool_calls": []any{map[string]any{"index": 0, "id": fmt.Sprintf("g%d", i), "function": map[string]any{"name": calls[i].name, "arguments": calls[i].args}}},
				}}}})
				return 200, "data: " + string(call) + "\n\ndata: [DONE]\n\n"
			}
		}
		return respond(body)
	}, bodies
}

func newGoalToolRig(t *testing.T, calls []goalToolCall, verdicts ...string) (*clientTestRig, *[]string) {
	t.Helper()
	respond, bodies := goalToolResponder(calls, verdicts...)
	srv := httptest.NewTestServer(t, sseHandler(respond))
	rig := newClientTestRigWithModel(t, srv.URL, parallelworks.WithHTTPClient(srv.Client()))
	t.Cleanup(synctest.Wait)
	return rig, bodies
}

func newCreateGoalRig(t *testing.T, condition string, verdicts ...string) (*clientTestRig, *[]string) {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"condition": condition})
	return newGoalToolRig(t, []goalToolCall{{createGoalToolName, string(args)}}, verdicts...)
}

// A goal the model sets runs the same loop as one set by /goal, at the
// authority of the turn that set it.
func TestDaemonGoalSetByTheModelRunsTheLoop(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "remote"}[remote], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rig, bodies := newCreateGoalRig(t, "DONE.md exists",
					`{"ok": false, "reason": "DONE.md is still missing"}`,
					`{"ok": true, "reason": "DONE.md exists"}`,
				)
				ls := rig.server.get(rig.newSession(t))
				if _, err := ls.submit(turnPrompt{text: "set a goal to create DONE.md", remote: remote, turnId: newTurnId()}); err != nil {
					t.Fatal(err)
				}
				awaitGoalReported(t, ls)
				awaitGoalSettled(t, ls)

				checks, continuations := countGoalRequests(*bodies)
				if checks != 2 || continuations != 1 {
					t.Fatalf("loop made %d checks and %d continuation turns, want 2 and 1", checks, continuations)
				}
				if ls.lastRemote != remote {
					t.Errorf("goal turn ran with remote=%v, want the setting turn's %v", ls.lastRemote, remote)
				}
			})
		})
	}
}

// A goal the model pauses gets no check and no further turn, so -p must not wait
// for one.
func TestOneShotStopsFollowingAGoalTheModelPauses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newGoalToolRig(t, []goalToolCall{
			{createGoalToolName, `{"condition": "DONE.md exists"}`},
			{updateGoalToolName, `{"status": "paused"}`},
		})
		prevPrompt, prevFormat := flagPrompt, flagOutputFormat
		flagPrompt, flagOutputFormat = "set a goal to create DONE.md, then pause it", "json"
		t.Cleanup(func() { flagPrompt, flagOutputFormat = prevPrompt, prevFormat })

		spec := sessionSpec{
			workspace: rig.ws,
			create:    serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m"},
		}
		if err := runOneShot(t.Context(), newDaemonConn(rig.dial), spec); err != nil {
			t.Fatalf("runOneShot: %v", err)
		}
		if checks, _ := countGoalRequests(*bodies); checks != 0 {
			t.Fatalf("a paused goal was checked %d times", checks)
		}
	})
}

// -p follows the goal's state, not the tools that change it: a goal another
// window clears between turns sends no goal event and calls no tool, and the run
// has to end on the state alone.
func TestOneShotEndsWhenAnotherWindowClearsTheGoalBetweenTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		respond, bodies := verdictResponder()
		var rig *clientTestRig
		var cleared sync.Once
		srv := httptest.NewTestServer(t, sseHandler(func(body string) (int, string) {
			if strings.Contains(body, `"`+createGoalToolName+`"`) && !strings.Contains(body, "completion checker") {
				// Inside the check's debounce, so the clear lands before any check runs.
				cleared.Do(func() {
					go func() {
						time.Sleep(goalCheckDebounce / 3) //nolint:forbidigo // lands inside the production check debounce, on synctest's clock
						rig.server.mu.Lock()
						var ls *liveSession
						for _, live := range rig.server.sessions {
							ls = live
						}
						rig.server.mu.Unlock()
						if _, err := ls.goalCommand("clear", false, "other-window"); err != nil {
							t.Error(err)
						}
					}()
				})
			}
			return respond(body)
		}))
		rig = newClientTestRigWithModel(t, srv.URL, parallelworks.WithHTTPClient(srv.Client()))
		t.Cleanup(synctest.Wait)

		prevPrompt, prevFormat := flagPrompt, flagOutputFormat
		flagPrompt, flagOutputFormat = "/goal DONE.md exists", "json"
		t.Cleanup(func() { flagPrompt, flagOutputFormat = prevPrompt, prevFormat })
		spec := sessionSpec{
			workspace: rig.ws,
			create:    serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m"},
		}
		if err := runOneShot(t.Context(), newDaemonConn(rig.dial), spec); err != nil {
			t.Fatalf("runOneShot: %v", err)
		}
		if checks, _ := countGoalRequests(*bodies); checks != 0 {
			t.Fatalf("a cleared goal was checked %d times", checks)
		}
	})
}

// -p follows a goal the model sets to completion rather than exiting after the
// turn that set it and leaving the loop running unwatched.
func TestOneShotFollowsAGoalTheModelSets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, bodies := newCreateGoalRig(t, "DONE.md exists",
			`{"ok": false, "reason": "DONE.md is still missing"}`,
			`{"ok": true, "reason": "DONE.md exists"}`,
		)
		prevPrompt, prevFormat := flagPrompt, flagOutputFormat
		flagPrompt, flagOutputFormat = "set a goal to create DONE.md", "json"
		t.Cleanup(func() { flagPrompt, flagOutputFormat = prevPrompt, prevFormat })

		spec := sessionSpec{
			workspace: rig.ws,
			create:    serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m"},
		}
		if err := runOneShot(t.Context(), newDaemonConn(rig.dial), spec); err != nil {
			t.Fatalf("runOneShot: %v", err)
		}
		// Counted before letting the bubble settle: a run that stopped following
		// returns while the loop still has a check and a turn to go.
		checks, continuations := countGoalRequests(*bodies)
		if checks != 2 || continuations != 1 {
			t.Fatalf("the run returned after %d checks and %d continuation turns, want 2 and 1", checks, continuations)
		}
	})
}

func goalConditionOf(a *Agent) string {
	condition, _ := a.GoalCondition()
	return condition
}

// /goal edit reads the condition through the route on demand; it is not filed
// into the conversation, since it only hands the text to the asker to rewrite.
func TestDaemonGoalEditReadsTheConditionWithoutRecording(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, _ := newGoalRig(t, `{"ok": true, "reason": "done"}`)
		id := rig.newSession(t)
		ls := rig.server.get(id)
		if _, _, err := ls.agent.setGoal("the tests pass"); err != nil {
			t.Fatal(err)
		}
		ls.agent.PauseGoal()
		before := len(ls.agent.snapshotMessages())

		condition, err := rig.runner(t, id).GoalCondition()
		if err != nil || condition != "the tests pass" {
			t.Fatalf("GoalCondition = (%q, %v)", condition, err)
		}
		if after := len(ls.agent.snapshotMessages()); after != before {
			t.Errorf("reading the condition filed %d messages into the conversation", after-before)
		}
	})
}
