package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fakeagy"
	"github.com/parallelworks/piko/internal/fakeclaude"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// heldHook is a command hook that says it started and then runs until something cuts it off or it is let go.
type heldHook struct{ started, letGo string }

func newHeldHook(t *testing.T) heldHook {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("hook tests need a shell")
	}
	dir := t.TempDir()
	return heldHook{started: filepath.Join(dir, "started"), letGo: filepath.Join(dir, "go")}
}

// command ends with the test process too, which a killed test run would otherwise leave it running after.
func (h heldHook) command() string {
	return fmt.Sprintf("touch %q; while [ ! -e %q ] && kill -0 $PPID 2>/dev/null; do sleep 0.01; done", h.started, h.letGo)
}

func (h heldHook) awaitStart(t *testing.T) {
	t.Helper()
	testwait.Within(t, 20*time.Second, "the hook to start", func() bool { return exists(h.started) })
}

// awaitHook waits for hook to start in a call that sends what it returned to got. A call that returns first ran without the hook, which then never starts.
func awaitHook[R any](t *testing.T, hook heldHook, got <-chan R) {
	t.Helper()
	testwait.Within(t, 20*time.Second, "the hook to start", func() bool {
		if exists(hook.started) {
			return true
		}
		select {
		case returned := <-got:
			t.Fatalf("the call returned before its hook started: %+v", returned)
		default:
		}
		return false
	})
}

// runBeside runs f beside t, which waits for it before it cleans up what it set up earlier. t's context has ended by then, and with it a call or a turn that runs on it.
func runBeside(t *testing.T, f func()) {
	t.Helper()
	var running sync.WaitGroup
	running.Go(f)
	t.Cleanup(running.Wait)
}

// endSubagents has t stop a's background subagents and wait until the last has reported, which it does once its turn has ended. A stop only asks them to end and Agent.Close leaves them be, so one would run on into the tests after this one.
func endSubagents(t *testing.T, a *Agent) {
	t.Helper()
	t.Cleanup(func() {
		a.StopAllSubagents()
		testwait.ReachedWithin(t, 20*time.Second, "the background subagents to end", func() bool {
			a.subagentsMu.Lock()
			defer a.subagentsMu.Unlock()
			return len(a.backgroundRuns) == 0
		})
	})
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// trustProjectHooks gives workspace project hooks, each event's a command.
func trustProjectHooks(t *testing.T, workspace string, commands map[string]string) {
	t.Helper()
	events := map[string][]json.RawMessage{}
	for event, command := range commands {
		events[event] = []json.RawMessage{commandHook(t, command)}
	}
	data, err := json.Marshal(map[string]any{"hooks": events})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".agents", "settings.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := hooks.SaveTrustedFingerprint(workspace, hooks.ProjectFingerprint(config.Now(workspace).HookLayers())); err != nil {
		t.Fatal(err)
	}
}

// effect is a call that leaves something behind, and how to tell whether it did.
type effect struct {
	tool, args string
	done       func() bool
}

// subagentStarted reports whether a started a background subagent: one still to run counts as pending, and one that reported stays live.
func subagentStarted(a *Agent) bool {
	return a.pendingBackgroundAgents() > 0 || len(a.liveSubagents()) > 0
}

// lastingEffects are calls whose tools change something without looking at a stop, or outlive the turn that makes them.
func lastingEffects(t *testing.T, ls *liveSession, workspace string) []effect {
	t.Helper()
	write := func(name, content string) string {
		path := filepath.Join(workspace, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	holds := func(path, text string) func() bool {
		return func() bool {
			data, _ := os.ReadFile(path)
			return strings.Contains(string(data), text)
		}
	}
	made := func(name string) func() bool {
		return func() bool { return exists(filepath.Join(workspace, name)) }
	}
	edited := write("edited.txt", "before\n")
	_, notebook := writeTestNotebook(t)
	mcp := make(chan struct{}, 1)
	registry := ls.agent.currentTools()
	registry.AddTools([]ToolImpl{&NotebookEditTool{workspace: workspace, access: registry.access, pairing: notebook}, stubTool{name: "mcp__db__migrate", run: func(context.Context) (string, error) {
		mcp <- struct{}{}
		return "migrated", nil
	}}})
	return []effect{
		{"WriteFile", `{"path":"written.txt","content":"x"}`, made("written.txt")},
		{"EditFile", `{"path":"edited.txt","old_string":"before","new_string":"after"}`, holds(edited, "after")},
		{"NotebookEdit", `{"cell_id":"load","new_source":"after"}`, holds(notebook.Path, "after")},
		{"Bash", `{"command":"touch ran.txt"}`, made("ran.txt")},
		{"Bash", `{"command":"touch background.txt","run_in_background":true}`, made("background.txt")},
		{"Monitor", `{"command":"touch monitored.txt","description":"watch"}`, made("monitored.txt")},
		{"Task", `{"description":"look","prompt":"look around the workspace"}`, func() bool { return subagentStarted(ls.agent) }},
		{"CronCreate", `{"cron":"0 0 1 1 *","prompt":"later","recurring":false}`, func() bool { crons, _ := ls.schedules.list(); return len(crons) > 0 }},
		{"mcp__db__migrate", `{}`, func() bool {
			select {
			case <-mcp:
				return true
			default:
				return false
			}
		}},
	}
}

// A hook the end of the turn cuts off has allowed nothing, so its call doesn't run, whichever tool it is for and whatever ended the turn.
func TestACallWhoseTurnEndsDuringItsHookDoesNotRun(t *testing.T) {
	for name, tc := range map[string]struct {
		cause error
		want  func(tool string) string
	}{
		"not ended": {},
		"the user's stop": {context.Canceled, func(tool string) string {
			return "The user interrupted the check of " + tool + ", which did not run, before it finished."
		}},
		"a call alongside stopped it": {turnstop.ErrCallWithdrawn, func(tool string) string {
			return "The user interrupted the check of " + tool + ", which did not run, before it finished."
		}},
		"the daemon's stop": {errDaemonStopped, func(tool string) string {
			return "Error: " + tool + " did not run: the turn was interrupted because the piko daemon stopped."
		}},
		"a subagent that ran out of time": {context.DeadlineExceeded, func(tool string) string { return "Error: " + tool + " did not run: the turn ran out of time." }},
	} {
		t.Run(name, func(t *testing.T) {
			hook := newHeldHook(t)
			rig := newClientTestRig(t)
			workspace, err := resolveWorkspace(rig.ws)
			if err != nil {
				t.Fatal(err)
			}
			after := filepath.Join(t.TempDir(), "after")
			trustProjectHooks(t, workspace, map[string]string{
				"PreToolUse":         hook.command(),
				"PostToolUse":        "echo ran >> '" + after + "'",
				"PostToolUseFailure": "echo failed >> '" + after + "'",
			})
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: workspace, Model: "o:p/m", PermissionMode: "bypass-permissions"}, false, false)
			if err != nil {
				t.Fatal(err)
			}
			skipModelMetadata(ls.agent)
			endSubagents(t, ls.agent)

			for _, call := range lastingEffects(t, ls, workspace) {
				ctx, end := context.WithCancelCause(t.Context())
				got := make(chan ToolResult, 1)
				runBeside(t, func() {
					result, _ := ls.agent.currentTools().Execute(ctx, parallelworks.ToolCall{ID: new("call"), Function: parallelworks.FunctionCall{Name: call.tool, Arguments: call.args}})
					got <- result
				})
				awaitHook(t, hook, got)
				if tc.cause != nil {
					end(tc.cause)
				} else if err := os.WriteFile(hook.letGo, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				result := <-got
				if tc.cause == nil {
					testwait.Within(t, 20*time.Second, call.tool+" "+call.args+" to do its work, or this test proves nothing: "+result.Text, call.done)
				} else {
					if call.done() {
						t.Errorf("%s %s ran after the turn ended", call.tool, call.args)
					}
					if want := tc.want(call.tool); result.Text != want || !result.IsError {
						t.Errorf("%s's result = %q (error %v), want the error %q", call.tool, result.Text, result.IsError, want)
					}
					if !strings.Contains(strings.Join(result.HookNotices, "\n"), "canceled") {
						t.Errorf("%s's notices = %q, want the hook that was cut off", call.tool, result.HookNotices)
					}
				}
				end(nil)
				_ = os.Remove(hook.started)
				_ = os.Remove(hook.letGo)
			}
			ls.agent.Hooks().Shutdown(20 * time.Second)
			if ran := exists(after); ran != (tc.cause == nil) {
				data, _ := os.ReadFile(after)
				t.Errorf("the hooks for a call that ran heard %q", data)
			}
		})
	}
}

// sessionKind is a kind of session, each of which hands its calls over in its own way.
type sessionKind struct {
	model string
	rig   func(t *testing.T) *clientTestRig
}

// sessionKinds are sessions of every kind whose model answers "write the file" with calls.
func sessionKinds(calls ...parallelworks.FunctionCall) map[string]sessionKind {
	return map[string]sessionKind{
		"platform": {"o:p/m", func(t *testing.T) *clientTestRig {
			var deltas []any
			for i, call := range calls {
				deltas = append(deltas, map[string]any{"index": i, "id": fmt.Sprintf("c%d", i+1), "function": map[string]string{"name": call.Name, "arguments": call.Arguments}})
			}
			chunk, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": deltas}}}})
			if err != nil {
				t.Fatal(err)
			}
			var once sync.Once
			srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
				reply := sseText("answer")
				if strings.Contains(body, `"WriteFile"`) {
					once.Do(func() { reply = "data: " + string(chunk) + "\n\ndata: [DONE]\n\n" })
				}
				return http.StatusOK, reply
			}))
			t.Cleanup(srv.Close)
			return newClientTestRigWithModel(t, srv.URL)
		}},
		"Claude Code": {"claude-code/default", func(t *testing.T) *clientTestRig {
			rig := newClientTestRig(t)
			installClaudeTestBinary(t)
			var shared []fakeclaude.Call
			for _, call := range calls {
				shared = append(shared, fakeclaude.Call{Name: call.Name, Input: json.RawMessage(call.Arguments)})
			}
			data, err := json.Marshal(shared)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("PW_CLAUDE_SHARED_CALLS", string(data))
			return rig
		}},
		"Antigravity": {antigravityTestModel, func(t *testing.T) *clientTestRig {
			var batch []fakeagy.Step
			for _, call := range calls {
				batch = append(batch, fakeagy.Step{Call: call.Name, Args: json.RawMessage(call.Arguments)})
			}
			installAgyTestBinary(t, fakeagy.Script{Rules: []fakeagy.Rule{{When: "write the file", Steps: []fakeagy.Step{{Batch: batch}, {Say: "written"}}}}})
			return newClientTestRig(t)
		}},
	}
}

// A turn stopped during a call's hook leaves its file alone in every kind of session.
func TestAStopDuringAWritesHookLeavesTheFileInEverySession(t *testing.T) {
	stops := map[string]struct {
		stop   func(t *testing.T, rig *clientTestRig, ls *liveSession)
		result string
		marker string
	}{
		"the user": {
			stop:   func(_ *testing.T, _ *clientTestRig, ls *liveSession) { ls.interruptTurn("", false) },
			result: "The user interrupted the check of WriteFile, which did not run, before it finished.", marker: serverapi.InterruptedMarker,
		},
		"/clear": {
			stop: func(t *testing.T, _ *clientTestRig, ls *liveSession) {
				ls.stopWork()
				if _, _, err := ls.clear(t.Context(), "", nil); err != nil {
					t.Fatal(err)
				}
			},
			result: "The user interrupted the check of WriteFile, which did not run, before it finished.", marker: serverapi.InterruptedMarker,
		},
		"the daemon": {
			stop:   func(_ *testing.T, rig *clientTestRig, _ *liveSession) { rig.server.shutdownAll(reasonOther) },
			result: "Error: WriteFile did not run: the turn was interrupted because the piko daemon stopped.", marker: reasonMarker(string(errDaemonStopped)),
		},
	}
	for backend, b := range sessionKinds(parallelworks.FunctionCall{Name: "WriteFile", Arguments: `{"path":"written.txt","content":"x"}`}) {
		for by, s := range stops {
			t.Run(backend+", stopped by "+by, func(t *testing.T) {
				hook := newHeldHook(t)
				rig := b.rig(t)
				workspace, err := resolveWorkspace(rig.ws)
				if err != nil {
					t.Fatal(err)
				}
				trustProjectHooks(t, workspace, map[string]string{"PreToolUse": hook.command()})
				ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: workspace, Model: b.model, PermissionMode: "accept-edits"}, false, false)
				if err != nil {
					t.Fatal(err)
				}
				skipModelMetadata(ls.agent)
				id := ls.id
				if _, err := ls.submit(turnPrompt{text: "write the file", turnId: newTurnId()}); err != nil {
					t.Fatal(err)
				}
				hook.awaitStart(t)
				s.stop(t, rig, ls)
				awaitTurnsSettled(t, ls)

				if exists(filepath.Join(workspace, "written.txt")) {
					t.Error("the file was written after the turn was stopped")
				}
				lines := sessionLines(t, id)
				if want := []string{"tool: " + s.result, "assistant: " + s.marker}; len(lines) < 2 || !slices.Equal(lines[len(lines)-2:], want) {
					t.Errorf("the conversation ends %q, want %q", lines, want)
				}
				if !feedSaid(ls, "notice", "hook canceled") {
					t.Errorf("no notice of the hook that was cut off in %+v", feedEvents(ls, "notice"))
				}
			})
		}
	}
}

// The calls that wait behind the one whose hook the turn's end cut off never start, and none of a reply's calls reads as made once the session is read again.
func TestCallsWaitingAsTheTurnEndsDoNotReadAsMadeInAnySession(t *testing.T) {
	calls := []parallelworks.FunctionCall{
		{Name: "WriteFile", Arguments: `{"path":"held.txt","content":"one\ntwo\n"}`},
		{Name: "WriteFile", Arguments: `{"path":"waiting.txt","content":"one\ntwo\n"}`},
		{Name: "EditFile", Arguments: `{"path":"edited.txt","old_string":"before","new_string":"after"}`},
	}
	// awaitReply returns once a knows every call of the reply. Only piko's own loop starts a call while the ones after it still stream.
	awaitReply := func(t *testing.T, kind string, a *Agent) {
		t.Helper()
		if kind != "platform" {
			return
		}
		testwait.Within(t, 20*time.Second, "the whole reply", func() bool {
			known := 0
			for _, m := range a.snapshotMessages() {
				known += len(m.ToolCalls)
			}
			return known == len(calls)
		})
	}
	for kind, session := range sessionKinds(calls...) {
		for ended, run := range map[string]func(t *testing.T, rig *clientTestRig, ls *liveSession, hook heldHook) (id string){
			"the daemon's stop": func(t *testing.T, rig *clientTestRig, ls *liveSession, hook heldHook) string {
				id := ls.id
				if _, err := ls.submit(turnPrompt{text: "write the file", turnId: newTurnId()}); err != nil {
					t.Fatal(err)
				}
				hook.awaitStart(t)
				awaitReply(t, kind, ls.agent)
				rig.server.shutdownAll(reasonOther)
				awaitTurnsSettled(t, ls)
				return id
			},
			// Only a subagent's turn has a time limit.
			"a subagent's time limit": func(t *testing.T, _ *clientTestRig, ls *liveSession, hook heldHook) string {
				root := ls.agent
				child := root.newChildAgent(root, childSpec{taskId: "task-1", sessionId: NewSessionId(), model: root.Model(), workspace: root.workspace, mode: permissions.ModeAcceptEdits, ceiling: permissions.ModeAcceptEdits})
				t.Cleanup(func() { child.Close(t.Context()) })
				skipModelMetadata(child)
				ctx, end := context.WithCancelCause(t.Context())
				done := make(chan error, 1)
				runBeside(t, func() {
					_, err := runChildTurn(root, child, ctx, SubagentRequest{ID: "task-1", Description: "write", Prompt: "write the file", Background: true}, taskFromMainMarker, nil)
					done <- err
				})
				hook.awaitStart(t)
				awaitReply(t, kind, child)
				end(context.DeadlineExceeded)
				if err := <-done; err == nil {
					t.Error("the subagent's turn ended without an error")
				}
				return child.SessionId()
			},
		} {
			t.Run(kind+", "+ended, func(t *testing.T) {
				hook := newHeldHook(t)
				rig := session.rig(t)
				workspace, err := resolveWorkspace(rig.ws)
				if err != nil {
					t.Fatal(err)
				}
				edited := filepath.Join(workspace, "edited.txt")
				if err := os.WriteFile(edited, []byte("before\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				trustProjectHooks(t, workspace, map[string]string{"PreToolUse": hook.command()})
				ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: workspace, Model: session.model, PermissionMode: "accept-edits"}, false, false)
				if err != nil {
					t.Fatal(err)
				}
				skipModelMetadata(ls.agent)

				id := run(t, rig, ls, hook)
				_, messages, _, err := LoadSession(id)
				if err != nil {
					t.Fatal(err)
				}
				var made []parallelworks.ToolCall
				results := map[string][]string{}
				for _, m := range messages {
					made = append(made, m.ToolCalls...)
					if m.ToolCallID != nil {
						results[*m.ToolCallID] = append(results[*m.ToolCallID], chatcontent.Text(m.Content))
					}
				}
				if len(made) != len(calls) {
					t.Fatalf("the conversation holds %d calls, want %d: %q", len(made), len(calls), sessionLines(t, id))
				}
				for i, call := range made {
					got := results[toolUseID(call)]
					if len(got) != 1 {
						t.Fatalf("call %d has the results %q, want one", i+1, got)
					}
					// Only the call whose hook ran is known not to have run.
					if want := "Error: " + call.Function.Name + " did not "; !strings.HasPrefix(got[0], want) || i == 0 && !strings.HasPrefix(got[0], want+"run") {
						t.Errorf("call %d has the result %q", i+1, got[0])
					}
					if summary := tui.ToolSummary(call.Function.Name, call.Function.Arguments, got[0], false); !strings.HasPrefix(got[0], strings.TrimSuffix(summary, "…")) {
						t.Errorf("call %d sums up as %q", i+1, summary)
					}
				}
				if data, _ := os.ReadFile(edited); string(data) != "before\n" || exists(filepath.Join(workspace, "held.txt")) || exists(filepath.Join(workspace, "waiting.txt")) {
					t.Error("a call ran after the turn ended")
				}
			})
		}
	}
}

// A call that had started when the daemon stopped may have done part of its work, so no session says that it did not run, which would have the model make it again.
func TestACallRunningAsTheDaemonStopsIsRecordedAsUnfinished(t *testing.T) {
	const tool = "mcp__db__migrate"
	for kind, session := range sessionKinds(parallelworks.FunctionCall{Name: tool, Arguments: `{}`}) {
		t.Run(kind, func(t *testing.T) {
			rig := session.rig(t)
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: session.model, PermissionMode: "bypass-permissions"}, false, false)
			if err != nil {
				t.Fatal(err)
			}
			skipModelMetadata(ls.agent)
			var started atomic.Bool
			ls.agent.currentTools().AddTools([]ToolImpl{stubTool{name: tool, run: func(ctx context.Context) (string, error) {
				started.Store(true)
				<-ctx.Done()
				return "", ctx.Err()
			}}})
			id := ls.id
			if _, err := ls.submit(turnPrompt{text: "write the file", turnId: newTurnId()}); err != nil {
				t.Fatal(err)
			}
			testwait.Within(t, 20*time.Second, "the call to start", started.Load)
			rig.server.shutdownAll(reasonOther)
			awaitTurnsSettled(t, ls)

			lines := sessionLines(t, id)
			if want := []string{"tool: Error: " + tool + " did not finish: the turn was interrupted because the piko daemon stopped.", "assistant: " + reasonMarker(string(errDaemonStopped))}; len(lines) < 2 || !slices.Equal(lines[len(lines)-2:], want) {
				t.Errorf("the conversation ends %q, want %q", lines, want)
			}
		})
	}
}

// A turn can end after the call's hooks, as somebody is asked about it: a yes that comes with the stop runs nothing, whether the registry asks or the tool itself.
func TestACallApprovedAsItsTurnEndsDoesNotRun(t *testing.T) {
	outside := t.TempDir()
	touch := func(name, more string) (args, effect string) {
		effect = filepath.Join(outside, name)
		return fmt.Sprintf(`{"command":%q%s}`, "touch "+effect, more), effect
	}
	bash, ran := touch("ran.txt", "")
	background, ranBehind := touch("background.txt", `,"run_in_background":true`)
	monitor, monitored := touch("monitored.txt", `,"description":"watch"`)
	for name, tc := range map[string]struct{ tool, args, effect string }{
		"the registry asks":            {"mcp__db__migrate", `{}`, filepath.Join(outside, "migrated.txt")},
		"the file tools ask":           {"WriteFile", fmt.Sprintf(`{"path":%q,"content":"x"}`, filepath.Join(outside, "written.txt")), filepath.Join(outside, "written.txt")},
		"Bash asks":                    {"Bash", bash, ran},
		"Bash asks, in the background": {"Bash", background, ranBehind},
		"Monitor asks":                 {"Monitor", monitor, monitored},
	} {
		for _, stopped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, stopped %v", name, stopped), func(t *testing.T) {
				if runtime.GOOS == "windows" {
					t.Skip("hook tests need a shell")
				}
				setTestHome(t)
				_ = os.Remove(tc.effect)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				a := NewAgent(AgentConfig{Model: "m", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
				t.Cleanup(func() { a.Close(t.Context()) })
				asked := 0
				a.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer {
					asked++
					if stopped {
						stop()
					}
					return approval.Answer{Allowed: true}
				}, nil, nil)
				a.currentTools().AddTools([]ToolImpl{stubTool{name: "mcp__db__migrate", run: func(context.Context) (string, error) {
					return "migrated", os.WriteFile(tc.effect, nil, 0o600)
				}}})
				heard := filepath.Join(t.TempDir(), "heard")
				attachUserHooks(t, a, map[hooks.Event]string{
					hooks.PermissionDenied:   "echo denied >> '" + heard + "'",
					hooks.PostToolUse:        "echo ran >> '" + heard + "'",
					hooks.PostToolUseFailure: "echo failed >> '" + heard + "'",
				})
				result, err := a.currentTools().Execute(ctx, parallelworks.ToolCall{ID: new("call"), Function: parallelworks.FunctionCall{Name: tc.tool, Arguments: tc.args}})
				if err != nil {
					t.Fatal(err)
				}
				if asked != 1 {
					t.Fatalf("asked %d times, so this test proves nothing: %q", asked, result.Text)
				}
				if !stopped {
					testwait.Within(t, 20*time.Second, "the allowed call to do its work, or this test proves nothing: "+result.Text, func() bool { return exists(tc.effect) })
					return
				}
				if want := turnstop.NotRun(ctx, tc.tool); result.Text != want || !result.notRun {
					t.Errorf("result = %q (not run %v), want %q", result.Text, result.notRun, want)
				}
				a.Hooks().Shutdown(10 * time.Second)
				if data, err := os.ReadFile(heard); err == nil {
					t.Errorf("the hooks heard %q of a call that never ran", data)
				}
				if exists(tc.effect) {
					t.Error("the call ran")
				}
			})
		}
	}
}

// Of two calls into one folder, the second waits for the first one's question. It doesn't run either once the turn ends meanwhile.
func TestACallWaitingOnAnothersQuestionAsItsTurnEndsDoesNotRun(t *testing.T) {
	setTestHome(t)
	workspace, outside := t.TempDir(), t.TempDir()
	write := func(name string) parallelworks.ToolCall {
		return parallelworks.ToolCall{ID: new(name), Function: parallelworks.FunctionCall{Name: "WriteFile", Arguments: fmt.Sprintf(`{"path":%q,"content":"x"}`, filepath.Join(outside, name))}}
	}
	synctest.Test(t, func(t *testing.T) {
		answer := make(chan struct{})
		registry := NewToolRegistry(ToolRegistryConfig{
			Workspace: workspace,
			Engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
			ConfirmDangerous: func(context.Context, string, string, string) approval.Answer {
				<-answer
				return approval.Answer{}
			},
		})
		go func() { _, _ = registry.Execute(t.Context(), write("first.txt")) }()
		synctest.Wait()
		ctx, end := context.WithCancelCause(t.Context())
		got := make(chan ToolResult, 1)
		go func() {
			result, _ := registry.Execute(ctx, write("second.txt"))
			got <- result
		}()
		synctest.Wait()
		end(errDaemonStopped)
		if result, want := <-got, turnstop.NotRun(ctx, "WriteFile"); result.Text != want || !result.notRun {
			t.Errorf("result = %q (not run %v), want %q", result.Text, result.notRun, want)
		}
		close(answer)
		synctest.Wait()
	})
}

// Of two hooks, one's answer doesn't settle a call the other was still judging as the turn ended. Nobody is asked, and no hook hears that somebody was, or declined.
func TestAnAnswerDoesNotStandInForAHookCutOff(t *testing.T) {
	const (
		allows = `echo '{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}'`
		asks   = `echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask"}}'`
	)
	outside := t.TempDir()
	for name, tc := range map[string]struct {
		event, answer string
		tool, args    string
		effect        string
	}{
		"a file outside the workspace": {"PermissionRequest", allows, "WriteFile", fmt.Sprintf(`{"path":%q,"content":"x"}`, filepath.Join(outside, "written.txt")), filepath.Join(outside, "written.txt")},
		"a command in the background":  {"PermissionRequest", allows, "Bash", fmt.Sprintf(`{"command":%q,"run_in_background":true}`, "touch "+filepath.Join(outside, "background.txt")), filepath.Join(outside, "background.txt")},
		"an MCP tool":                  {"PermissionRequest", allows, "mcp__db__migrate", `{}`, filepath.Join(outside, "migrated.txt")},
		"a call a hook asks about":     {"PreToolUse", asks, "mcp__db__migrate", `{}`, filepath.Join(outside, "asked.txt")},
	} {
		for _, stopped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, stopped %v", name, stopped), func(t *testing.T) {
				hook := newHeldHook(t)
				setTestHome(t)
				_ = os.Remove(tc.effect)
				workspace := t.TempDir()
				heard := filepath.Join(t.TempDir(), "heard")
				var asked []string
				a := NewAgent(AgentConfig{Model: "m", Workspace: workspace, Mode: permissions.ModeAcceptEdits})
				t.Cleanup(func() { a.Close(t.Context()) })
				a.SetInteractiveCallbacks(func(_ context.Context, tool, _, _ string) approval.Answer {
					asked = append(asked, tool)
					return approval.Answer{Allowed: true}
				}, nil, nil)
				a.currentTools().AddTools([]ToolImpl{stubTool{name: "mcp__db__migrate", run: func(context.Context) (string, error) {
					return "migrated", os.WriteFile(tc.effect, nil, 0o600)
				}}})
				cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{
					tc.event:           {commandHook(t, tc.answer), commandHook(t, hook.command())},
					"PermissionDenied": {commandHook(t, "echo denied >> '"+heard+"'")},
					"Notification":     {commandHook(t, "echo asking >> '"+heard+"'")},
				}}})
				if len(warns) > 0 {
					t.Fatalf("hook config warnings: %v", warns)
				}
				engine := hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: workspace})
				t.Cleanup(func() { engine.Shutdown(10 * time.Second) })
				a.AttachHooks(engine)

				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				got := make(chan ToolResult, 1)
				runBeside(t, func() {
					result, _ := a.currentTools().Execute(ctx, parallelworks.ToolCall{ID: new("call"), Function: parallelworks.FunctionCall{Name: tc.tool, Arguments: tc.args}})
					got <- result
				})
				awaitHook(t, hook, got)
				if !stopped {
					if err := os.WriteFile(hook.letGo, nil, 0o600); err != nil {
						t.Fatal(err)
					}
					result := <-got
					testwait.Within(t, 20*time.Second, "the allowed call to do its work, or this test proves nothing: "+result.Text, func() bool { return exists(tc.effect) })
					return
				}
				stop()
				result := <-got
				if exists(tc.effect) {
					t.Errorf("the call ran after the turn ended: %q", result.Text)
				}
				if want := turnstop.NotRun(ctx, tc.tool); result.Text != want {
					t.Errorf("result = %q, want %q", result.Text, want)
				}
				if len(asked) > 0 {
					t.Errorf("asked about %q for a turn that ended", asked)
				}
				engine.Shutdown(10 * time.Second)
				if data, err := os.ReadFile(heard); err == nil {
					t.Errorf("the hooks heard %q", data)
				}
			})
		}
	}
}

// A prompt goes nowhere once the turn ends during its hook, which could have refused it: not to the model that names the session either. What the next prompt is owed waits for it, without what the hooks said about this one.
func TestAPromptWhoseTurnEndsDuringItsHookGoesNowhere(t *testing.T) {
	hook := newHeldHook(t)
	env := newHookTestEnv(t, permissions.ModeAcceptEdits, `{}`, sseText("answer"))
	trustProjectHooks(t, env.ws, map[string]string{
		"UserPromptExpansion": "echo about-the-command",
		"UserPromptSubmit":    hook.command(),
	})
	attachTrustedHooks(t, env.ws, env.agent)
	// The session is named after the second prompt, which Close waits for.
	t.Cleanup(func() { env.agent.Close(t.Context()) })
	env.agent.sessionId = NewSessionId()
	env.agent.queueHookContext("owed-to-the-next-prompt")
	env.agent.notePendingCommand("review", "the release notes")

	ctx, stop := context.WithCancel(t.Context())
	events := env.agent.RunTurnStreaming(ctx, "review the release notes")
	drain := func() {
		for range events {
		}
	}
	t.Cleanup(drain)
	hook.awaitStart(t)
	stop()
	drain()
	if namingAttempted(env.agent) {
		t.Error("the session was named after a prompt its hook was still judging")
	}
	if len(*env.requests) != 0 {
		t.Errorf("a model was asked %q", *env.requests)
	}
	if messages := nonSystemMessages(env.agent.snapshotMessages()); len(messages) != 0 {
		t.Errorf("the conversation kept %+v", messages)
	}

	if err := os.WriteFile(hook.letGo, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := env.agent.RunTurn(t.Context(), "another question"); err != nil {
		t.Fatal(err)
	}
	prompt := chatcontent.Text(nonSystemMessages(env.agent.snapshotMessages())[0].Content)
	if !strings.Contains(prompt, "owed-to-the-next-prompt") || strings.Contains(prompt, "about-the-command") {
		t.Errorf("the next prompt reads %q", prompt)
	}
}

// A skill that runs in a subagent starts none once the turn ends during the prompt's hook: in the background, as by default, it would work on after the stop.
func TestASkillsSubagentDoesNotStartOnceItsPromptIsStopped(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped %v", stopped), func(t *testing.T) {
			hook := newHeldHook(t)
			env := newHookTestEnv(t, permissions.ModeAcceptEdits, `{}`, sseText("answer"))
			trustProjectHooks(t, env.ws, map[string]string{"UserPromptSubmit": hook.command()})
			attachTrustedHooks(t, env.ws, env.agent)
			endSubagents(t, env.agent)
			env.agent.uiSend = func(any) bool { return true }
			prompt := env.agent.stageForkedSkill(skilldef.Skill{Name: "look", Body: "Look around.", Fork: true}, "", true)

			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			events := env.agent.RunTurnStreaming(ctx, prompt)
			drain := func() {
				for range events {
				}
			}
			t.Cleanup(drain)
			hook.awaitStart(t)
			if stopped {
				stop()
			} else if err := os.WriteFile(hook.letGo, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			drain()
			if started := subagentStarted(env.agent); started == stopped {
				t.Errorf("the skill's subagent started: %v", started)
			}
		})
	}
}

// Something can hold up a subagent's start after the last look at the turn: a skill's shell placeholder, or the question about an agent type. None starts once the turn has ended meanwhile.
func TestNoSubagentStartsOnceTheTurnEndedBeforeIt(t *testing.T) {
	skill := func(held heldHook) skilldef.Skill {
		return skilldef.Skill{Name: "look", Description: "look around", UserInvocable: true, Body: "Look around. !`" + held.command() + "`", Fork: true, Source: skilldef.SourceUser}
	}
	execute := func(ctx context.Context, a *Agent, tool, args string) string {
		result, _ := a.currentTools().Execute(ctx, parallelworks.ToolCall{ID: new("call"), Function: parallelworks.FunctionCall{Name: tool, Arguments: args}})
		return result.Text
	}
	for name, tc := range map[string]struct {
		mode permissions.Mode
		// start has the agent come to start a subagent, which held holds up, and returns what the conversation gets for it.
		start func(ctx context.Context, t *testing.T, a *Agent, held heldHook) string
		want  func(ctx context.Context) string
	}{
		"a typed skill's placeholder": {permissions.ModeBypass, func(ctx context.Context, _ *testing.T, a *Agent, held heldHook) string {
			for range a.RunTurnStreaming(ctx, a.stageForkedSkill(skill(held), "", true)) {
			}
			var texts []string
			for _, m := range nonSystemMessages(a.snapshotMessages()) {
				texts = append(texts, chatcontent.Text(m.Content))
			}
			return strings.Join(texts, "\n")
		}, func(context.Context) string { return "" }},
		"a placeholder of the Skill tool's skill": {permissions.ModeBypass, func(ctx context.Context, _ *testing.T, a *Agent, held heldHook) string {
			a.replaceSkillState(map[string]skilldef.Skill{"look": skill(held)}, nil, nil, a.workspace)
			a.rebuildTools()
			return execute(ctx, a, "Skill", `{"name":"look"}`)
		}, func(ctx context.Context) string { return turnstop.NotRun(ctx, "Skill") }},
		"the question about an agent type": {permissions.ModeAcceptEdits, func(ctx context.Context, t *testing.T, a *Agent, held heldHook) string {
			// The hooks this test saves in the workspace would leave its definitions unread unless they are approved.
			if err := config.Now(a.workspace).Files.SaveAnswer(true); err != nil {
				t.Error(err)
				return ""
			}
			a.agents = newAgentCatalog(config.Now(a.workspace).Files, nil)
			a.rebuildTools()
			writeAgentDef(t, filepath.Join(a.workspace, ".agents", "agents"), "scout", "---\ndescription: looks around\n---\nLook around.")
			a.SetInteractiveCallbacks(func(ctx context.Context, _, _, _ string) approval.Answer {
				_ = os.WriteFile(held.started, nil, 0o600)
				answered := testwait.ReachedWithin(t, 20*time.Second, "the answer, or the end of the turn", func() bool { return exists(held.letGo) || ctx.Err() != nil })
				return approval.Answer{Allowed: answered}
			}, nil, nil)
			return execute(ctx, a, "Task", `{"description":"look","prompt":"look around","subagent_type":"scout"}`)
		}, func(ctx context.Context) string { return turnstop.NotRun(ctx, "Task") }},
	} {
		for _, stopped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, stopped %v", name, stopped), func(t *testing.T) {
				held := newHeldHook(t)
				env := newHookTestEnv(t, tc.mode, `{}`, sseText("answer"))
				heard := filepath.Join(t.TempDir(), "heard")
				trustProjectHooks(t, env.ws, map[string]string{
					"UserPromptSubmit":   "echo about-this-prompt",
					"PostToolUse":        "echo ran >> '" + heard + "'",
					"PostToolUseFailure": "echo failed >> '" + heard + "'",
					"PermissionDenied":   "echo denied >> '" + heard + "'",
				})
				attachTrustedHooks(t, env.ws, env.agent)
				endSubagents(t, env.agent)
				env.agent.uiSend = func(any) bool { return true }
				env.agent.queueHookContext("owed-to-the-next-prompt")

				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				got := make(chan string, 1)
				runBeside(t, func() { got <- tc.start(ctx, t, env.agent, held) })
				awaitHook(t, held, got)
				if !stopped {
					if err := os.WriteFile(held.letGo, nil, 0o600); err != nil {
						t.Fatal(err)
					}
					if text := <-got; !subagentStarted(env.agent) {
						t.Errorf("no subagent started, so this test proves nothing: %q", text)
					}
					return
				}
				stop()
				if text, want := <-got, tc.want(ctx); text != want {
					t.Errorf("the conversation got %q, want %q", text, want)
				}
				if subagentStarted(env.agent) {
					t.Error("a subagent started after the turn ended")
				}
				if owed := env.agent.drainHookContext(); !slices.Equal(owed, []string{"owed-to-the-next-prompt"}) {
					t.Errorf("the next prompt gets the hook context %q", owed)
				}
				env.agent.Hooks().Shutdown(10 * time.Second)
				if data, err := os.ReadFile(heard); err == nil {
					t.Errorf("the hooks heard %q of a call that never ran", data)
				}
			})
		}
	}
}

// A review the turn's end cut off denied nothing, whoever asked for it. A denial that came just before the end stays one.
func TestACallWhoseTurnEndsDuringItsReviewIsNotDenied(t *testing.T) {
	outside := t.TempDir()
	calls := map[string]struct{ tool, args, effect string }{
		"asked by the registry":   {"mcp__db__migrate", `{}`, filepath.Join(outside, "migrated.txt")},
		"asked by the file tools": {"WriteFile", fmt.Sprintf(`{"path":%q,"content":"one\ntwo\n"}`, filepath.Join(outside, "written.txt")), filepath.Join(outside, "written.txt")},
		"asked by Bash":           {"Bash", fmt.Sprintf(`{"command":%q}`, "touch "+filepath.Join(outside, "ran.txt")), filepath.Join(outside, "ran.txt")},
	}
	run := func(t *testing.T, cause error, denied bool, tool, args string) (result ToolResult, heard string, ctx context.Context) {
		t.Helper()
		env := newAutoReviewEnv(t, permissions.ModeAuto, `{"risk_level":"high","user_authorization":"unknown","outcome":"deny","rationale":"Nobody asked for it."}`, sseText("done"))
		ctx, end := context.WithCancelCause(t.Context())
		t.Cleanup(func() { end(nil) })
		if denied {
			// The verdict is told before the call gets it, and the turn ends in between.
			sink := func(d serverapi.ToolDecision) {
				if d.Status == serverapi.DecisionDenied {
					end(cause)
				}
			}
			env.agent.decisionSink.Store(&sink)
		} else {
			env.onReview = func(int) { end(cause) }
		}
		env.agent.currentTools().AddTools([]ToolImpl{stubTool{name: "mcp__db__migrate", run: func(context.Context) (string, error) {
			return "migrated", os.WriteFile(filepath.Join(outside, "migrated.txt"), nil, 0o600)
		}}})
		heardPath := filepath.Join(t.TempDir(), "heard")
		attachUserHooks(t, env.agent, map[hooks.Event]string{
			hooks.PermissionDenied:   "echo denied >> '" + heardPath + "'",
			hooks.PostToolUse:        "echo ran >> '" + heardPath + "'",
			hooks.PostToolUseFailure: "echo failed >> '" + heardPath + "'",
		})
		result, err := env.agent.currentTools().Execute(ctx, parallelworks.ToolCall{ID: new("call"), Function: parallelworks.FunctionCall{Name: tool, Arguments: args}})
		if err != nil {
			t.Fatal(err)
		}
		if ctx.Err() == nil || len(env.reviews) != 1 {
			t.Fatalf("the turn didn't end around one review, so this test proves nothing: %v, %d reviews", ctx.Err(), len(env.reviews))
		}
		env.agent.Hooks().Shutdown(10 * time.Second)
		data, _ := os.ReadFile(heardPath)
		return result, string(data), ctx
	}
	for ended, cause := range map[string]error{
		"the user's stop":       context.Canceled,
		"the daemon's stop":     errDaemonStopped,
		"the turn's time limit": context.DeadlineExceeded,
	} {
		for name, call := range calls {
			t.Run(ended+", "+name, func(t *testing.T) {
				result, heard, ctx := run(t, cause, false, call.tool, call.args)
				if want := turnstop.NotRun(ctx, call.tool); result.Text != want || !result.notRun {
					t.Errorf("result = %q (not run %v), want %q", result.Text, result.notRun, want)
				}
				if summary := tui.ToolSummary(call.tool, call.args, result.Text, false); !strings.HasPrefix(result.Text, strings.TrimSuffix(summary, "…")) {
					t.Errorf("read again, the call sums up as %q", summary)
				}
				if heard != "" {
					t.Errorf("the hooks heard %q", heard)
				}
				if exists(call.effect) {
					t.Error("the call ran")
				}
			})
		}
		t.Run(ended+", just after a denial", func(t *testing.T) {
			call := calls["asked by the file tools"]
			result, heard, _ := run(t, cause, true, call.tool, call.args)
			if !strings.Contains(result.Text, "denied this action as too risky") || result.notRun || heard != "denied\n" {
				t.Errorf("result = %q (not run %v), and the hooks heard %q", result.Text, result.notRun, heard)
			}
		})
	}
}

// An outage an earlier review of the batch met doesn't stand in for the turn's end: the call is one that did not run, and nobody denied it.
func TestACallWhoseTurnEndedIsNotDeniedForAReviewersOutage(t *testing.T) {
	target := filepath.Join(t.TempDir(), "written.txt")
	args := fmt.Sprintf(`{"path":%q,"content":"one\ntwo\n"}`, target)
	for name, cause := range map[string]error{"not ended": nil, "the user's stop": context.Canceled, "the daemon's stop": errDaemonStopped, "the turn's time limit": context.DeadlineExceeded} {
		t.Run(name, func(t *testing.T) {
			env := newAutoReviewEnv(t, permissions.ModeAuto, `{"outcome":"allow"}`, sseText("done"))
			a := env.agent
			heard := filepath.Join(t.TempDir(), "heard")
			attachUserHooks(t, a, map[hooks.Event]string{hooks.PermissionDenied: "echo denied >> '" + heard + "'"})
			ctx, end := context.WithCancelCause(t.Context())
			defer end(nil)
			// The registry looks at the turn before it asks for a review, so the turn ends as the review starts.
			a.reviewDenials.record(true)
			if !a.noteReviewOutage(errors.New("upstream overloaded")) {
				t.Fatal("the outage isn't waited out, so this test proves nothing")
			}
			sink := func(d serverapi.ToolDecision) {
				if d.Status == serverapi.DecisionReviewing && cause != nil {
					end(cause)
				}
			}
			a.decisionSink.Store(&sink)
			result, err := a.currentTools().Execute(ctx, parallelworks.ToolCall{ID: new("call"), Function: parallelworks.FunctionCall{Name: "WriteFile", Arguments: args}})
			if err != nil {
				t.Fatal(err)
			}
			a.Hooks().Shutdown(10 * time.Second)
			if len(env.reviews) != 0 || exists(target) {
				t.Errorf("%d reviews were asked for, and the file exists: %v", len(env.reviews), exists(target))
			}
			if a.reviewDenials.consecutive != 0 {
				t.Errorf("%d denials in a row are still counted after a review that denied nothing", a.reviewDenials.consecutive)
			}
			if cause == nil {
				if !strings.Contains(result.Text, "upstream overloaded") || !exists(heard) {
					t.Errorf("result = %q, and the hook heard of it: %v; want the outage", result.Text, exists(heard))
				}
				return
			}
			if want := turnstop.NotRun(ctx, "WriteFile"); result.Text != want || !result.notRun {
				t.Errorf("result = %q (not run %v), want %q", result.Text, result.notRun, want)
			}
			if exists(heard) {
				t.Error("a hook heard of a denial nobody made")
			}
		})
	}
}

// endsAfterRefusal is a turn that ends right after a refusal: once refused is set, the catalog's look at it still finds it running, and the next one finds it ended.
type endsAfterRefusal struct {
	context.Context
	refused atomic.Bool
	looks   atomic.Int32
}

func (c *endsAfterRefusal) Err() error {
	if c.refused.Load() && c.looks.Add(1) > 1 {
		return context.Canceled
	}
	return c.Context.Err()
}

// A person's no to an agent type stays a no when the turn ends right after it.
func TestAnAgentTypeRefusedJustBeforeTheTurnEndsStaysRefused(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	agents := newAgentCatalog(config.Now(workspace).Files, nil)
	writeAgentDef(t, filepath.Join(workspace, ".agents", "agents"), "scout", "---\ndescription: looks around\n---\nLook around.")
	turn := &endsAfterRefusal{Context: t.Context()}
	a := NewAgent(AgentConfig{Model: "m", Workspace: workspace, Mode: permissions.ModeAcceptEdits, Agents: agents, ConfirmDangerous: func(context.Context, string, string, string) approval.Answer {
		turn.refused.Store(true)
		return approval.Answer{DenyMessage: "not that one"}
	}})
	t.Cleanup(func() { a.Close(t.Context()) })
	a.uiSend = func(any) bool { return true }
	_, _, err := a.runSubagent(turn, SubagentRequest{ID: "task-1", Description: "look", Prompt: "look around", Type: "scout", Background: true})
	if turn.Err() == nil || turn.looks.Load() < 3 {
		t.Fatalf("the turn didn't end before the spawn looked at it, so this test proves nothing: %d looks", turn.looks.Load())
	}
	if got := declined(t, err); got != "not that one" {
		t.Errorf("the refusal reads %q", got)
	}
	if subagentStarted(a) {
		t.Error("a subagent started")
	}
}

// agy can go on for a moment after the turn was stopped, as the call it waited on returns at once. What it says then is no answer, while what it said before stays and each call it makes has one result.
func TestWhatAntigravitySaysAfterTheTurnEndedIsNoAnswer(t *testing.T) {
	say := func(text string) fakeagy.Step { return fakeagy.Step{Say: text, Late: true} }
	script := fakeagy.Script{Rules: []fakeagy.Rule{{When: "write the file", Steps: []fakeagy.Step{
		{Say: "said-before"},
		{Call: "WriteFile", Args: json.RawMessage(`{"path":"held.txt","content":"x"}`)},
		say("said-after"),
		{Think: "thought-after", Late: true},
		{Own: "run_command", OwnResult: "ran on its own", Late: true},
		say("said-after"),
		{Call: "WriteFile", Args: json.RawMessage(`{"path":"late.txt","content":"x"}`), Late: true},
	}}}}
	for ended, run := range map[string]func(t *testing.T, rig *clientTestRig, ls *liveSession, hook heldHook) (id string){
		"the user's stop": func(t *testing.T, _ *clientTestRig, ls *liveSession, hook heldHook) string {
			if _, err := ls.submit(turnPrompt{text: "write the file", turnId: newTurnId()}); err != nil {
				t.Fatal(err)
			}
			hook.awaitStart(t)
			ls.interruptTurn("", false)
			awaitTurnsSettled(t, ls)
			return ls.id
		},
		"the daemon's stop": func(t *testing.T, rig *clientTestRig, ls *liveSession, hook heldHook) string {
			id := ls.id
			if _, err := ls.submit(turnPrompt{text: "write the file", turnId: newTurnId()}); err != nil {
				t.Fatal(err)
			}
			hook.awaitStart(t)
			rig.server.shutdownAll(reasonOther)
			awaitTurnsSettled(t, ls)
			return id
		},
		"a subagent's time limit": func(t *testing.T, _ *clientTestRig, ls *liveSession, hook heldHook) string {
			root := ls.agent
			child := root.newChildAgent(root, childSpec{taskId: "task-1", sessionId: NewSessionId(), model: root.Model(), workspace: root.workspace, mode: permissions.ModeAcceptEdits, ceiling: permissions.ModeAcceptEdits})
			t.Cleanup(func() { child.Close(t.Context()) })
			ctx, end := context.WithCancelCause(t.Context())
			done := make(chan string, 1)
			runBeside(t, func() {
				content, _ := runChildTurn(root, child, ctx, SubagentRequest{ID: "task-1", Description: "write", Prompt: "write the file", Background: true}, taskFromMainMarker, nil)
				done <- content
			})
			hook.awaitStart(t)
			end(context.DeadlineExceeded)
			if report := <-done; strings.Contains(report, "-after") {
				t.Errorf("the subagent reports %q", report)
			}
			return child.SessionId()
		},
	} {
		t.Run(ended, func(t *testing.T) {
			hook := newHeldHook(t)
			installAgyTestBinary(t, script)
			rig := newClientTestRig(t)
			workspace, err := resolveWorkspace(rig.ws)
			if err != nil {
				t.Fatal(err)
			}
			trustProjectHooks(t, workspace, map[string]string{"PreToolUse": hook.command()})
			rig.ws = workspace
			ls := newAntigravitySession(t, rig, "accept-edits")
			id := run(t, rig, ls, hook)

			lines := sessionLines(t, id)
			if !slices.Contains(lines, "assistant: said-before") {
				t.Errorf("what agy said before the turn ended is gone: %q", lines)
			}
			for _, kind := range []string{"chunk", "reasoning"} {
				if feedSaid(ls, kind, "-after") {
					t.Errorf("a window was shown what agy said after the turn ended: %+v", feedEvents(ls, kind))
				}
			}
			if strings.Contains(strings.Join(lines, "\n"), "-after") {
				t.Errorf("the conversation holds what agy said after the turn ended: %q", lines)
			}
			_, messages, _, err := LoadSession(id)
			if err != nil {
				t.Fatal(err)
			}
			results, calls := map[string]int{}, map[string]int{}
			for _, m := range messages {
				for _, call := range m.ToolCalls {
					calls[call.Function.Name]++
					results[toolUseID(call)] += 0
				}
				if m.ToolCallID != nil {
					results[*m.ToolCallID]++
				}
			}
			for call, n := range results {
				if n != 1 {
					t.Errorf("call %s has %d results: %q", call, n, lines)
				}
			}
			if calls["WriteFile"] != 2 || calls["run_command"] != 1 {
				t.Errorf("the conversation holds the calls %v, want both writes and agy's own command: %q", calls, lines)
			}
			if exists(filepath.Join(workspace, "held.txt")) || exists(filepath.Join(workspace, "late.txt")) {
				t.Error("a write ran after the turn ended")
			}
		})
	}
}
