package piko

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// noticeTurnAgent's model fails its first request with a retryable error, so a retry notice comes before the prompt is read.
func noticeTurnAgent(t *testing.T, respond func(w http.ResponseWriter, r *http.Request)) *Agent {
	t.Helper()
	setTestHome(t)
	withoutRetryDelay(t)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Until the body is read, r.Context() can't see the client hang up, and srv.Close waits on the handler.
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if requests.Add(1) == 1 {
			_, _ = fmt.Fprint(w, upstreamServerErrorSSE)
			return
		}
		respond(w, r)
	}))
	t.Cleanup(srv.Close)
	a := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "model", SessionId: NewSessionId(), DisableTools: true})
	suppressAutoName(a)
	a.modelMetadataLoaded = true
	a.responsesModels = map[string]bool{"model": true}
	t.Cleanup(func() { a.Close(t.Context()) })
	return a
}

// historyKinds is the history's kinds without the line a turn ends with.
func historyKinds(a *Agent) []string {
	var kinds []string
	for _, it := range a.ConversationHistory() {
		if it.Kind != "turn_end" {
			kinds = append(kinds, it.Kind)
		}
	}
	return kinds
}

func runNoticeTurn(ctx context.Context, a *Agent, prompt string, onNotice func()) []AgentStreamEvent {
	var notices []AgentStreamEvent
	for msg := range a.RunTurnStreaming(ctx, prompt) {
		if ev, ok := msg.(AgentStreamEvent); ok && ev.Type == "notice" {
			notices = append(notices, ev)
			if onNotice != nil {
				onNotice()
			}
		}
	}
	return notices
}

// A retry notice shown before the model read the prompt files under it, in memory and in the file.
func TestTurnNoticeFilesUnderThePromptItCameAfter(t *testing.T) {
	a := noticeTurnAgent(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"recovered\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"output\":[]}}\n\n")
	})
	notices := runNoticeTurn(t.Context(), a, "hello", nil)
	require.Len(t, notices, 1)
	require.True(t, notices[0].Recorded, "the windows would keep a copy of their own")

	require.Equal(t, []string{"user", "notice", "assistant"}, historyKinds(a))
	history := a.ConversationHistory()
	require.Equal(t, strings.TrimSpace(notices[0].Content), history[1].Text)
	requireDisplayHistoryRefetch(t, a, history)
}

// A prompt handed back takes the turn's notices with it, but not a session's line raised meanwhile.
func TestTurnNoticeLeavesWithAPromptHandedBack(t *testing.T) {
	a := noticeTurnAgent(t, func(_ http.ResponseWriter, r *http.Request) {
		// t.Context ends before the cleanups run, so a request still open then can't hold srv.Close.
		select {
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	notices := runNoticeTurn(ctx, a, "hello", func() {
		a.announceAs("notice", "Model: o:p/next")
		cancel()
	})
	require.Len(t, notices, 1)
	require.True(t, a.promptDropped, "the prompt was not handed back")
	require.Equal(t, []string{"notice"}, historyKinds(a))
	require.Equal(t, []string{"Model: o:p/next"}, announced(a))

	a.announceAs("warning", "hooks: bad matcher")
	require.Equal(t, []string{"notice", "warning"}, historyKinds(a), "the hold outlived the turn")
}

// A turn that fails before the model read its prompt files the prompt, its notices, then the error.
func TestTurnNoticeFilesBetweenAFailedPromptAndItsError(t *testing.T) {
	a := noticeTurnAgent(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":{"message":"the request was refused"}}`)
	})
	notices := runNoticeTurn(t.Context(), a, "hello", nil)
	require.NotEmpty(t, notices)
	want := []string{"user:hello"}
	for _, n := range notices {
		want = append(want, "notice:"+strings.TrimSpace(n.Content))
	}
	want = append(want, "error:the request was refused")
	var got []string
	for _, it := range a.ConversationHistory() {
		got = append(got, it.Kind+":"+it.Text)
	}
	require.Equal(t, want, got)
	requireDisplayHistoryRefetch(t, a, a.ConversationHistory())
}

// An automatic compaction's notice is its compaction record's, not a second line.
func TestTurnNoticeOfACompactionFilesNothingMore(t *testing.T) {
	ls := newSettingsTestSession(t)
	ev := ls.agent.turnNotice("notice", autoCompactNotice)
	require.True(t, ev.Recorded)
	require.Empty(t, historyKinds(ls.agent))

	child := ls.agent.newChildAgent(ls.agent, childSpec{taskId: "task-1", model: ls.agent.Model(), workspace: ls.agent.workspace})
	require.False(t, child.turnNotice("notice", "Retrying").Recorded, "a subagent's lines are its own window's")
}

// A warning raised on every load is filed once while nothing is said, and again after new turns.
func TestLoadWarningIsFiledOnceUntilSomethingIsSaid(t *testing.T) {
	s, _ := newTestServer(t)
	path, err := configdirs.UserSettings()
	require.NoError(t, err)
	testhome.WriteFile(t, path, `{"hooks":{"NotARealEvent":[]}}`)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	require.NoError(t, err)
	ls.agent.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "hi"})
	ls.agent.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "hello"})
	reload := func() *Agent {
		t.Helper()
		s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
		require.Nil(t, s.get(id), "the session was not unloaded")
		ls, err := s.ensureLive(id, "", false)
		require.NoError(t, err)
		return ls.agent
	}

	reload()
	a := reload()
	require.Equal(t, []string{"warning", "user", "assistant", "warning"}, historyKinds(a))
	requireDisplayHistoryRefetch(t, a, a.ConversationHistory())
}

// A daemon warning is filed and sent as the session's, yet leaves a session holding only it untouched.
func TestDaemonWarningIsFiledAndLeavesTheSessionUntouched(t *testing.T) {
	ls := newSettingsTestSession(t)
	ls.agent.announceAs("warning", "hooks: bad matcher\n")

	ev, ok := emittedEvent(ls, "warning")
	require.True(t, ok, "the windows were not told")
	require.Equal(t, "hooks: bad matcher", ev.Content)
	require.True(t, ev.Recorded)
	history := ls.agent.ConversationHistory()
	require.Equal(t, []string{"warning"}, historyKinds(ls.agent))
	requireDisplayHistoryRefetch(t, ls.agent, history)
	require.True(t, untouchedSession(ls.id), "a session holding only the daemon's warning would stay listed and never be swept")
}
