package code

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// The web relays Stop with no body; a 404 for the unknown session proves the
// handler ran rather than huma refusing the request before it.
func TestInterruptAcceptsAnEmptyBody(t *testing.T) {
	setTestHome(t)
	_, api := humatest.New(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	s.registerRoutes(api)

	resp := api.Post("/v1/sessions/20260924-120000-aaaa/interrupt")
	if resp.Code != http.StatusNotFound || !strings.Contains(resp.Body.String(), "session is not live") {
		t.Fatalf("interrupt with no body = %d %s, want 404 session is not live", resp.Code, resp.Body.String())
	}

	resp = api.Post("/v1/sessions/20260924-120000-aaaa/interrupt", map[string]any{"turnId": "t1"})
	if resp.Code != http.StatusNotFound {
		t.Fatalf("interrupt with a turn id = %d %s, want 404", resp.Code, resp.Body.String())
	}
}

// A client reads a null history as one it has yet to load, so an empty conversation arrives as [].
func TestSessionDetailSendsAnEmptyHistoryAsAList(t *testing.T) {
	s, srv := newTestServer(t)
	saved := NewSessionId()
	if err := SaveSession(&Session{Id: saved, Model: "test", UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	live := NewSessionId()
	if _, err := s.createSession(live, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{saved, live} {
		status, body := do(t, http.MethodGet, srv.URL+"/v1/sessions/"+id, nil)
		if status != http.StatusOK || !strings.Contains(string(body), `"history":[]`) {
			t.Errorf("session %s = %d %s, want an empty history list", id, status, body)
		}
	}
}

// Watchers other than the one that pressed Stop see only the turn's closing
// error, so it must say it was an interrupt rather than read as a failure.
func TestInterruptedTurnEndsWithAFlaggedError(t *testing.T) {
	s, srv := newTestServer(t)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	events, _, unwatch := ls.watch(0, false)
	defer unwatch()

	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/messages", serverapi.MessageRequest{Text: "hello"}); status >= 300 {
		t.Fatalf("message: %d %s", status, body)
	}
	var seen []string
	next := func() serverapi.StreamEvent {
		t.Helper()
		select {
		case ev := <-events:
			seen = append(seen, ev.Type)
			return ev
		case <-time.After(10 * time.Second):
			t.Fatalf("no event within 10s; saw %v", seen)
			return serverapi.StreamEvent{}
		}
	}
	// An event from the agent itself means the turn got past expansion; an
	// interrupt before that ends the turn with "done" and no error at all.
	for ev := next(); ev.Type == serverapi.EventUserMessage || ev.Type == "state"; ev = next() {
	}

	if status, body := do(t, http.MethodPost, srv.URL+"/v1/sessions/"+id+"/interrupt", nil); status != http.StatusNoContent {
		t.Fatalf("interrupt: %d %s", status, body)
	}
	for {
		ev := next()
		if ev.Type == "done" {
			t.Fatalf("an interrupted turn ended with done; saw %v", seen)
		}
		if ev.Type == "error" {
			if !ev.Interrupted {
				t.Fatalf("closing error %q is not flagged as interrupted", ev.Content)
			}
			break
		}
	}
	waitTurnFlagCleared(t, ls)
}

// A compaction keeps only a tail of the conversation in the model's context,
// but a transcript opened later still reads from the first message.
func TestSessionDetailShowsMessagesBeforeCompaction(t *testing.T) {
	user := func(text string) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "user", Content: text}
	}
	assistant := func(text string) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "assistant", Content: text}
	}
	summary := user(compactSummaryMarker + "\n\nsummary")
	compact := func(t *testing.T, id string, legacy bool, kept ...parallelworks.ChatMessage) {
		t.Helper()
		compacted := append([]parallelworks.ChatMessage{{Role: "system", Content: "sys"}, summary}, kept...)
		if !legacy {
			PersistCompaction(id, compacted, SessionCompaction{Summary: "summary", OriginalCount: 10}, nil)
			return
		}
		if err := AppendCompaction(id, SessionCompaction{Summary: "summary", OriginalCount: 10}); err != nil {
			t.Fatalf("AppendCompaction: %v", err)
		}
		for _, msg := range compacted[1:] {
			if err := appendMessageEntry(id, msg, isCompactSummaryMessage(msg), skillActivationMessageMarker(msg), skillActivationMessageName(msg), skillInvocationMessageText(msg), ""); err != nil {
				t.Fatalf("appendMessageEntry: %v", err)
			}
		}
	}
	appendAll := func(t *testing.T, id string, msgs ...parallelworks.ChatMessage) {
		t.Helper()
		for _, msg := range msgs {
			if err := AppendMessageAs(id, msg, ""); err != nil {
				t.Fatalf("AppendMessageAs: %v", err)
			}
		}
	}

	for _, tc := range []struct {
		name  string
		write func(t *testing.T, id string)
		want  []string
	}{
		{
			name: "kept recorded",
			write: func(t *testing.T, id string) {
				appendAll(t, id, user("one"), assistant("two"), user("three"), assistant("four"))
				compact(t, id, false, user("three"), assistant("four"))
				appendAll(t, id, user("five"))
			},
			want: []string{"user:one", "assistant:two", "user:three", "assistant:four", "compaction:summary", "user:five"},
		},
		{
			name: "marker without kept",
			write: func(t *testing.T, id string) {
				appendAll(t, id, user("one"), assistant("two"), user("three"), assistant("four"))
				compact(t, id, true, user("three"), assistant("four"))
				appendAll(t, id, user("three"), assistant("four"))
			},
			want: []string{"user:one", "assistant:two", "user:three", "assistant:four", "compaction:summary", "user:three", "assistant:four"},
		},
		{
			name: "compacted twice",
			write: func(t *testing.T, id string) {
				appendAll(t, id, user("one"), assistant("two"))
				compact(t, id, false, assistant("two"))
				appendAll(t, id, user("three"), assistant("four"))
				compact(t, id, true, assistant("four"))
			},
			want: []string{"user:one", "assistant:two", "compaction:summary", "user:three", "assistant:four", "compaction:summary"},
		},
		{
			name: "rewind drops what it cut",
			write: func(t *testing.T, id string) {
				appendAll(t, id, user("one"), assistant("two"))
				compact(t, id, false, assistant("two"))
				appendAll(t, id, user("three"), assistant("four"))
				PersistCompaction(id, []parallelworks.ChatMessage{summary, assistant("two")}, SessionCompaction{Summary: rewindCompaction, OriginalCount: 4}, nil)
			},
			want: []string{"user:one", "assistant:two", "compaction:summary"},
		},
		{
			name: "rewind into what a compaction kept",
			write: func(t *testing.T, id string) {
				appendAll(t, id, user("one"), assistant("two"), user("three"), assistant("four"))
				compact(t, id, false, user("three"), assistant("four"))
				PersistCompaction(id, []parallelworks.ChatMessage{summary, user("three")}, SessionCompaction{Summary: rewindCompaction, OriginalCount: 4}, nil)
				appendAll(t, id, assistant("five"))
			},
			want: []string{"user:one", "assistant:two", "user:three", "compaction:summary", "assistant:five"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			id := NewSessionId()
			if err := SaveSession(&Session{Id: id, Model: "test", UpdatedAt: time.Now()}); err != nil {
				t.Fatalf("SaveSession: %v", err)
			}
			tc.write(t, id)

			_, messages, _, err := LoadSession(id)
			if err != nil {
				t.Fatalf("LoadSession: %v", err)
			}
			agent := NewAgent(AgentConfig{Workspace: t.TempDir()})
			agent.SetMessages(messages, nil)
			hosted := &appServer{sessions: map[string]*liveSession{id: {id: id, agent: agent, approvals: map[string]*pendingApproval{}}}}
			for name, s := range map[string]*appServer{"saved": {}, "hosted": hosted} {
				detail, err := s.sessionDetail(id)
				if err != nil {
					t.Fatalf("%s sessionDetail: %v", name, err)
				}
				var got []string
				for _, item := range detail.History {
					got = append(got, item.Kind+":"+item.Text)
				}
				if !slices.Equal(got, tc.want) {
					t.Fatalf("%s history = %q, want %q", name, got, tc.want)
				}
			}
		})
	}
}

// A viewer on another host can't read the edited file, so the history numbers each edit's hunk the way a live tool_start does.
func TestSessionHistoryNumbersEditHunks(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "a.go"), []byte("package a\n\nconst x = 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	items := withStartLines([]serverapi.HistoryItem{
		{Kind: "tool_call", ToolName: "EditFile", ToolArgs: `{"path":"a.go","old_string":"const x = 1","new_string":"const x = 2"}`},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"a.go"}`},
		{Kind: "tool_result", Text: "ok"},
	}, workspace)
	if got := items[0].StartLine; got != 3 {
		t.Errorf("edit hunk starts on line %d, want 3", got)
	}
	if items[1].StartLine != 0 || items[2].StartLine != 0 {
		t.Errorf("only an edit is numbered: %+v", items[1:])
	}
}
