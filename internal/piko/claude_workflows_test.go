package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type workflowRequest struct {
	Context  context.Context
	Body     string
	Profile  string
	Backend  string
	Check    bool
	Sequence int32
}

type workflowReply struct {
	Text      string
	Tool      string
	Arguments string
	Tools     []workflowCall
	Status    int
	// Between holds a Claude response open after each tool block but the last.
	Between func()
}

type workflowCall struct{ Name, Arguments string }

func workflowRig(t *testing.T, backend string, respond func(workflowRequest) workflowReply, configure ...func(*clientTestRig, *serverapi.CreateSessionRequest)) (*clientTestRig, *liveSession) {
	t.Helper()
	var sequence atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claudeWire := r.URL.Path == "/v1/messages"
		if r.Method != http.MethodPost || !claudeWire && r.URL.Path != "/api/openai/v1/chat/completions" {
			_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		n := sequence.Add(1)
		requestBackend := "native"
		if claudeWire {
			requestBackend = "claude"
		}
		reply := respond(workflowRequest{Context: r.Context(), Body: string(data), Profile: r.Header.Get("X-PW-Test-Claude-Profile"), Backend: requestBackend, Check: strings.Contains(string(data), "completion checker"), Sequence: n})
		if reply.Status != 0 {
			errorType := "invalid_request_error"
			if reply.Status == http.StatusForbidden {
				errorType = "permission_error"
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(reply.Status)
			_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": errorType, "message": reply.Text}})
			return
		}
		calls := reply.Tools
		if reply.Tool != "" {
			calls = append(calls, workflowCall{Name: reply.Tool, Arguments: reply.Arguments})
		}
		if claudeWire {
			blocks := []map[string]any{{"type": "text", "text": reply.Text}}
			reason := "end_turn"
			if len(calls) > 0 {
				blocks = nil
				if reply.Text != "" {
					blocks = append(blocks, map[string]any{"type": "text", "text": reply.Text})
				}
				for i, call := range calls {
					blocks = append(blocks, map[string]any{"type": "tool_use", "id": fmt.Sprintf("workflow-%d-%d", n, i), "name": claudecode.ToolName(call.Name), "input": json.RawMessage(call.Arguments)})
				}
				reason = "tool_use"
			}
			writeClaudeModelBlocks(t, w, blocks, reason, n, nil, reply.Between)
			return
		}
		delta := map[string]any{"content": reply.Text}
		if len(calls) > 0 {
			tools := make([]any, 0, len(calls))
			for i, call := range calls {
				tools = append(tools, map[string]any{"index": i, "id": fmt.Sprintf("workflow-%d-%d", n, i), "type": "function", "function": map[string]string{"name": call.Name, "arguments": call.Arguments}})
			}
			delta["tool_calls"] = tools
		}
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta}}})
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":10,\"total_tokens\":20}}\n\ndata: [DONE]\n\n", chunk)
	}))
	t.Cleanup(model.Close)
	modelName := "o:p/m"
	if backend == "claude" {
		installNativeClaudeProtocol(t, model.URL)
		modelName = "claude-code/haiku"
	}
	rig := newClientTestRigWithModel(t, model.URL)
	request := serverapi.CreateSessionRequest{Workspace: rig.ws, Model: modelName, PermissionMode: "bypass-permissions"}
	for _, apply := range configure {
		apply(rig, &request)
	}
	detail, err := newDaemonConn(rig.dial).createSession(t.Context(), request)
	require.NoError(t, err)
	ls := rig.server.get(detail.Id)
	skipModelMetadata(ls.agent)
	suppressAutoName(ls.agent)
	return rig, ls
}

func TestWorkflowModelGoalContinuesOnceAcrossClients(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var turns, checks atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if request.Check {
					if checks.Add(1) == 1 {
						return workflowReply{Text: `{"ok":false,"reason":"more evidence needed"}`}
					}
					return workflowReply{Text: `{"ok":true,"reason":"the complete evidence is present"}`}
				}
				switch turns.Add(1) {
				case 1:
					return workflowReply{Tool: "create_goal", Arguments: `{"condition":"surface complete evidence after two work turns"}`}
				case 2:
					return workflowReply{Tool: "get_goal", Arguments: `{}`}
				case 3:
					assert.Contains(t, request.Body, "Tokens:     10 in · 10 out", "get_goal must include in-flight usage")
					return workflowReply{Text: "first evidence"}
				default:
					return workflowReply{Text: "complete evidence"}
				}
			})
			runner := rig.runner(t, ls.id)
			rig.runner(t, ls.id)
			_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "Set a goal and surface the requested evidence", nil))
			require.NotNil(t, done)
			awaitGoalSettled(t, ls)
			require.EqualValues(t, 4, turns.Load())
			require.EqualValues(t, 2, checks.Load())
			progress := goalEvents(ls)
			require.Len(t, progress, 2)
			require.Equal(t, serverapi.GoalOutcomeAchieved, progress[1].Outcome)
			_, _, input, output := ls.agent.goalRun()
			require.EqualValues(t, 100, input+output)
		})
	}
}

func TestWorkflowModelPausesGoalUntilUserResumes(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var turns, checks atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if request.Check {
					checks.Add(1)
					return workflowReply{Text: `{"ok":true,"reason":"the user resumed and the work finished"}`}
				}
				switch turns.Add(1) {
				case 1:
					return workflowReply{Tool: "create_goal", Arguments: `{"condition":"finish after the user resumes"}`}
				case 2:
					return workflowReply{Tool: "update_goal", Arguments: `{"status":"paused"}`}
				default:
					return workflowReply{Text: "acknowledged"}
				}
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Create this goal, then pause it until I explicitly resume", nil))
			awaitTurnsSettled(t, ls)
			require.True(t, ls.agent.GoalStatus().Paused)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "An unrelated message", nil))
			awaitTurnsSettled(t, ls)
			require.True(t, ls.agent.GoalStatus().Paused)
			require.Zero(t, checks.Load())
			runner.Close()
			revived := restartWorkflowSession(t, rig, ls.id)
			require.True(t, revived.agent.GoalStatus().Paused)
			srv := httptest.NewServer(revived.server.handler())
			t.Cleanup(srv.Close)
			status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/goal", serverapi.GoalRequest{Args: "resume"})
			require.Equal(t, http.StatusOK, status, "%s", body)
			awaitGoalSettled(t, revived)
			require.EqualValues(t, 1, checks.Load())
			require.EqualValues(t, 5, turns.Load())
			require.Equal(t, serverapi.GoalOutcomeAchieved, goalEvents(revived)[0].Outcome)
		})
	}
}

func workflowClock(ls *liveSession) *atomic.Int64 {
	clock := &atomic.Int64{}
	// Tomorrow, because a daemon restore judges missed runs by the real clock.
	tomorrow := time.Now().AddDate(0, 0, 1)
	clock.Store(time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 13, 6, 0, 0, time.Local).UnixNano())
	ls.schedules.mu.Lock()
	ls.schedules.now = func() time.Time { return time.Unix(0, clock.Load()) }
	ls.schedules.mu.Unlock()
	return clock
}

func restartWorkflowSession(t *testing.T, rig *clientTestRig, id string) *liveSession {
	t.Helper()
	rig.server.shutdownAll("other")
	restarted := newAppServer(t.Context(), rig.sdk, "test")
	t.Cleanup(func() { restarted.shutdownAll("other") })
	return adoptWorkflowSession(t, restarted, id, rig.ws)
}

func adoptWorkflowSession(t *testing.T, server *appServer, id, workspace string) *liveSession {
	t.Helper()
	ls, err := server.ensureLive(id, workspace, false)
	require.NoError(t, err)
	skipModelMetadata(ls.agent)
	suppressAutoName(ls.agent)
	return ls
}

func requireWorkflowSchedulesEqual(t *testing.T, expected, actual []SessionCron) {
	t.Helper()
	require.Len(t, actual, len(expected))
	for i, want := range expected {
		got := actual[i]
		require.WithinDuration(t, want.CreatedAt, got.CreatedAt, 0)
		require.WithinDuration(t, want.ExpiresAt, got.ExpiresAt, 0)
		require.WithinDuration(t, want.Next, got.Next, 0)
		want.CreatedAt, want.ExpiresAt, want.Next = got.CreatedAt, got.ExpiresAt, got.Next
		require.Equal(t, want, got)
	}
}

func TestWorkflowFixedScheduleSurvivesDaemonRestart(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var turns atomic.Int32
			var jobID atomic.Value
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				switch turns.Add(1) {
				case 1:
					return workflowReply{Tool: "CronCreate", Arguments: `{"cron":"7 13 * * *","prompt":"scheduled-workflow-evidence","recurring":true}`}
				case 2:
					return workflowReply{Tool: "CronList", Arguments: `{}`}
				case 3:
					assert.Contains(t, request.Body, "fixed recurring", "model request is missing %s", "fixed recurring")
					return workflowReply{Text: "schedule created"}
				case 4:
					assert.Contains(t, request.Body, "scheduled-workflow-evidence", "model request is missing %s", "scheduled-workflow-evidence")
					return workflowReply{Tool: "CronDelete", Arguments: fmt.Sprintf(`{"id":%q}`, jobID.Load().(string))}
				default:
					assert.Contains(t, request.Body, "Deleted scheduled task", "model request is missing %s", "Deleted scheduled task")
					return workflowReply{Text: "scheduled work complete and cancelled"}
				}
			})
			workflowClock(ls)
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Schedule this task daily and list its details", nil))
			awaitTurnsSettled(t, ls)
			jobs, _ := ls.schedules.list()
			require.Len(t, jobs, 1)
			jobID.Store(jobs[0].ID)
			saved, _, _, err := LoadSession(ls.id)
			require.NoError(t, err)
			requireWorkflowSchedulesEqual(t, jobs, saved.Crons)
			runner.Close()
			revived := restartWorkflowSession(t, rig, ls.id)
			restored, _ := revived.schedules.list()
			requireWorkflowSchedulesEqual(t, jobs, restored)
			clock := workflowClock(revived)
			clock.Store(jobs[0].Next.Add(time.Second).UnixNano())
			revived.schedules.tick()
			testwait.Within(t, 15*time.Second, "the saved task to complete without a client", func() bool { return turns.Load() == 5 && !revived.goalBusy() })
			remaining, _ := revived.schedules.list()
			require.Empty(t, remaining)
			saved, _, _, err = LoadSession(ls.id)
			require.NoError(t, err)
			require.Empty(t, saved.Crons)
			require.Equal(t, ls.agent.Model(), revived.agent.Model())
		})
	}
}

func TestWorkflowLoopSchedulesAndStopsSelfPacedWork(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var turns atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				switch turns.Add(1) {
				case 1:
					assert.Contains(t, request.Body, "DEFAULT PROMPT:", "model request is missing %s", "DEFAULT PROMPT:")
					assert.Contains(t, request.Body, "self-paced-workflow-evidence", "model request is missing %s", "self-paced-workflow-evidence")
					return workflowReply{Tool: "ScheduleWakeup", Arguments: `{"delay_minutes":1,"prompt":"self-paced-workflow-evidence"}`}
				case 2:
					assert.Contains(t, request.Body, "Next self-paced iteration scheduled", "model request is missing %s", "Next self-paced iteration scheduled")
					return workflowReply{Text: "loop scheduled"}
				case 3:
					assert.Contains(t, request.Body, "self-paced-workflow-evidence", "model request is missing %s", "self-paced-workflow-evidence")
					return workflowReply{Tool: "ScheduleWakeup", Arguments: `{"stop":true}`}
				default:
					assert.Contains(t, request.Body, "Self-paced loop stopped", "model request is missing %s", "Self-paced loop stopped")
					return workflowReply{Text: "loop complete"}
				}
			})
			clock := workflowClock(ls)
			runner := rig.runner(t, ls.id)
			require.NoError(t, runner.ValidateSlashPrompt("loop", "self-paced-workflow-evidence"))
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "/loop self-paced-workflow-evidence", nil))
			awaitTurnsSettled(t, ls)
			_, self := ls.schedules.list()
			require.NotNil(t, self)
			clock.Store(self.Next.Add(time.Second).UnixNano())
			ls.schedules.tick()
			testwait.Within(t, 15*time.Second, "the loop to stop itself", func() bool { return turns.Load() == 4 && !ls.goalBusy() })
			require.False(t, ls.schedules.active())
		})
	}
}

func TestWorkflowBackgroundCompletionWakesDetachedSessionOnce(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var turns atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				switch turns.Add(1) {
				case 1:
					return workflowReply{Tool: "Bash", Arguments: `{"command":"while [ ! -f release ]; do sleep 0.05; done; printf background-workflow-evidence","run_in_background":true}`}
				case 2:
					assert.Contains(t, request.Body, "Command running in background with ID: bash-1", "model request is missing %s", "Command running in background with ID: bash-1")
					return workflowReply{Text: "waiting for the background task"}
				default:
					assert.Contains(t, request.Body, "Background command bash-1", "model request is missing %s", "Background command bash-1")
					assert.Contains(t, request.Body, "background-workflow-evidence", "model request is missing %s", "background-workflow-evidence")
					return workflowReply{Text: "background result consumed"}
				}
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Run the task in the background and follow up after it completes", nil))
			awaitTurnsSettled(t, ls)
			require.Equal(t, 1, ls.agent.shellTasks.Running())
			runner.Close()
			testwait.Within(t, 15*time.Second, "the closed window to leave the session", func() bool { return !ls.watched() })
			rig.server.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
			require.Same(t, ls, rig.server.get(ls.id), "the idle sweep unloaded a session waiting on its command")
			require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "release"), nil, 0o600))
			testwait.Within(t, 15*time.Second, "the background result to wake the detached session", func() bool { return turns.Load() >= 3 && !ls.goalBusy() && !ls.agent.PendingSubagentWork() })
			require.EqualValues(t, 3, turns.Load())
			require.Zero(t, ls.agent.shellTasks.Running())
			var notices int
			for _, message := range ls.agent.Messages() {
				if text, ok := message.Content.(string); message.Role == "user" && ok && strings.HasPrefix(text, "[Background command bash-1") {
					notices++
				}
			}
			require.Equal(t, 1, notices)
		})
	}
}

func TestWorkflowShellShortcutRepliesAndKeepsRemoteCeiling(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var turns atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				turns.Add(1)
				assert.Contains(t, request.Body, "shortcut-workflow-evidence", "model request is missing %s", "shortcut-workflow-evidence")
				return workflowReply{Text: "shell output acknowledged"}
			})
			runner := rig.runner(t, ls.id)
			result, err := runner.RunShellCommand(t.Context(), "printf shortcut-workflow-evidence", nil)
			require.NoError(t, err)
			require.Contains(t, result.Output, "shortcut-workflow-evidence")
			require.NotNil(t, result.Reply)
			drainTurn(t, result.Reply.Events)
			awaitTurnsSettled(t, ls)
			ls.agent.engine.SetMode(permissions.ModeAcceptEdits)
			ls.agent.SetRemoteControl(true)
			require.NoError(t, settings.SaveCodeRemoteShell(true))
			status, body := remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/shell", serverapi.ShellRequest{Command: "printf shortcut-workflow-evidence"})
			require.Equal(t, http.StatusOK, status, "%s", body)
			testwait.Within(t, 15*time.Second, "the remote shell reply to settle", func() bool { return turns.Load() == 2 && !ls.goalBusy() })
			status, body = remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/shell", serverapi.ShellRequest{Command: "echo refused > .mcp.json"})
			require.Equal(t, http.StatusForbidden, status, "%s", body)
			require.NoFileExists(t, filepath.Join(rig.ws, ".mcp.json"))
			ls.agent.engine.SetMode(permissions.ModeBypass)
			status, body = remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/shell", serverapi.ShellRequest{Command: "touch refused"})
			require.Equal(t, http.StatusForbidden, status, "%s", body)
			require.NoFileExists(t, filepath.Join(rig.ws, "refused"))
			require.EqualValues(t, 2, turns.Load())
		})
	}
}

func TestWorkflowBackgroundOutputAndKillUseSharedShell(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var turns atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				switch turns.Add(1) {
				case 1:
					return workflowReply{Tool: "Bash", Arguments: `{"command":"sleep 30","description":"workflow sleeper","run_in_background":true}`}
				case 2:
					return workflowReply{Tool: "BashOutput", Arguments: `{"bash_id":"bash-1"}`}
				case 3:
					assert.Contains(t, request.Body, "status: running", "BashOutput must read PW's running task")
					return workflowReply{Tool: "KillShell", Arguments: `{"shell_id":"bash-1"}`}
				case 4:
					assert.Contains(t, request.Body, "Killed bash-1 (workflow sleeper)", "KillShell must stop the same PW task")
					return workflowReply{Tool: "BashOutput", Arguments: `{"bash_id":"bash-1"}`}
				default:
					assert.Contains(t, request.Body, "status: killed", "the stopped task must remain readable")
					return workflowReply{Text: "background command stopped"}
				}
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Start a sleeper in the background, inspect it, and stop it", nil))
			awaitTurnsSettled(t, ls)
			task := ls.agent.shellTasks.Get("bash-1")
			require.NotNil(t, task)
			select {
			case <-task.done:
			case <-time.After(5 * time.Second):
				t.Fatal("KillShell did not reap its command")
			}
			require.EqualValues(t, 5, turns.Load())
			require.False(t, ls.agent.PendingSubagentWork())
			require.Zero(t, ls.agent.shellTasks.Running())
		})
	}
}

func TestWorkflowDisabledSchedulesAreNotOffered(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_DISABLE_CRON", "1")
			var catalogs atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				offered := requestToolNames(t, request.Body)
				if len(offered) > 0 {
					catalogs.Add(1)
				}
				for _, tool := range []string{"CronCreate", "CronList", "CronDelete", "ScheduleWakeup"} {
					assert.NotContains(t, offered, tool)
					assert.NotContains(t, offered, claudecode.ToolName(tool))
				}
				return workflowReply{Text: "schedules are disabled"}
			})
			runner := rig.runner(t, ls.id)
			require.False(t, runner.HasSlashPrompt("loop"))
			for _, command := range runner.PaletteCommands() {
				require.NotEqual(t, "loop", command.Name)
			}
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "List the available capabilities", nil))
			require.Positive(t, catalogs.Load(), "no request offered a tool catalog to check")
			require.False(t, ls.schedules.active())
		})
	}
}

func TestWorkflowOneShotRetainsRemoteOriginAfterLocalTurn(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var turns atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				switch turns.Add(1) {
				case 1:
					return workflowReply{Tool: "CronCreate", Arguments: `{"cron":"7 13 * * *","prompt":"remote-scheduled-workflow-evidence","recurring":false}`}
				case 2:
					return workflowReply{Text: "one-shot scheduled"}
				case 3:
					return workflowReply{Text: "local message acknowledged"}
				case 4:
					return workflowReply{Tool: "Bash", Arguments: `{"command":"echo refused > .mcp.json"}`}
				default:
					return workflowReply{Text: "the remote write was refused"}
				}
			})
			clock := workflowClock(ls)
			// Under an accept-edits ceiling the scheduled remote command waits for a person, which this test reads.
			noSaveErr(t, settings.SaveCodeRemoteMaxPermissionMode(permissions.ModeAcceptEdits.String()))
			ls.agent.engine.SetMode(permissions.ModeAcceptEdits)
			ls.agent.SetRemoteControl(true)
			status, body := remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/messages", serverapi.MessageRequest{Text: "Schedule one remote task"})
			require.Equal(t, http.StatusOK, status, "%s", body)
			testwait.Within(t, 15*time.Second, "the remote task to be scheduled", func() bool { return turns.Load() == 2 && !ls.goalBusy() })
			jobs, _ := ls.schedules.list()
			require.Len(t, jobs, 1)
			require.True(t, jobs[0].Remote)
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "An intervening local message", nil))
			awaitTurnsSettled(t, ls)
			require.False(t, ls.agent.engine.RemoteTurn())
			runner.Close()
			ls.agent.engine.SetMode(permissions.ModeBypass)
			clock.Store(jobs[0].Next.Add(time.Second).UnixNano())
			ls.schedules.tick()
			var approvals []serverapi.ApprovalRequest
			testwait.Within(t, 15*time.Second, "the scheduled remote command to require approval", func() bool {
				approvals = ls.pendingApprovals()
				return len(approvals) > 0 || turns.Load() >= 5
			})
			require.Len(t, approvals, 1)
			require.Equal(t, "Bash", approvals[0].Tool)
			require.Equal(t, "echo refused > .mcp.json", approvals[0].Command)
			require.True(t, ls.agent.engine.RemoteTurn())
			require.NoFileExists(t, filepath.Join(rig.ws, ".mcp.json"))
			require.NoError(t, newDaemonConn(rig.dial).answerApproval(t.Context(), ls.id, approvals[0].Id, serverapi.ApprovalAnswer{Unattended: true}))
			testwait.Within(t, 15*time.Second, "the remote scheduled work and one-shot cleanup to finish", func() bool {
				remaining, _ := ls.schedules.list()
				return turns.Load() == 5 && !ls.goalBusy() && len(remaining) == 0
			})
			require.True(t, ls.agent.engine.RemoteTurn())
			require.NoFileExists(t, filepath.Join(rig.ws, ".mcp.json"))
			remaining, _ := ls.schedules.list()
			require.Empty(t, remaining)
			ls.schedules.tick()
			require.EqualValues(t, 5, turns.Load())
		})
	}
}
