package code

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/require"
)

// replyChunks is the text of the main conversation's chunks numbered after seq.
func replyChunks(ls *liveSession, after int64) string {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	var out strings.Builder
	for _, ev := range ls.events {
		if ev.Type == "chunk" && ev.Id == "" && ev.Seq > after {
			out.WriteString(ev.Content)
		}
	}
	return out.String()
}

func assistantTexts(history []serverapi.HistoryItem) []string {
	var out []string
	for _, item := range history {
		if item.Kind == "assistant" {
			out = append(out, item.Text)
		}
	}
	return out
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
	testwait.For(t, "the reply's first chunks", func() bool { return replyChunks(ls, 0) == "Running the release " })
	detail, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	require.Equal(t, []string{"Running the release "}, assistantTexts(detail.History), "the reply streamed so far is in no history")

	open()
	awaitTurnsSettled(t, ls)
	require.Equal(t, "Running the release checklist.", assistantTexts(detail.History)[0]+replyChunks(ls, detail.LastSeq),
		"the detail and the feed past its cursor tell the reply once")
	after, err := ls.server.sessionDetail(ls.id)
	require.NoError(t, err)
	require.Equal(t, []string{"Running the release checklist."}, assistantTexts(after.History))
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
	testwait.For(t, "Claude's partial reply", func() bool { return replyChunks(ls, 0) == "partial answer" })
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

func TestStreamedReplyFollowsItsReply(t *testing.T) {
	ls := &liveSession{watchers: map[chan serverapi.StreamEvent]struct{}{}}
	ls.emitReplyChunk(serverapi.StreamEvent{Type: "chunk", Content: "first "}, 3)
	ls.emitReplyChunk(serverapi.StreamEvent{Type: "chunk", Content: "reply"}, 3)
	require.Equal(t, streamedReply{replies: 3, text: []byte("first reply")}, ls.reply)

	history := []serverapi.HistoryItem{{Kind: "user", Text: "go"}}
	require.Equal(t, []string{"first reply"}, assistantTexts(ls.reply.withStreamedReply(history, 3)))
	require.Empty(t, assistantTexts(ls.reply.withStreamedReply(history, 4)), "a history holding the reply doesn't get it twice")

	ls.emitReplyChunk(serverapi.StreamEvent{Type: "chunk", Content: "second"}, 5)
	require.Equal(t, streamedReply{replies: 5, text: []byte("second")}, ls.reply, "the next reply starts afresh")

	for _, ended := range []string{"retract", "done", "error", serverapi.EventUserMessage, serverapi.EventTurnStart, serverapi.EventCleared} {
		ls.reply = streamedReply{replies: 5, text: []byte("second")}
		ls.emit(serverapi.StreamEvent{Type: ended})
		require.Zero(t, ls.reply, "%s leaves no reply streaming", ended)
	}
	ls.reply = streamedReply{replies: 5, text: []byte("second")}
	ls.emit(serverapi.StreamEvent{Type: "done", Id: "task-1"})
	ls.emit(serverapi.StreamEvent{Type: serverapi.EventState})
	require.Equal(t, "second", string(ls.reply.text), "a subagent's end or a state frame is not the main reply's")
}
