package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

const modelStreamEnd = "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":10,\"total_tokens\":20}}\n\ndata: [DONE]\n\n"

// streamModelText sends one chunk of a model's reply now, so a test can hold the rest back.
func streamModelText(w http.ResponseWriter, text string) {
	chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": text}}}})
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
	w.(http.Flusher).Flush()
}

func received(ch <-chan struct{}) func() bool {
	return func() bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
}

// promptedChildRig hosts a session with one registered subagent that has never run, task-1, on a model the test answers for.
func promptedChildRig(t *testing.T, respond http.HandlerFunc) (*clientTestRig, *liveSession) {
	t.Helper()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/openai/v1/chat/completions" {
			_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		// Read whole, or the server never notices the request being cancelled.
		_, _ = io.Copy(io.Discard, r.Body)
		respond(w, r)
	}))
	t.Cleanup(model.Close)
	rig := newClientTestRigWithModel(t, model.URL)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "me:test/model"}, false, false)
	require.NoError(t, err)
	suppressAutoName(ls.agent)
	skipModelMetadata(ls.agent)
	child := ls.agent.newChildAgent(ls.agent, childSpec{taskId: "task-1", description: "Check the build", model: "me:test/model", workspace: rig.ws, mode: ls.agent.engine.Mode(), ceiling: childModeCeiling(agentdef.Def{})})
	child.SetInteractiveCallbacks(ls.agent.subagentConfirmFunc(t.Context(), SubagentRequest{ID: "task-1", Description: "Check the build"}, child), nil, nil)
	require.True(t, ls.agent.registerSubagent(t.Context(), "task-1", child, func() {}, ls.agent.currentSubagentEpoch()))
	return rig, ls
}

// promptChild starts a turn on task-1 as a client does, and waits for it to reach the model.
func promptChild(t *testing.T, conn *daemonConn, ls *liveSession, started <-chan struct{}) string {
	t.Helper()
	resp, err := conn.subagentMessage(t.Context(), ls.id, "task-1", serverapi.MessageRequest{Text: "keep going"})
	require.NoError(t, err)
	testwait.Within(t, 10*time.Second, "the prompted turn to reach the model", received(started))
	return resp.TurnId
}

// awaitChildTurnEnd waits for the event that ends the turn prompted on task-1, and for the turn to free its slot.
func awaitChildTurnEnd(t *testing.T, ls *liveSession, turnId string) serverapi.StreamEvent {
	t.Helper()
	var end serverapi.StreamEvent
	testwait.Within(t, 10*time.Second, "the prompted turn to end", func() bool {
		for _, kind := range []string{"error", "done"} {
			for _, ev := range feedEvents(ls, kind) {
				if ev.Id == "task-1" && ev.TurnId == turnId {
					end = ev
					return true
				}
			}
		}
		return false
	})
	// The pump frees the slot after it sends the last event, and a message in between is refused as mid-turn.
	testwait.Within(t, 10*time.Second, "the prompted turn to free its slot", func() bool {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		return !ls.childTurns["task-1"]
	})
	return end
}

func listSubagents(t *testing.T, conn *daemonConn, ls *liveSession) []serverapi.Subagent {
	t.Helper()
	subs, err := conn.subagents(t.Context(), ls.id)
	require.NoError(t, err)
	return subs
}

func readSubagentDetail(t *testing.T, conn *daemonConn, ls *liveSession, subId string) serverapi.SubagentDetail {
	t.Helper()
	var detail serverapi.SubagentDetail
	require.NoError(t, conn.call(t.Context(), http.MethodGet, "/v1/sessions/"+url.PathEscape(ls.id)+"/subagents/"+url.PathEscape(subId), nil, &detail))
	return detail
}

// childChunks is the text of the chunks task-1's reply streamed after seq.
func childChunks(ls *liveSession, after int64) string {
	var out strings.Builder
	for _, ev := range feedEvents(ls, "chunk") {
		if ev.Id == "task-1" && ev.Seq > after {
			out.WriteString(ev.Content)
		}
	}
	return out.String()
}

// A stop ends the turn the user prompted on a subagent, as it ends a delegated task, and the turn reads as interrupted.
func TestStopReachesASubagentTurnTheUserPrompted(t *testing.T) {
	stops := map[string]func(*daemonConn, context.Context, string) error{
		"stop":     func(c *daemonConn, ctx context.Context, id string) error { return c.subagentStop(ctx, id, "task-1") },
		"stop all": (*daemonConn).subagentStopAll,
	}
	for name, stop := range stops {
		t.Run(name, func(t *testing.T) {
			started, cancelled := make(chan struct{}, 1), make(chan struct{}, 1)
			rig, ls := promptedChildRig(t, func(_ http.ResponseWriter, r *http.Request) {
				started <- struct{}{}
				<-r.Context().Done()
				cancelled <- struct{}{}
			})
			conn := newDaemonConn(rig.dial)
			turnId := promptChild(t, conn, ls, started)
			require.NoError(t, stop(conn, t.Context(), ls.id))
			testwait.Within(t, 5*time.Second, "the prompted turn's request to cancel", received(cancelled))
			end := awaitChildTurnEnd(t, ls, turnId)
			require.Equal(t, "error", end.Type)
			require.True(t, end.Interrupted, "a stopped turn reads as interrupted, not failed")
			require.Equal(t, serverapi.SubagentStopped, listSubagents(t, conn, ls)[0].Status)
			testwait.Within(t, 5*time.Second, "the ended turn's cancel to be forgotten", func() bool {
				ls.agent.subagentsMu.Lock()
				defer ls.agent.subagentsMu.Unlock()
				return len(ls.agent.promptedCancels) == 0
			})
		})
	}
}

// The list says how a turn the user prompted on a subagent stands: running until its last event, then how it ended.
func TestSubagentListFollowsATurnTheUserPrompted(t *testing.T) {
	ends := map[string]struct {
		answer int
		want   serverapi.SubagentStatus
	}{
		"done":    {answer: http.StatusOK, want: serverapi.SubagentDone},
		"failed":  {answer: http.StatusBadRequest, want: serverapi.SubagentFailed},
		"stopped": {want: serverapi.SubagentStopped},
	}
	for name, tc := range ends {
		t.Run(name, func(t *testing.T) {
			started, release := make(chan struct{}, 8), make(chan struct{})
			rig, ls := promptedChildRig(t, func(w http.ResponseWriter, r *http.Request) {
				started <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				if tc.answer != http.StatusOK {
					http.Error(w, `{"error":{"message":"the model refused"}}`, tc.answer)
					return
				}
				streamModelText(w, "answer")
				_, _ = fmt.Fprint(w, modelStreamEnd)
			})
			conn := newDaemonConn(rig.dial)
			var wire []map[string]json.RawMessage
			require.NoError(t, conn.call(t.Context(), http.MethodGet, "/v1/sessions/"+url.PathEscape(ls.id)+"/subagents", nil, &wire))
			require.Len(t, wire, 1)
			require.JSONEq(t, `"done"`, string(wire[0]["status"]), "a subagent that has not run still says how it stands")
			for _, unset := range []string{"startedAt", "endedAt", "current", "awaitingApproval", "usage"} {
				require.NotContains(t, wire[0], unset)
			}

			turnId := promptChild(t, conn, ls, started)
			running := listSubagents(t, conn, ls)[0]
			require.Equal(t, serverapi.SubagentRunning, running.Status)
			require.NotNil(t, running.StartedAt)
			require.Nil(t, running.EndedAt)
			require.True(t, running.Current)

			if tc.answer == 0 {
				require.NoError(t, conn.subagentStop(t.Context(), ls.id, "task-1"))
			} else {
				close(release)
			}
			awaitChildTurnEnd(t, ls, turnId)
			ended := listSubagents(t, conn, ls)[0]
			require.Equal(t, tc.want, ended.Status, "the list read on the turn's last event already says how it ended")
			require.NotNil(t, ended.EndedAt)
			require.False(t, ended.EndedAt.Before(*ended.StartedAt))
			require.True(t, ended.Current, "nothing was said to the session since it ran")
			require.False(t, ended.AwaitingApproval)
			if tc.want == serverapi.SubagentDone {
				require.Equal(t, &serverapi.SubagentUsage{InputTokens: 10, OutputTokens: 10, LatestInputTokens: 10}, ended.Usage)
			}
		})
	}
}

// The list follows a delegated task from its start to its end, folds it once the user says something else, and
// calls one revived from disk done without bounds it cannot know.
func TestSubagentListFollowsADelegatedTask(t *testing.T) {
	ends := map[string]struct {
		answer int
		want   serverapi.SubagentStatus
	}{
		"done":    {answer: http.StatusOK, want: serverapi.SubagentDone},
		"failed":  {answer: http.StatusBadRequest, want: serverapi.SubagentFailed},
		"stopped": {want: serverapi.SubagentStopped},
	}
	for name, tc := range ends {
		t.Run(name, func(t *testing.T) {
			var parents atomic.Int32
			started, release := make(chan struct{}, 8), make(chan struct{})
			rig, ls := workflowRig(t, "native", func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					started <- struct{}{}
					holdReply(request, release)
					if tc.answer != http.StatusOK {
						return workflowReply{Status: tc.answer, Text: "the model refused"}
					}
					return workflowReply{Text: "the build passes"}
				}
				if parents.Add(1) == 1 {
					return workflowReply{Tool: "Task", Arguments: `{"description":"Check the build","prompt":"check the build","background":true}`}
				}
				return workflowReply{Text: "noted"}
			})
			conn := newDaemonConn(rig.dial)
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate a build check", nil))
			testwait.Within(t, 10*time.Second, "the delegated task to reach the model", received(started))
			subs := listSubagents(t, conn, ls)
			require.Len(t, subs, 1)
			running := subs[0]
			require.Equal(t, serverapi.SubagentRunning, running.Status)
			require.NotNil(t, running.StartedAt)
			require.Nil(t, running.EndedAt)
			require.True(t, running.Current)

			if tc.answer == 0 {
				require.NoError(t, conn.subagentStop(t.Context(), ls.id, running.ID))
			} else {
				close(release)
			}
			testwait.Within(t, 10*time.Second, "the delegated task to end", func() bool { return len(feedEvents(ls, "subagent_end")) == 1 })
			ended := listSubagents(t, conn, ls)[0]
			require.Equal(t, tc.want, ended.Status, "the list read on subagent_end already says how it ended")
			require.NotNil(t, ended.EndedAt)
			require.False(t, ended.EndedAt.Before(*ended.StartedAt))
			require.True(t, ended.Current, "it ran in the turn the user's latest message started")
			testwait.Within(t, 15*time.Second, "the task's result to be delivered", func() bool { return !ls.agent.PendingSubagentWork() && !ls.goalBusy() })

			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Thanks", nil))
			awaitTurnsSettled(t, ls)
			folded := listSubagents(t, conn, ls)[0]
			require.Equal(t, tc.want, folded.Status)
			require.False(t, folded.Current, "the user has said something else since it ran")

			runner.Close()
			revived := restartWorkflowSession(t, rig, ls.id).subagents()
			if tc.want == serverapi.SubagentDone {
				require.Len(t, revived, 1)
			}
			for _, sub := range revived {
				require.Equal(t, serverapi.SubagentDone, sub.Status)
				require.Nil(t, sub.StartedAt)
				require.Nil(t, sub.EndedAt)
				require.False(t, sub.Current)
			}
		})
	}
}

// A subagent waiting on an approval says so while it runs, and its detail carries the request with a cursor past
// its announcement, so the feed after the cursor brings the answer and not the request again.
func TestSubagentWaitingOnAnApprovalSaysSo(t *testing.T) {
	var requests atomic.Int32
	rig, ls := promptedChildRig(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if requests.Add(1) == 1 {
			_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"Bash","arguments":"{\"command\":\"touch made-by-the-test\"}"}}]}}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		streamModelText(w, "left alone")
		_, _ = fmt.Fprint(w, modelStreamEnd)
	})
	conn := newDaemonConn(rig.dial)
	require.Empty(t, readSubagentDetail(t, conn, ls, "task-1").Approvals)

	resp, err := conn.subagentMessage(t.Context(), ls.id, "task-1", serverapi.MessageRequest{Text: "touch the file"})
	require.NoError(t, err)
	testwait.Within(t, 10*time.Second, "the subagent to ask for an approval", func() bool { return len(ls.pendingApprovals()) == 1 })
	waiting := listSubagents(t, conn, ls)[0]
	require.Equal(t, serverapi.SubagentRunning, waiting.Status)
	require.True(t, waiting.AwaitingApproval)

	detail := readSubagentDetail(t, conn, ls, "task-1")
	require.True(t, detail.AwaitingApproval)
	require.Len(t, detail.Approvals, 1)
	require.Equal(t, ls.pendingApprovals()[0].Id, detail.Approvals[0].Id)
	require.Equal(t, "task-1", detail.Approvals[0].SubagentId)
	require.Equal(t, "touch made-by-the-test", detail.Approvals[0].Command)
	asked := feedEvents(ls, serverapi.EventApprovalRequest)
	require.Len(t, asked, 1)
	require.LessOrEqual(t, asked[0].Seq, detail.LastSeq, "the feed past the cursor would announce the request a second time")

	require.NoError(t, conn.answerApproval(t.Context(), ls.id, detail.Approvals[0].Id, serverapi.ApprovalAnswer{}))
	awaitChildTurnEnd(t, ls, resp.TurnId)
	resolved := feedEvents(ls, serverapi.EventApprovalResolved)
	require.Len(t, resolved, 1)
	require.Equal(t, detail.Approvals[0].Id, resolved[0].ApprovalId)
	require.Greater(t, resolved[0].Seq, detail.LastSeq, "the feed past the cursor never brings the answer")
	require.False(t, listSubagents(t, conn, ls)[0].AwaitingApproval)

	var wire map[string]json.RawMessage
	require.NoError(t, conn.call(t.Context(), http.MethodGet, "/v1/sessions/"+url.PathEscape(ls.id)+"/subagents/task-1", nil, &wire))
	require.JSONEq(t, `[]`, string(wire["approvals"]))
}

// A subagent's detail read mid-reply and the feed past its cursor tell the reply once, as the session's do.
func TestSubagentDetailJoinsTheFeed(t *testing.T) {
	release := make(chan struct{})
	rig, ls := promptedChildRig(t, func(w http.ResponseWriter, r *http.Request) {
		streamModelText(w, "Checking the ")
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		streamModelText(w, "build.")
		_, _ = fmt.Fprint(w, modelStreamEnd)
	})
	conn := newDaemonConn(rig.dial)
	resp, err := conn.subagentMessage(t.Context(), ls.id, "task-1", serverapi.MessageRequest{Text: "keep going"})
	require.NoError(t, err)
	testwait.Within(t, 10*time.Second, "the reply's first chunk", func() bool { return childChunks(ls, 0) == "Checking the " })

	detail := readSubagentDetail(t, conn, ls, "task-1")
	require.Equal(t, "task-1", detail.ID)
	require.Equal(t, serverapi.SubagentRunning, detail.Status)
	require.Equal(t, "user", detail.History[0].Kind)
	require.Contains(t, detail.History[0].Text, "keep going")
	require.Equal(t, []string{"Checking the "}, assistantTexts(detail.History), "the reply streamed so far is in no history")

	close(release)
	awaitChildTurnEnd(t, ls, resp.TurnId)
	require.Equal(t, "Checking the build.", assistantTexts(detail.History)[0]+childChunks(ls, detail.LastSeq),
		"the detail and the feed past its cursor tell the reply once")
	after := readSubagentDetail(t, conn, ls, "task-1")
	require.Equal(t, []string{"Checking the build."}, assistantTexts(after.History))
	require.Equal(t, serverapi.SubagentDone, after.Status)
	require.Greater(t, after.LastSeq, detail.LastSeq)

	err = conn.call(t.Context(), http.MethodGet, "/v1/sessions/"+url.PathEscape(ls.id)+"/subagents/task-9", nil, nil)
	require.True(t, daemonErrStatus(err, http.StatusNotFound), "%v", err)
	require.ErrorContains(t, err, "no such subagent")
}

// A subagent's detail numbers its edits from the files where it works, which a viewer elsewhere can't read.
func TestSubagentDetailNumbersItsEdits(t *testing.T) {
	rig, ls := promptedChildRig(t, func(http.ResponseWriter, *http.Request) {})
	require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "main.go"), []byte("package main\n\nfunc main() {\n\tprintln(\"hi\")\n}\n"), 0o600))
	callID := "call_1"
	child := ls.agent.subagentById("task-1")
	child.appendMessage(parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: &callID, Function: parallelworks.FunctionCall{
		Name: "EditFile", Arguments: `{"path":"main.go","old_string":"println(\"hello\")","new_string":"println(\"hi\")"}`,
	}}}})
	child.appendMessage(parallelworks.ChatMessage{Role: "tool", ToolCallID: &callID, Content: "edited main.go"})

	detail := readSubagentDetail(t, newDaemonConn(rig.dial), ls, "task-1")
	i := slices.IndexFunc(detail.History, func(h serverapi.HistoryItem) bool { return h.Kind == "tool_call" })
	require.GreaterOrEqual(t, i, 0, "%+v", detail.History)
	require.Equal(t, 4, detail.History[i].StartLine)
}
