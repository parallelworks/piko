package piko

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

// replyChunks is the content of the main conversation's events of eventType numbered after seq.
func replyChunks(ls *liveSession, eventType string, after int64) string {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	var out strings.Builder
	for _, ev := range ls.events {
		if ev.Type == eventType && ev.Id == "" && ev.Seq > after {
			out.WriteString(ev.Content)
		}
	}
	return out.String()
}

func textsOfKind(history []serverapi.HistoryItem, kind string) []string {
	var out []string
	for _, item := range history {
		if item.Kind == kind {
			out = append(out, item.Text)
		}
	}
	return out
}

func assistantTexts(history []serverapi.HistoryItem) []string {
	return textsOfKind(history, "assistant")
}

// A page opened mid-reply resumes the feed past the chunks already streamed, so the detail must carry them: its
// history and the feed after its cursor hold the whole reply, once.
func TestDetailCarriesTheReplyStreamingNow(t *testing.T) {
	release := make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	t.Cleanup(open)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/openai/v1/chat/completions" {
			_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		write := func(text string) {
			chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": text}}}})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
			w.(http.Flusher).Flush()
		}
		write("Running the ")
		write("release ")
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		write("checklist.")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":10,\"total_tokens\":20}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(model.Close)
	rig := newClientTestRigWithModel(t, model.URL)
	created, err := newDaemonConn(rig.dial).createSession(t.Context(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m", PermissionMode: "bypass-permissions"})
	require.NoError(t, err)
	ls := rig.server.get(created.Id)
	skipModelMetadata(ls.agent)
	suppressAutoName(ls.agent)

	_, err = ls.submit(turnPrompt{text: "run the release checklist", turnId: newTurnId()})
	require.NoError(t, err)
	testwait.For(t, "the reply's first chunks", func() bool { return replyChunks(ls, "chunk", 0) == "Running the release " })
	detail, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	require.Equal(t, []string{"Running the release "}, assistantTexts(detail.History), "the reply streamed so far is in no history")

	open()
	awaitTurnsSettled(t, ls)
	require.Equal(t, "Running the release checklist.", assistantTexts(detail.History)[0]+replyChunks(ls, "chunk", detail.LastSeq),
		"the detail and the feed past its cursor tell the reply once")
	after, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	require.Equal(t, []string{"Running the release checklist."}, assistantTexts(after.History))
	midReply := assistantReplyIds(detail.History)
	require.Len(t, midReply, 1)
	require.NotEmpty(t, midReply[0], "a reply read mid-stream names the reply its chunks name")
	require.Equal(t, midReply, assistantReplyIds(after.History))
	require.Equal(t, midReply[0], chunkReplyId(t, ls, detail.LastSeq, detail.ReplyId))
}

func assistantReplyIds(history []serverapi.HistoryItem) []string {
	var out []string
	for _, item := range history {
		if item.Kind == "assistant" {
			out = append(out, item.ReplyId)
		}
	}
	return out
}

// chunkReplyId is the reply the first main-conversation chunk after seq is drawn in.
func chunkReplyId(t *testing.T, ls *liveSession, after int64, named string) string {
	for _, ev := range feedFrom(t, ls, after, named) {
		if ev.Type == "chunk" && ev.Id == "" {
			return ev.ReplyId
		}
	}
	return ""
}

// A page opened mid-thought resumes the feed past the reasoning already streamed, so the detail must end with it:
// otherwise the thought there starts at its next chunk, and a folded thought is labelled by a later heading.
func TestDetailCarriesTheThoughtStreamingNow(t *testing.T) {
	release := make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	t.Cleanup(open)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/openai/v1/chat/completions" {
			_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		write := func(delta map[string]any) {
			chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta}}})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
			w.(http.Flusher).Flush()
		}
		write(map[string]any{"reasoning_content": "**Designing favicon "})
		write(map[string]any{"reasoning_content": "state sync**"})
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		write(map[string]any{"reasoning_content": "\n\n**Finishing the tab change**"})
		write(map[string]any{"content": "Done."})
		_, _ = fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":10,\"total_tokens\":20}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(model.Close)
	rig := newClientTestRigWithModel(t, model.URL)
	created, err := newDaemonConn(rig.dial).createSession(t.Context(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m", PermissionMode: "bypass-permissions"})
	require.NoError(t, err)
	ls := rig.server.get(created.Id)
	skipModelMetadata(ls.agent)
	suppressAutoName(ls.agent)

	_, err = ls.submit(turnPrompt{text: "make the favicon show the clock", turnId: newTurnId()})
	require.NoError(t, err)
	testwait.For(t, "the thought's first chunks", func() bool { return replyChunks(ls, "reasoning", 0) == "**Designing favicon state sync**" })
	detail, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	last := detail.History[len(detail.History)-1]
	require.Equal(t, "thinking", last.Kind, "the thought streamed so far ends the history")
	require.Equal(t, "**Designing favicon state sync**", last.Text)
	require.NotEmpty(t, last.ReplyId, "a thought read mid-stream names its reply, or a reader draws the rest of it in another row")
	require.Equal(t, []string{last.ReplyId}, userMessageIds(detail.History))
	require.NotEmpty(t, detail.TurnId)
	require.Equal(t, detail.TurnId, last.TurnId, "a thought read mid-stream names the turn streaming it, which the feed goes on with")
	for _, item := range detail.History[:len(detail.History)-1] {
		require.Empty(t, item.TurnId, "what the history records names no turn streaming it")
	}

	open()
	awaitTurnsSettled(t, ls)
	whole := "**Designing favicon state sync**\n\n**Finishing the tab change**"
	require.Equal(t, whole, textsOfKind(detail.History, "thinking")[0]+replyChunks(ls, "reasoning", detail.LastSeq),
		"the detail and the feed past its cursor tell the thought once")
	after, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	require.Equal(t, []string{whole}, textsOfKind(after.History, "thinking"))
	require.Equal(t, []string{"Done."}, assistantTexts(after.History))
	require.Equal(t, []string{last.ReplyId}, assistantReplyIds(after.History))
}

// On the Claude Code backend the reply streams as partial messages, which reach the history only whole.
func TestDetailCarriesClaudesReplyStreamingNow(t *testing.T) {
	installClaudeTestBinary(t)
	rig := newClientTestRig(t)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "accept-edits"}, false, false)
	require.NoError(t, err)
	suppressAutoName(ls.agent)
	t.Setenv("PW_CLAUDE_INPUT_PARTIAL", "1")
	submitWatched(t, ls, "thats merged.")
	testwait.For(t, "Claude's partial reply", func() bool { return replyChunks(ls, "chunk", 0) == "partial answer" })
	detail, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	require.Equal(t, []string{"partial answer"}, assistantTexts(detail.History))

	ls.interrupt()
	awaitTurnsSettled(t, ls)
	detail, err = ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	told := 0
	for _, text := range assistantTexts(detail.History) {
		told += strings.Count(text, "partial answer")
	}
	require.LessOrEqual(t, told, 1, "a stopped reply is told at most once: %q", assistantTexts(detail.History))
}

// On the Claude Code backend a thought streams as thinking deltas, which reach no history at all.
func TestDetailCarriesClaudesThoughtStreamingNow(t *testing.T) {
	installClaudeTestBinary(t)
	rig := newClientTestRig(t)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "accept-edits"}, false, false)
	require.NoError(t, err)
	suppressAutoName(ls.agent)
	t.Setenv("PW_CLAUDE_STREAM_EVENTS", `[`+
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"The branch is merged, "}}},`+
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"so check what is left."}}}]`)
	t.Setenv("PW_CLAUDE_INPUT_PARTIAL", "1")
	t.Setenv("PW_CLAUDE_PARTIAL_STARTED", filepath.Join(t.TempDir(), "started"))
	submitWatched(t, ls, "thats merged.")
	thought := "The branch is merged, so check what is left."
	testwait.For(t, "Claude's thought", func() bool { return replyChunks(ls, "reasoning", 0) == thought })
	detail, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	last := detail.History[len(detail.History)-1]
	require.Equal(t, "thinking", last.Kind)
	require.Equal(t, thought, last.Text)

	ls.interrupt()
	awaitTurnsSettled(t, ls)
}

func TestStreamedReplyFollowsItsReply(t *testing.T) {
	ls := &liveSession{watchers: map[chan serverapi.StreamEvent]struct{}{}}
	ls.emitReplyChunk(serverapi.StreamEvent{Type: "chunk", Content: "first "}, 3)
	ls.emitReplyChunk(serverapi.StreamEvent{Type: "chunk", Content: "reply"}, 3)
	require.Equal(t, streamedReply{replies: 3, text: []byte("first reply")}, ls.reply)

	history := []serverapi.HistoryItem{{Kind: "user", Text: "go"}}
	require.Equal(t, []string{"first reply"}, assistantTexts(ls.reply.withStreamedReply(history, 3, time.Now(), "")))
	require.Empty(t, assistantTexts(ls.reply.withStreamedReply(history, 4, time.Now(), "")), "a history holding the reply doesn't get it twice")

	ls.emitReplyChunk(serverapi.StreamEvent{Type: "chunk", Content: "second"}, 5)
	require.Equal(t, streamedReply{replies: 5, text: []byte("second")}, ls.reply, "the next reply starts afresh")

	for _, ended := range []string{"retract", "done", "error", serverapi.EventUserMessage, serverapi.EventUserNote, serverapi.EventTurnStart, serverapi.EventCleared} {
		ls.reply = streamedReply{replies: 5, text: []byte("second")}
		ls.emit(serverapi.StreamEvent{Type: ended})
		require.Zero(t, ls.reply, "%s leaves no reply streaming", ended)
	}
	ls.reply = streamedReply{replies: 5, text: []byte("second")}
	ls.emit(serverapi.StreamEvent{Type: "done", Id: "task-1"})
	ls.emit(serverapi.StreamEvent{Type: serverapi.EventState})
	require.Equal(t, "second", string(ls.reply.text), "a subagent's end or a state frame is not the main reply's")

	ls.childReplies = map[string]streamedReply{"task-1": {replies: 2, thinking: []byte("**Weighing**")}}
	ls.emit(serverapi.StreamEvent{Type: "subagent_user_note", Id: "task-1"})
	require.Empty(t, ls.childReplies, "a steered note ends a subagent's reply as it ends the main one")
}

// The reply's thinking streams ahead of its text and calls and ends the history until they start, timed from its
// request's start as the clients time it.
func TestStreamedReplyKeepsItsThinking(t *testing.T) {
	ls := &liveSession{watchers: map[chan serverapi.StreamEvent]struct{}{}}
	ls.emit(serverapi.StreamEvent{Type: "tool_end"})
	step := ls.stepStartedAt
	ls.emitReplyChunk(serverapi.StreamEvent{Type: "reasoning", Content: "**Designing** "}, 3)
	ls.emitReplyChunk(serverapi.StreamEvent{Type: "reasoning", Content: "the sync"}, 3)
	require.Equal(t, step, ls.reply.thinkingSince, "the thought is timed from the call that ended before its request")
	later := step.Add(3 * time.Minute)
	history := []serverapi.HistoryItem{{Kind: "user", Text: "go"}}
	thought := serverapi.HistoryItem{Kind: "thinking", Text: "**Designing** the sync", DurationMs: 180_000}
	require.Equal(t, []serverapi.HistoryItem{history[0], thought}, ls.reply.withStreamedReply(history, 3, later, ""))

	ls.emitReplyChunk(serverapi.StreamEvent{Type: "chunk", Content: "Reading it."}, 3)
	require.Equal(t, []serverapi.HistoryItem{history[0], thought, {Kind: "assistant", Text: "Reading it."}}, ls.reply.withStreamedReply(history, 3, later, ""))
	ls.emitReplyCall(serverapi.StreamEvent{Type: "tool_start", Name: "ReadFile", CallId: "a"}, 3)
	require.Equal(t, []serverapi.HistoryItem{history[0], thought, {Kind: "assistant", Text: "Reading it."}, {Kind: "tool_call", ToolName: "ReadFile", CallId: "a"}}, ls.reply.withStreamedReply(history, 3, later, ""))
	require.Equal(t, history, ls.reply.withStreamedReply(history, 4, later, ""), "a history holding the reply doesn't get its thinking twice")
}
