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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func streamedCall(idx int64, id, name, args string) parallelworks.ToolCall {
	callType := "function"
	return parallelworks.ToolCall{Index: &idx, ID: &id, Type: &callType, Function: parallelworks.FunctionCall{Name: name, Arguments: args}}
}

// startedMidReply streams events through the reply's runner and returns the calls that started before the stream ended.
func startedMidReply(t *testing.T, a *Agent, events ...inference.Event) []string {
	t.Helper()
	var mu sync.Mutex
	var started []string
	calls := a.newReplyCalls(t.Context(), turnEmitter{onToolStartInReply: func(_, _, id string) {
		mu.Lock()
		started = append(started, id)
		mu.Unlock()
	}})
	ch := make(chan inference.Event, len(events))
	for _, evt := range events {
		ch <- evt
	}
	close(ch)
	inference.CollectCalls(ch, nil, nil, nil, calls.streamHooks())
	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(started)
}

func readTools() ToolRegistryConfig {
	return ToolRegistryConfig{ExtraTools: []ToolImpl{overlapTool{name: "ReadA"}, overlapTool{name: "ReadB"}, overlapTool{name: "ReadC"}, overlapTool{name: "ReadD"}}}
}

// A chat completion's call is whole once the next one starts; the last waits for the reply's end.
func TestChatCallsStartWhenTheNextOneStarts(t *testing.T) {
	started := startedMidReply(t, dispatchTestAgent(t, readTools()),
		inference.Event{ToolCallDeltas: []parallelworks.ToolCall{streamedCall(0, "a", "ReadA", `{"path":`)}},
		inference.Event{ToolCallDeltas: []parallelworks.ToolCall{{Index: new(int64(0)), Function: parallelworks.FunctionCall{Arguments: `"a.go"}`}}}},
		inference.Event{ToolCallDeltas: []parallelworks.ToolCall{streamedCall(1, "b", "ReadB", `{}`)}},
	)
	require.Equal(t, []string{"a"}, started)
}

// The Responses API says when a call is whole; calls start in order, so one still streaming holds back the ones after
// it, and one whose arguments aren't JSON holds the rest for the batch.
func TestResponsesCallsStartInOrder(t *testing.T) {
	added := func(idx int64, id, name string) inference.Event {
		return inference.Event{ToolCallDeltas: []parallelworks.ToolCall{streamedCall(idx, id, name, "")}}
	}
	done := func(idx int64, id, name, args string) inference.Event {
		return inference.Event{DoneToolCalls: []parallelworks.ToolCall{streamedCall(idx, id, name, args)}}
	}
	started := startedMidReply(t, dispatchTestAgent(t, readTools()),
		added(1, "a", "ReadA"), added(3, "b", "ReadB"),
		done(3, "b", "ReadB", `{}`),
		done(1, "a", "ReadA", `{}`),
		added(5, "c", "ReadC"), done(5, "c", "ReadC", `{"x":`),
		added(6, "d", "ReadD"), done(6, "d", "ReadD", `{}`),
	)
	require.ElementsMatch(t, []string{"a", "b"}, started)
}

// replyServer serves each of the turn's model requests with the next handler. A request with no tools, such as the
// session's naming, isn't the turn's and gets a plain reply.
func replyServer(t *testing.T, handlers ...func(w http.ResponseWriter, body string)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if !strings.Contains(string(body), `"tools"`) {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"named"}}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		n := int(requests.Add(1))
		if n > len(handlers) {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"}}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		handlers[n-1](w, string(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

func sseCall(index int, id, name, args string) string {
	call, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{map[string]any{"index": index, "id": id, "function": map[string]any{"name": name, "arguments": args}}}}}}})
	return "data: " + string(call) + "\n\n"
}

func replyAgent(t *testing.T, srv *httptest.Server, mode permissions.Mode, tools ...ToolImpl) *Agent {
	t.Helper()
	setTestHome(t)
	// A streaming turn routes its prompts through its event channel once the agent can ask at all, as the daemon's can.
	ask := func(context.Context, string, string, string) approval.Answer { return approval.Answer{} }
	a := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "test", SessionId: NewSessionId(), Workspace: t.TempDir(), Mode: mode, ConfirmDangerous: ask})
	a.modelMetadataLoaded = true
	// Rebuilt, the registry asks through the agent, which hands a streaming turn's prompts to its event channel.
	a.rebuildTools()
	a.tools.AddTools(tools)
	return a
}

// recorder is tools' shared log of what ran, in order.
type recorder struct {
	mu  sync.Mutex
	log []string
}

func (r *recorder) note(s string) {
	r.mu.Lock()
	r.log = append(r.log, s)
	r.mu.Unlock()
}

func (r *recorder) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.log)
}

func toolMessages(a *Agent) []string {
	var out []string
	for _, m := range a.Messages() {
		if m.Role == "tool" && m.ToolCallID != nil {
			out = append(out, *m.ToolCallID+"="+chatcontent.Text(m.Content))
		}
	}
	return out
}

// A call that changes things starts while the reply still streams too, alone: the read after it waits for it.
func TestAWriteStartsWhileTheReplyStreamsAndRunsAlone(t *testing.T) {
	ran := make(chan struct{})
	var once sync.Once
	midReply := make(chan bool, 1)
	srv, _ := replyServer(t, func(w http.ResponseWriter, _ string) {
		fmt.Fprint(w, sseCall(0, "w", "Write", `{}`)+sseCall(1, "r1", "ReadA", `{}`)+sseCall(2, "r2", "ReadB", `{}`))
		w.(http.Flusher).Flush()
		select {
		case <-ran:
			midReply <- true
		case <-time.After(5 * time.Second):
			midReply <- false
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	var log recorder
	a := replyAgent(t, srv, permissions.ModeBypass,
		stubTool{name: "Write", run: func(context.Context) (string, error) {
			log.note("write")
			once.Do(func() { close(ran) })
			return "wrote", nil
		}},
		overlapTool{name: "ReadA", run: func(context.Context) (string, error) { log.note("read a"); return "a", nil }},
		overlapTool{name: "ReadB", run: func(context.Context) (string, error) { log.note("read b"); return "b", nil }},
	)

	_, err := a.RunTurn(t.Context(), "write then read")
	require.NoError(t, err)
	require.True(t, <-midReply, "the write waited for the reply to end")
	require.Equal(t, "write", log.got()[0], "a read ran before the write the reply made first")
	require.ElementsMatch(t, []string{"write", "read a", "read b"}, log.got())
	require.Equal(t, []string{"w=wrote", "r1=a", "r2=b"}, toolMessages(a))
}

// A stream that breaks after a call started keeps the reply as far as it streamed, with that call and its result, and
// goes on from them: the call isn't run again, and the one whose arguments were cut off is dropped.
func TestABrokenStreamKeepsTheCallsThatStarted(t *testing.T) {
	var runs atomic.Int32
	var continued string
	srv, requests := replyServer(t,
		func(w http.ResponseWriter, _ string) {
			// The second call's arguments stop mid-way and the stream ends without [DONE].
			fmt.Fprint(w, sseCall(0, "a", "Write", `{}`)+sseCall(1, "b", "Write", `{"x":`))
		},
		func(w http.ResponseWriter, body string) {
			continued = body
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"}}]}`+"\n\ndata: [DONE]\n\n")
		},
	)
	a := replyAgent(t, srv, permissions.ModeBypass, stubTool{name: "Write", run: func(context.Context) (string, error) {
		runs.Add(1)
		return "wrote", nil
	}})

	_, err := a.RunTurn(t.Context(), "write")
	require.NoError(t, err)
	require.EqualValues(t, 1, runs.Load(), "the call that started ran again, or the cut-off one ran")
	require.EqualValues(t, 2, requests.Load())
	require.Equal(t, []string{"a=wrote"}, toolMessages(a))
	require.Contains(t, continued, "wrote", "the next request didn't carry the call's result")
	var calls []string
	for _, m := range a.Messages() {
		for _, tc := range m.ToolCalls {
			calls = append(calls, toolUseID(tc))
		}
	}
	require.Equal(t, []string{"a"}, calls)
}

// A request the provider refused is sent again without its effort; a call that retry started is kept when its stream
// breaks, as on the first attempt.
func TestACallStartedOnADowngradedRetryIsKept(t *testing.T) {
	withoutRetryDelay(t)
	var runs atomic.Int32
	srv, requests := replyServer(t,
		func(w http.ResponseWriter, _ string) {
			w.Header().Del("Content-Type")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"message":"reasoning effort is not supported"}`)
		},
		func(w http.ResponseWriter, _ string) {
			fmt.Fprint(w, sseCall(0, "a", "Write", `{}`)+sseCall(1, "b", "Write", `{"x":`))
		},
	)
	a := replyAgent(t, srv, permissions.ModeBypass, stubTool{name: "Write", run: func(context.Context) (string, error) {
		runs.Add(1)
		return "wrote", nil
	}})
	a.effort = "high"

	_, err := a.RunTurn(t.Context(), "write")
	require.NoError(t, err)
	require.EqualValues(t, 1, runs.Load())
	require.EqualValues(t, 3, requests.Load())
	require.Equal(t, []string{"a=wrote"}, toolMessages(a))
}

// A stop while the reply streams, after a call started, records that call with the interruption: nothing it ran goes
// unrecorded, and nothing after it starts.
func TestAStopAfterACallStartedRecordsIt(t *testing.T) {
	started := make(chan struct{})
	srv, _ := replyServer(t, func(w http.ResponseWriter, _ string) {
		fmt.Fprint(w, sseCall(0, "a", "Wait", `{}`)+sseCall(1, "b", "Write", `{}`))
		w.(http.Flusher).Flush()
		<-started
		time.Sleep(10 * time.Second) //nolint:forbidigo // holds the reply open until the turn is stopped
	})
	var wrote atomic.Bool
	a := replyAgent(t, srv, permissions.ModeBypass,
		stubTool{name: "Wait", run: func(ctx context.Context) (string, error) {
			close(started)
			<-ctx.Done()
			return "", ctx.Err()
		}},
		stubTool{name: "Write", run: func(context.Context) (string, error) { wrote.Store(true); return "wrote", nil }},
	)
	ctx, cancel := context.WithCancel(t.Context())
	events := a.RunTurnStreaming(ctx, "wait")
	<-started
	cancel()
	for range events {
	}

	require.False(t, wrote.Load(), "a call after the stop ran")
	results := toolMessages(a)
	require.Len(t, results, 1)
	require.True(t, strings.HasPrefix(results[0], "a="), "the started call has no result: %q", results)
	require.Contains(t, strings.ToLower(results[0]), "interrupted")
}

// Send now while the reply streams, after a call started, keeps that call and its result, then hands the message over.
func TestSendNowAfterACallStartedKeepsIt(t *testing.T) {
	var a *Agent
	srv, requests := replyServer(t,
		func(w http.ResponseWriter, _ string) {
			fmt.Fprint(w, sseCall(0, "a", "Press", `{}`)+sseCall(1, "b", "Write", `{"x":`))
			w.(http.Flusher).Flush()
			time.Sleep(5 * time.Second) //nolint:forbidigo // holds the reply open until send now cuts it
		},
	)
	var wrote atomic.Bool
	a = replyAgent(t, srv, permissions.ModeBypass,
		stubTool{name: "Press", run: func(context.Context) (string, error) {
			a.queueUserNote(userNote{text: "also check the tests"})
			a.SendNow()
			return "pressed", nil
		}},
		stubTool{name: "Write", run: func(context.Context) (string, error) { wrote.Store(true); return "wrote", nil }},
	)

	_, err := a.RunTurn(t.Context(), "press")
	require.NoError(t, err)
	require.False(t, wrote.Load())
	require.EqualValues(t, 2, requests.Load())
	var got []string
	for _, m := range a.Messages() {
		if m.Role != "system" {
			got = append(got, m.Role+":"+chatcontent.Text(m.Content))
		}
	}
	require.Equal(t, []string{"user:press", "assistant:", "tool:pressed", "user:also check the tests", "assistant:done"}, got)
}

// A reply cut at the output limit keeps the calls whose arguments finished, which run, and drops the one cut mid-way.
func TestAReplyCutAtTheOutputLimitKeepsItsWholeCalls(t *testing.T) {
	var runs atomic.Int32
	srv, _ := replyServer(t, func(w http.ResponseWriter, _ string) {
		fmt.Fprint(w, sseCall(0, "a", "Write", `{}`)+sseCall(1, "b", "Write", `{"x":`))
		fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"length"}]}`+"\n\ndata: [DONE]\n\n")
	})
	a := replyAgent(t, srv, permissions.ModeBypass, stubTool{name: "Write", run: func(context.Context) (string, error) {
		runs.Add(1)
		return "wrote", nil
	}})

	_, err := a.RunTurn(t.Context(), "write")
	require.NoError(t, err)
	require.EqualValues(t, 1, runs.Load())
	require.Equal(t, []string{"a=wrote"}, toolMessages(a))
	reminded := slices.ContainsFunc(a.Messages(), func(m parallelworks.ChatMessage) bool {
		return m.Role == "user" && strings.Contains(chatcontent.Text(m.Content), cutOffToolCallReminder)
	})
	require.True(t, reminded, "the model wasn't told a call was cut off")
}

// A call that asks shows its question while the reply still streams, under its own start.
func TestAPromptShowsWhileTheReplyStreams(t *testing.T) {
	asked := make(chan struct{})
	midReply := make(chan bool, 1)
	target := filepath.Join(t.TempDir(), "a.txt")
	args, _ := json.Marshal(map[string]string{"path": target, "content": "outside"})
	srv, _ := replyServer(t, func(w http.ResponseWriter, _ string) {
		fmt.Fprint(w, sseCall(0, "a", "WriteFile", string(args))+sseCall(1, "b", "ReadA", `{}`))
		w.(http.Flusher).Flush()
		select {
		case <-asked:
			midReply <- true
		case <-time.After(5 * time.Second):
			midReply <- false
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	a := replyAgent(t, srv, permissions.ModeAcceptEdits, overlapTool{name: "ReadA"})

	var order []string
	for ev := range a.RunTurnStreaming(t.Context(), "write it") {
		switch m := ev.(type) {
		case confirmRequestMsg:
			order = append(order, "prompt "+m.CallId)
			close(asked)
			m.Result <- approval.Answer{Allowed: true}
		case AgentStreamEvent:
			if m.Type == "tool_start" {
				order = append(order, "start "+m.CallID+strconv.FormatBool(m.InReply))
			}
		}
	}
	require.True(t, <-midReply, "the prompt waited for the reply to end")
	require.Equal(t, []string{"start atrue", "prompt a", "start bfalse"}, order)
	data, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "outside", string(data))
}

// A window that opens while the reply streams sees the calls that started with it.
func TestAWindowOpenedMidReplySeesItsStartedCalls(t *testing.T) {
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	ls.emitReplyChunk(serverapi.StreamEvent{Type: "chunk", Content: "Reading it."}, 2)
	ls.emitReplyCall(serverapi.StreamEvent{Type: "tool_start", Name: "ReadFile", Args: `{"path":"a.go"}`, CallId: "a"}, 2)

	ls.mu.Lock()
	reply := ls.reply
	ls.mu.Unlock()
	history := reply.withStreamedReply(nil, 2, time.Now(), "")
	require.Len(t, history, 2)
	require.Equal(t, "Reading it.", history[0].Text)
	require.Equal(t, "a", history[1].CallId)
	require.Empty(t, reply.withStreamedReply(nil, 3, time.Now(), ""), "a saved reply showed twice")
}

// A delegated task starts while the reply streams, beside reads, and holds up no call after it.
func TestATaskStartsWhileTheReplyStreamsAndHoldsUpNothing(t *testing.T) {
	spawned, release := make(chan struct{}), make(chan struct{})
	wrote := make(chan struct{})
	a := dispatchTestAgent(t, ToolRegistryConfig{
		ExtraTools: []ToolImpl{stubTool{name: "Write", run: func(context.Context) (string, error) {
			close(wrote)
			return "wrote", nil
		}}},
		SpawnSubagent: func(context.Context, SubagentRequest) (string, bool, error) {
			close(spawned)
			<-release
			return "delegated", false, nil
		},
	})
	r := a.newReplyCalls(t.Context(), turnEmitter{})
	r.ready(callWithArgs("t", "Task", `{"description":"d","prompt":"p","background":false}`))
	select {
	case <-spawned:
	case <-time.After(5 * time.Second):
		t.Fatal("the task waited for the reply to end")
	}
	r.ready(callWithArgs("w", "Write", `{}`))
	select {
	case <-wrote:
	case <-time.After(5 * time.Second):
		t.Fatal("the write waited for the task before it")
	}
	close(release)
	_, _, _ = a.dispatchBatch(t.Context(), []parallelworks.ToolCall{callWithArgs("t", "Task", `{"description":"d","prompt":"p","background":false}`), callWithArgs("w", "Write", `{}`)}, turnEmitter{}, r)
	results := messageTexts(a)
	require.Len(t, results, 2)
	require.True(t, strings.HasPrefix(results[0], "delegated"), "task result = %q", results[0])
	require.Equal(t, "wrote", results[1])
}

// A call sees the reply it came from as far as it reached: the text so far, the calls before it and the results of
// those that finished. A fork it starts begins from there, and the reviewer judging it reads it apart from the
// transcript, which its cursor counts without it.
func TestACallSeesTheReplySoFar(t *testing.T) {
	a := dispatchTestAgent(t, ToolRegistryConfig{ExtraTools: []ToolImpl{overlapTool{name: "ReadA"}, stubTool{name: "Write", run: func(context.Context) (string, error) { return "wrote", nil }}}})
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "check the config, then fix it"})
	r := a.newReplyCalls(t.Context(), turnEmitter{})
	a.setInFlight(r)
	r.noteText("Checking the config first. ")
	r.ready(callWithArgs("a", "ReadA", `{"path":"config.yaml"}`))
	r.ready(callWithArgs("w", "Write", `{}`))
	r.mu.Lock()
	read := r.byKey["a"]
	r.mu.Unlock()
	<-read.settled

	seen := a.snapshotThrough("w")
	require.Len(t, seen, 3)
	require.Equal(t, "Checking the config first. ", chatcontent.Text(seen[1].Content))
	require.Equal(t, []string{"a"}, []string{toolUseID(seen[1].ToolCalls[0])})
	require.Equal(t, "ReadA", chatcontent.Text(seen[2].Content))

	conv := &reviewerConversation{agent: dispatchTestAgent(t, ToolRegistryConfig{})}
	sections := a.reviewSections()
	prompt, next, _ := conv.prompt(a, sections, reviewEntries(a.replySoFar("w"), false), approval.Request{Tool: "Write", Args: json.RawMessage(`{}`), Reason: "writes"})
	for _, want := range []string{"==== BEGIN REPLY IN PROGRESS ====", "[live 1] agent: Checking the config first.", "[live 2] call ReadA", "[live 3] result ReadA: ReadA"} {
		require.Contains(t, prompt, want)
	}
	require.Equal(t, cursorFor(sections), next, "the cursor counted the reply in progress")

	a.appendReply(parallelworks.ChatMessage{Role: "assistant", Content: "Checking the config first. "}, r)
	require.Empty(t, a.replySoFar("w"), "a saved reply was still in flight")
}

// awaitSettled waits for a call of a reply in progress to finish.
func awaitSettled(t *testing.T, call string, settled <-chan struct{}) {
	t.Helper()
	select {
	case <-settled:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s didn't finish while the reply was in progress", call)
	}
}

// The reviewer reads what the reply in progress held before the call it judges, not that call as one already made.
func TestTheReviewerReadsTheReplyUpToTheCallItJudges(t *testing.T) {
	env := newAutoReviewEnv(t, permissions.ModeAuto, `{"outcome":"allow"}`)
	r := env.agent.newReplyCalls(t.Context(), turnEmitter{})
	env.agent.setInFlight(r)
	r.noteText("Checking the config first.")
	r.ready(callWithArgs("c1", "Bash", `{"command":"touch made.txt"}`))
	r.mu.Lock()
	judged := r.byKey["c1"]
	r.mu.Unlock()
	awaitSettled(t, "the judged call", judged.settled)

	require.Len(t, env.reviews, 1)
	require.Contains(t, env.reviews[0], "[live 1] agent: Checking the config first.")
	require.NotContains(t, env.reviews[0], "[live 2] call Bash")
}

// A fork starts from the reply as it stood at the call that made it, without what the calls after that one returned.
func TestAForkLeavesOutTheCallsAfterTheOneThatMadeIt(t *testing.T) {
	srv, _ := replyServer(t)
	parent := replyAgent(t, srv, permissions.ModeBypass)
	afterRan := make(chan struct{})
	parent.tools.AddTools([]ToolImpl{
		overlapTool{name: "Fork", run: func(ctx context.Context) (string, error) {
			select {
			case <-afterRan:
			case <-ctx.Done():
				return "", ctx.Err()
			}
			answer, _, err := parent.runSubagent(ctx, SubagentRequest{ID: "task-1", Description: "fork", Prompt: "carry on", Type: "fork"})
			return answer, err
		}},
		overlapTool{name: "ReadAfter"},
	})
	r := parent.newReplyCalls(t.Context(), turnEmitter{})
	parent.setInFlight(r)
	r.noteText("Forking first.")
	r.ready(toolCall("f", "Fork"))
	r.ready(toolCall("a", "ReadAfter"))
	r.mu.Lock()
	fork, after := r.byKey["f"], r.byKey["a"]
	r.mu.Unlock()
	awaitSettled(t, "the call after the fork", after.settled)
	close(afterRan)
	awaitSettled(t, "the fork", fork.settled)

	require.Equal(t, "done", fork.outcome.text)
	history := messageTexts(parent.subagents["task-1"])
	require.Contains(t, history, "Forking first.")
	require.NotContains(t, history, "ReadAfter")
}

// While its calls start, a reply is written to the session file in parts, so a hook reading the file finds the call
// it gates; loaded back, the parts and the closing record are the one message the conversation held.
func TestAReplyIsWrittenAsItsCallsStartAndLoadsWhole(t *testing.T) {
	ran := make(chan struct{})
	var once sync.Once
	var seenAtStart string
	srv, _ := replyServer(t, func(w http.ResponseWriter, _ string) {
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"Reading first. "}}]}`+"\n\n")
		fmt.Fprint(w, sseCall(0, "a", "Write", `{"n":1}`)+sseCall(1, "b", "Write", `{"n":2}`))
		w.(http.Flusher).Flush()
		select {
		case <-ran:
		case <-time.After(5 * time.Second):
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"More."}}]}`+"\n\ndata: [DONE]\n\n")
	})
	var a *Agent
	a = replyAgent(t, srv, permissions.ModeBypass, stubTool{name: "Write", run: func(context.Context) (string, error) {
		once.Do(func() {
			path, _ := sessionFilePath(a.sessionId)
			data, _ := os.ReadFile(path)
			seenAtStart = string(data)
			close(ran)
		})
		return "wrote", nil
	}})

	_, err := a.RunTurn(t.Context(), "write twice")
	require.NoError(t, err)

	var part SessionMessage
	for line := range strings.SplitSeq(seenAtStart, "\n") {
		if strings.Contains(line, `"replyPart":true`) {
			require.NoError(t, json.Unmarshal([]byte(line), &part))
		}
	}
	require.True(t, part.ReplyPart, "the call ran before the file held the reply it came from:\n%s", seenAtStart)
	require.Equal(t, "Reading first. ", chatcontent.Text(part.Message.Content))
	require.Len(t, part.Message.ToolCalls, 1)
	require.Equal(t, "a", toolUseID(part.Message.ToolCalls[0]))
	require.Less(t, strings.Index(seenAtStart, "write twice"), strings.Index(seenAtStart, `"replyPart":true`), "the prompt wasn't saved ahead of the reply")

	var held parallelworks.ChatMessage
	for _, m := range a.Messages() {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			held = m
		}
	}
	_, loaded, _, err := LoadSession(a.sessionId)
	require.NoError(t, err)
	var got []string
	var loadedReply parallelworks.ChatMessage
	for _, m := range loaded {
		got = append(got, m.Role)
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			loadedReply = m
		}
	}
	require.Equal(t, []string{"user", "assistant", "tool", "tool", "assistant"}, got)
	want, _ := json.Marshal(held)
	gotJSON, _ := json.Marshal(loadedReply)
	require.JSONEq(t, string(want), string(gotJSON), "the reply loaded from its parts isn't the one the conversation held")
}

// A reply whose closing record never came, as when the process died mid-reply, loads from its parts, before what
// came after it.
func TestAReplyCutShortLoadsFromItsParts(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Model: "test", SessionId: NewSessionId(), Workspace: t.TempDir()})
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "first"})
	require.NoError(t, appendReplyRecord(a.sessionId, parallelworks.ChatMessage{Role: "assistant", Content: "Partial. ", ToolCalls: []parallelworks.ToolCall{callWithArgs("a", "Write", `{}`)}}, "r1", true, nil))
	require.NoError(t, appendReplyRecord(a.sessionId, parallelworks.ChatMessage{Role: "assistant", Content: "More. "}, "r1", true, nil))
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "second"})

	_, loaded, _, err := LoadSession(a.sessionId)
	require.NoError(t, err)
	var got []string
	for _, m := range loaded {
		got = append(got, m.Role+":"+chatcontent.Text(m.Content))
	}
	require.Equal(t, []string{"user:first", "assistant:Partial. More. ", "user:second"}, got)
}

// A call that ends while the reply streams shows its result to a window that opens then.
func TestAWindowOpenedMidReplySeesFinishedResults(t *testing.T) {
	s, _ := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	ls.emitReplyCall(serverapi.StreamEvent{Type: "tool_start", Name: "ReadFile", Args: `{"path":"a.go"}`, CallId: "a"}, 2)
	ls.emitReplyCall(serverapi.StreamEvent{Type: "tool_end", Name: "ReadFile", Result: "package a", CallId: "a"}, 2)

	ls.mu.Lock()
	reply := ls.reply
	ls.mu.Unlock()
	history := reply.withStreamedReply(nil, 2, time.Now(), "")
	require.Len(t, history, 2)
	require.Equal(t, serverapi.HistoryItem{Kind: "tool_result", Text: "package a", CallId: "a"}, history[1])
}

func callWithArgs(id, name, args string) parallelworks.ToolCall {
	return parallelworks.ToolCall{ID: new(id), Function: parallelworks.FunctionCall{Name: name, Arguments: args}}
}

// A provider that gives its calls neither an id nor an index still has them start as they stream, each run once, and
// their results go back to it under the ids pw gave the calls.
func TestCallsWithNeitherIDNorIndexStartMidReply(t *testing.T) {
	ran := make(chan struct{})
	var once sync.Once
	var runs atomic.Int32
	midReply := make(chan bool, 1)
	var next string
	unnamed := func(args string) string {
		call, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{map[string]any{"function": map[string]any{"name": "Write", "arguments": args}}}}}}})
		return "data: " + string(call) + "\n\n"
	}
	srv, _ := replyServer(t,
		func(w http.ResponseWriter, _ string) {
			fmt.Fprint(w, unnamed(`{"n":1}`)+unnamed(`{"n":2}`))
			w.(http.Flusher).Flush()
			select {
			case <-ran:
				midReply <- true
			case <-time.After(5 * time.Second):
				midReply <- false
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
		},
		func(w http.ResponseWriter, body string) {
			next = body
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"}}]}`+"\n\ndata: [DONE]\n\n")
		},
	)
	a := replyAgent(t, srv, permissions.ModeBypass, stubTool{name: "Write", run: func(context.Context) (string, error) {
		runs.Add(1)
		once.Do(func() { close(ran) })
		return "wrote", nil
	}})

	_, err := a.RunTurn(t.Context(), "write twice")
	require.NoError(t, err)
	require.True(t, <-midReply, "the first call waited for the reply to end")
	require.EqualValues(t, 2, runs.Load())
	var ids []string
	for _, m := range a.Messages() {
		for _, tc := range m.ToolCalls {
			ids = append(ids, toolUseID(tc))
		}
	}
	require.Len(t, ids, 2)
	require.Equal(t, []string{ids[0] + "=wrote", ids[1] + "=wrote"}, toolMessages(a))
	for _, id := range ids {
		require.Contains(t, next, `"tool_call_id":"`+id+`"`, "the next request didn't name the result's call")
	}
}

// A call's result reaches the session file as the call finishes, so a hook reading the file while another call runs
// finds it; loaded back, the results are in their calls' order, as the conversation holds them.
func TestAResultIsWrittenAsItsCallFinishes(t *testing.T) {
	srv, _ := replyServer(t,
		func(w http.ResponseWriter, _ string) {
			fmt.Fprint(w, sseCall(0, "a", "ReadA", `{}`)+sseCall(1, "b", "ReadB", `{}`)+"data: [DONE]\n\n")
		},
		func(w http.ResponseWriter, _ string) {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"}}]}`+"\n\ndata: [DONE]\n\n")
		},
	)
	var a *Agent
	a = replyAgent(t, srv, permissions.ModeBypass,
		overlapTool{name: "ReadA", run: func(context.Context) (string, error) {
			path, _ := sessionFilePath(a.sessionId)
			testwait.Reached(t, "ReadB's result in the session file while ReadA ran", func() bool {
				data, _ := os.ReadFile(path)
				return strings.Contains(string(data), "b-result")
			})
			return "a-result", nil
		}},
		overlapTool{name: "ReadB", run: func(context.Context) (string, error) { return "b-result", nil }},
	)

	_, err := a.RunTurn(t.Context(), "read two files")
	require.NoError(t, err)
	require.Equal(t, []string{"a=a-result", "b=b-result"}, toolMessages(a))

	_, loaded, _, err := LoadSession(a.sessionId)
	require.NoError(t, err)
	var got []string
	for _, m := range loaded {
		if m.Role == "tool" {
			got = append(got, *m.ToolCallID+"="+chatcontent.Text(m.Content))
		}
	}
	require.Equal(t, toolMessages(a), got, "the results loaded in another order than the conversation held them")
}

// A result written before its reply's closing record waits for the reply rather than splitting it, and results
// written as their calls finished load in their calls' order.
func TestResultsWrittenAsTheyFinishLoadInCallOrder(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Model: "test", SessionId: NewSessionId(), Workspace: t.TempDir()})
	result := func(id string) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "tool", ToolCallID: new(id), Content: id + "-result"}
	}
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "first"})
	require.NoError(t, appendReplyRecord(a.sessionId, parallelworks.ChatMessage{Role: "assistant", Content: "Reading. ", ToolCalls: []parallelworks.ToolCall{callWithArgs("a", "Read", `{}`), callWithArgs("b", "Read", `{}`)}}, "r1", true, nil))
	a.appendMessage(result("b"))
	require.NoError(t, appendReplyRecord(a.sessionId, parallelworks.ChatMessage{Role: "assistant", Content: "Then this.", ToolCalls: []parallelworks.ToolCall{callWithArgs("c", "Read", `{}`)}}, "r1", false, []string{"a", "b", "c"}))
	a.appendMessage(result("c"))
	a.appendMessage(result("a"))
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "second"})

	_, loaded, _, err := LoadSession(a.sessionId)
	require.NoError(t, err)
	var got []string
	for _, m := range loaded {
		switch m.Role {
		case "tool":
			got = append(got, *m.ToolCallID)
		case "assistant":
			got = append(got, chatcontent.Text(m.Content))
		default:
			got = append(got, m.Role)
		}
	}
	require.Equal(t, []string{"user", "Reading. Then this.", "a", "b", "c", "user"}, got)
}

// A call skipped while the reply streams, after the call before it stopped the turn, is in no record of the reply yet,
// so its result is written after the reply's closing record: loaded back, the reply is whole and its results follow it.
func TestACallSkippedMidReplyLoadsAfterItsReply(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Model: "test", SessionId: NewSessionId(), Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	a.modelMetadataLoaded = true
	a.rebuildTools()
	a.tools.AddTools([]ToolImpl{
		stubTool{name: "Decline", run: func(context.Context) (string, error) { return "", &approval.Rejection{} }},
		stubTool{name: "Write", run: func(context.Context) (string, error) { return "wrote", nil }},
	})
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "write"})
	r := a.newReplyCalls(t.Context(), turnEmitter{})
	r.ready(callWithArgs("d", "Decline", `{}`))
	r.mu.Lock()
	declined := r.byKey["d"]
	r.mu.Unlock()
	<-declined.settled
	r.ready(callWithArgs("w", "Write", `{}`))
	calls := []parallelworks.ToolCall{callWithArgs("d", "Decline", `{}`), callWithArgs("w", "Write", `{}`)}
	a.appendReply(parallelworks.ChatMessage{Role: "assistant", ToolCalls: calls}, r)
	a.dispatchBatch(t.Context(), calls, turnEmitter{}, r)

	_, loaded, _, err := LoadSession(a.sessionId)
	require.NoError(t, err)
	var got []string
	for _, m := range loaded {
		entry := []string{m.Role}
		for _, tc := range m.ToolCalls {
			entry = append(entry, toolUseID(tc))
		}
		if m.ToolCallID != nil {
			entry = append(entry, *m.ToolCallID)
		}
		got = append(got, strings.Join(entry, " "))
	}
	require.Equal(t, []string{"user", "assistant d w", "tool d", "tool w"}, got)
}
