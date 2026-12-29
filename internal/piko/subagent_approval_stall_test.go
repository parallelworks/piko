package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/fakeagy"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

// deployTool is a call a person has to approve, which then runs for takes unless its turn stops first.
type deployTool struct {
	takes time.Duration
	ran   *atomic.Int32
}

func (deployTool) Name() string               { return "mcp__deploy__push" }
func (deployTool) Description() string        { return "deploy the build" }
func (deployTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (d deployTool) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	select {
	case <-time.After(d.takes):
		d.ran.Add(1)
		return "deployed", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// modelStep is one reply of a scripted agent: text, a call, a usage limit, or nothing at all until the request is dropped.
type modelStep struct {
	text, call, args string
	limited          time.Duration
	hangs            bool
}

func delegate(job string, background bool) modelStep {
	return modelStep{call: "Task", args: fmt.Sprintf(`{"description":%q,"prompt":"[job:%s]","background":%t}`, job, job, background)}
}

var (
	deploy         = modelStep{call: "mcp__deploy__push", args: `{}`}
	jobPattern     = regexp.MustCompile(`\[job:(\w+)\]`)
	taskIdPattern  = regexp.MustCompile(`subagent_id: (task-\d+)`)
	followUpOnTask = modelStep{call: "Task", args: `{"task_id":"THE_TASK","prompt":"go on","background":false}`}
)

// scriptedAgents answers for the main conversation, "main", and each subagent, by the job its prompt names.
func scriptedAgents(script map[string][]modelStep) http.Handler {
	var mu sync.Mutex
	asked := map[string]int{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body := string(data)
		if r.URL.Path != "/api/openai/v1/chat/completions" {
			fmt.Fprint(w, `{}`)
			return
		}
		agent := "main"
		if strings.Contains(body, "You are a subagent handling one delegated task.") {
			agent = jobPattern.FindStringSubmatch(body)[1]
		}
		mu.Lock()
		step := modelStep{text: "nothing more to do"}
		if n := asked[agent]; n < len(script[agent]) {
			step = script[agent][n]
		}
		asked[agent]++
		mu.Unlock()
		if step.hangs {
			<-r.Context().Done()
			return
		}
		if step.limited > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(step.limited.Seconds())))
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		delta := map[string]any{"content": step.text}
		if step.call != "" {
			args := step.args
			if id := taskIdPattern.FindStringSubmatch(body); id != nil {
				args = strings.ReplaceAll(args, "THE_TASK", id[1])
			}
			delta["tool_calls"] = []any{map[string]any{"index": 0, "id": "call_1", "type": "function", "function": map[string]string{"name": step.call, "arguments": args}}}
		}
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
	})
}

// delegatingSession hosts a session, inside the caller's synctest bubble, whose agents follow script and may deploy.
func delegatingSession(t *testing.T, takes time.Duration, script map[string][]modelStep) (ls *liveSession, deployed *atomic.Int32) {
	t.Helper()
	rig := newGoalRigWithHandler(t, scriptedAgents(script))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m", PermissionMode: "accept-edits"}, false, false)
	require.NoError(t, err)
	skipModelMetadata(ls.agent)
	suppressAutoName(ls.agent)
	synctest.Wait()
	deployed = &atomic.Int32{}
	ls.agent.mcpMu.Lock()
	ls.agent.mcpTools = []ToolImpl{deployTool{takes: takes, ran: deployed}}
	ls.agent.mcpMu.Unlock()
	ls.agent.SetSubagentDepthLimit(2)
	return ls, deployed
}

func submitTurn(t *testing.T, ls *liveSession, text string) {
	t.Helper()
	_, err := ls.submit(turnPrompt{text: text, turnId: newTurnId()})
	require.NoError(t, err)
	synctest.Sleep(time.Second)
}

func allowTheApproval(t *testing.T, ls *liveSession) {
	t.Helper()
	pending := ls.pendingApprovals()
	require.Len(t, pending, 1, "the prompt was withdrawn before anyone answered it")
	_, err := ls.answerApproval(pending[0].Id, serverapi.ApprovalAnswer{Allowed: true})
	require.NoError(t, err)
}

func failedTasks(ls *liveSession) (failed []string) {
	for _, ev := range feedEvents(ls, "subagent_end") {
		if ev.IsError {
			failed = append(failed, ev.Result)
		}
	}
	return failed
}

// Someone who steps away can still answer a subagent, whose stall budget starts over with their answer.
func TestSubagentWaitsForItsApprovalPastItsStallBudget(t *testing.T) {
	report := modelStep{text: "deployed it"}
	for name, tc := range map[string]struct {
		turns  int
		wait   time.Duration
		script map[string][]modelStep
	}{
		"in the foreground": {1, 3 * defaultSubagentStallTimeout, map[string][]modelStep{
			"main": {delegate("leaf", false)}, "leaf": {deploy, report},
		}},
		"in the background": {1, 3 * defaultSubagentStallTimeout, map[string][]modelStep{
			"main": {delegate("leaf", true)}, "leaf": {deploy, report},
		}},
		"on a follow-up": {2, 3 * defaultSubagentStallTimeout, map[string][]modelStep{
			"main": {delegate("leaf", false), {text: "noted"}, followUpOnTask}, "leaf": {{text: "ready"}, deploy, report},
		}},
		"while another subagent waits on it": {1, 3 * defaultSubagentStallTimeout, map[string][]modelStep{
			"main": {delegate("middle", false)}, "middle": {delegate("leaf", false)}, "leaf": {deploy, report},
		}},
		"answered just before the budget runs out": {1, defaultSubagentStallTimeout - time.Minute, map[string][]modelStep{
			"main": {delegate("leaf", false)}, "leaf": {deploy, report},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const takes = defaultSubagentStallTimeout - time.Minute
				ls, deployed := delegatingSession(t, takes, tc.script)
				for range tc.turns {
					submitTurn(t, ls, "deploy the build")
				}
				synctest.Sleep(tc.wait)
				allowTheApproval(t, ls)
				synctest.Sleep(takes + time.Second)
				awaitTurnsSettled(t, ls)

				require.EqualValues(t, 1, deployed.Load(), "the call allowed never ran to its end")
				require.Empty(t, failedTasks(ls))
				require.NotEmpty(t, feedEvents(ls, "subagent_end"))
			})
		})
	}
}

// An answer restarts the watchdog rather than ending it: what hangs afterwards is cut off as ever.
func TestSubagentThatHangsAfterItsApprovalIsCutOff(t *testing.T) {
	hang := modelStep{hangs: true}
	for name, tc := range map[string]struct {
		takes  time.Duration
		script map[string][]modelStep
	}{
		"in the call allowed": {24 * time.Hour, map[string][]modelStep{
			"main": {delegate("leaf", false)}, "leaf": {deploy},
		}},
		"in the model's next try": {0, map[string][]modelStep{
			"main": {delegate("leaf", false)}, "leaf": {deploy, hang},
		}},
		"in the subagent that waited on it": {0, map[string][]modelStep{
			"main": {delegate("middle", false)}, "middle": {delegate("leaf", false), hang}, "leaf": {deploy, {text: "deployed it"}},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ls, _ := delegatingSession(t, tc.takes, tc.script)
				submitTurn(t, ls, "deploy the build")
				synctest.Sleep(3 * defaultSubagentStallTimeout)
				allowTheApproval(t, ls)

				synctest.Sleep(defaultSubagentStallTimeout - time.Second)
				require.Empty(t, failedTasks(ls), "cut off before its budget ran out")
				synctest.Sleep(2 * time.Second)
				failed := failedTasks(ls)
				require.Len(t, failed, 1)
				require.Contains(t, failed[0], stalledError(defaultSubagentStallTimeout).Error())
				awaitTurnsSettled(t, ls)
			})
		})
	}
}

// One subagent's prompt holds only the watchdogs of the turns that wait for it.
func TestAStuckSubagentIsCutOffWhileAnotherWaitsForItsApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ls, deployed := delegatingSession(t, 0, map[string][]modelStep{
			"main": {delegate("leaf", true), delegate("stuck", true)}, "leaf": {deploy, {text: "deployed it"}}, "stuck": {{hangs: true}},
		})
		submitTurn(t, ls, "deploy the build")
		synctest.Sleep(defaultSubagentStallTimeout + time.Second)
		require.Len(t, failedTasks(ls), 1)
		require.Len(t, feedEvents(ls, "subagent_end"), 1)

		allowTheApproval(t, ls)
		synctest.Sleep(time.Second)
		awaitTurnsSettled(t, ls)
		require.EqualValues(t, 1, deployed.Load())
		require.Len(t, failedTasks(ls), 1)
	})
}

// Subagents that need the same answer share one prompt, and each waits for it past its budget.
func TestSubagentsSharingAPromptWaitForItPastTheirStallBudget(t *testing.T) {
	scout := func(job string) modelStep {
		return modelStep{call: "Task", args: fmt.Sprintf(`{"description":%q,"prompt":"[job:%s]","subagent_type":"scout","background":false}`, job, job)}
	}
	outside := filepath.Join(t.TempDir(), "notes.txt")
	require.NoError(t, os.WriteFile(outside, []byte("notes"), 0o600))
	read := modelStep{call: "ReadFile", args: fmt.Sprintf(`{"path":%q}`, outside)}
	for name, asks := range map[string][2]modelStep{
		"to read outside the workspace":         {read, read},
		"to run an agent definition just added": {scout("one"), scout("two")},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ls, _ := delegatingSession(t, 0, map[string][]modelStep{
					"main": {delegate("first", true), delegate("second", true)}, "first": {asks[0]}, "second": {asks[1]},
				})
				writeAgentDef(t, filepath.Join(ls.agent.workspace, ".agents", "agents"), "scout", "---\ndescription: new\n---\nS.")
				submitTurn(t, ls, "look into it twice")
				synctest.Sleep(3 * defaultSubagentStallTimeout)
				pending := ls.pendingApprovals()
				require.Len(t, pending, 1)
				_, err := ls.answerApproval(pending[0].Id, serverapi.ApprovalAnswer{Allowed: true, AllowDir: true})
				require.NoError(t, err)
				synctest.Sleep(time.Second)
				awaitTurnsSettled(t, ls)

				require.Empty(t, failedTasks(ls))
				require.GreaterOrEqual(t, len(feedEvents(ls, "subagent_end")), 2)
			})
		})
	}
}

// Calls run at once can each ask, so the clock restarts only with the last answer.
func TestStallHoldsNest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = time.Minute
		ctx, touch, stop := withStallTimeout(t.Context(), budget)
		defer stop()
		releaseFirst, releaseSecond := holdStall(ctx), holdStall(ctx)
		synctest.Sleep(2 * budget)
		touch()
		releaseFirst()
		synctest.Sleep(2 * budget)
		require.NoError(t, ctx.Err())

		releaseSecond()
		synctest.Sleep(budget - time.Second)
		require.NoError(t, ctx.Err())
		synctest.Sleep(2 * time.Second)
		require.ErrorIs(t, context.Cause(ctx), context.DeadlineExceeded)
	})
}

// nestedCalls is what a subagent's nested one does past the budget of the subagent waiting on it.
var nestedCalls = map[string]struct {
	mode    permissions.Mode
	command string
}{
	"to be approved": {permissions.ModeAcceptEdits, "touch touched"},
	"to work":        {permissions.ModeBypass, "sleep 7 && touch touched"},
}

// approvePastBudget answers the nested subagent's prompt once the budget of the subagent waiting on it is over.
func approvePastBudget(t *testing.T, ls *liveSession, mode permissions.Mode, budget time.Duration) {
	t.Helper()
	if mode == permissions.ModeBypass {
		return
	}
	testwait.Within(t, 30*time.Second, "the nested subagent to ask", func() bool { return len(ls.pendingApprovals()) == 1 })
	testwait.Never(t, budget+time.Second, "the prompt is withdrawn", func() bool { return len(ls.pendingApprovals()) == 0 })
	allowTheApproval(t, ls)
}

// A subagent on Claude Code waits, past its stall budget, for one it delegated to.
func TestWorkflowSubagentWaitsForItsNestedOnePastItsStallBudget(t *testing.T) {
	const budget = 5 * time.Second
	for name, tc := range nestedCalls {
		t.Run(name, func(t *testing.T) {
			var parents, middles, leaves atomic.Int32
			rig, ls := workflowRig(t, "claude", func(request workflowRequest) workflowReply {
				if !strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					switch parents.Add(1) {
					case 1:
						return workflowReply{Tool: "Task", Arguments: `{"description":"Deploy","prompt":"[job:middle]","background":false}`}
					case 3:
						id := taskIdPattern.FindStringSubmatch(request.Body)
						return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"go on","background":false}`, id[1])}
					}
					return workflowReply{Text: "noted"}
				}
				if jobPattern.FindStringSubmatch(request.Body)[1] == "leaf" {
					if leaves.Add(1) == 1 {
						return workflowReply{Tool: "Bash", Arguments: fmt.Sprintf(`{"command":%q}`, tc.command)}
					}
					return workflowReply{Text: "touched it"}
				}
				if middles.Add(1) == 2 {
					return workflowReply{Tool: "Task", Arguments: `{"description":"Touch","prompt":"[job:leaf]","background":false}`}
				}
				return workflowReply{Text: "ready"}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				testhome.WriteJSON(t, filepath.Join(rig.home, ".config", "pw", "code.json"), map[string]any{"subagentDepth": 2})
				request.PermissionMode = tc.mode.String()
			})
			_, err := ls.submit(turnPrompt{text: "delegate the deploy", turnId: newTurnId()})
			require.NoError(t, err)
			awaitTurnsSettled(t, ls)
			children := ls.agent.liveSubagents()
			require.Len(t, children, 1)
			children[0].stallTimeout = budget

			_, err = ls.submit(turnPrompt{text: "have it go on", turnId: newTurnId()})
			require.NoError(t, err)
			approvePastBudget(t, ls, tc.mode, budget)
			testwait.Within(t, 30*time.Second, "both subagents to end", func() bool { return len(feedEvents(ls, "subagent_end")) == 3 })
			awaitTurnsSettled(t, ls)
			require.Empty(t, failedTasks(ls))
			require.FileExists(t, filepath.Join(rig.ws, "touched"))
		})
	}
}

// The same on Antigravity, whose tools run under a context of the turn's own.
func TestAntigravitySubagentWaitsForItsNestedOnePastItsStallBudget(t *testing.T) {
	const budget = 2 * time.Second
	for name, tc := range nestedCalls {
		t.Run(name, func(t *testing.T) {
			installAgyTestBinary(t, fakeagy.Script{Rules: []fakeagy.Rule{
				{When: "[job:leaf]", Steps: []fakeagy.Step{{Call: "Bash", Args: json.RawMessage(fmt.Sprintf(`{"command":%q}`, tc.command))}, {Say: "touched it"}}},
				{When: "[job:middle]", Steps: []fakeagy.Step{{Call: "Task", Args: json.RawMessage(`{"description":"Touch","prompt":"[job:leaf]","background":false}`)}, {Say: "had it touched"}}},
			}})
			rig := newClientTestRig(t)
			ls := newAntigravitySession(t, rig, tc.mode.String())
			root := ls.agent
			root.SetSubagentDepthLimit(2)
			child := root.newChildAgent(root, childSpec{taskId: "task-middle", sessionId: NewSessionId(), model: root.Model(), workspace: root.workspace, mode: tc.mode, ceiling: tc.mode, stallTimeout: budget})
			t.Cleanup(func() { child.Close(t.Context()) })

			ended := make(chan error, 1)
			go func() {
				_, err := runChildTurn(root, child, t.Context(), SubagentRequest{ID: "task-middle", Description: "Deploy", Prompt: "[job:middle]"}, taskFromMainMarker, nil)
				ended <- err
			}()
			approvePastBudget(t, ls, tc.mode, budget)
			require.NoError(t, <-ended)
			require.Empty(t, failedTasks(ls))
			require.FileExists(t, filepath.Join(rig.ws, "touched"))
		})
	}
}
