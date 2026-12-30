package piko

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func postSessionCopy(t *testing.T, handler http.Handler, id, action string, body any, remote bool) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/sessions/"+id+"/"+action, bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	if remote {
		r.Header.Set(serverapi.UserHeader, "user")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func requestBranch(t *testing.T, handler http.Handler, id string, body any, remote bool, want int) string {
	t.Helper()
	w := postSessionCopy(t, handler, id, "branch", body, remote)
	if w.Code != want {
		t.Fatalf("branch %+v: got %d, want %d: %s", body, w.Code, want, w.Body)
	}
	if want != http.StatusOK {
		return ""
	}
	var out serverapi.ForkResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Id == "" || out.Id == id {
		t.Fatalf("branch: %+v, %v", out, err)
	}
	return out.Id
}

func branchRevision(t *testing.T, s *appServer, id string) string {
	t.Helper()
	detail, err := s.sessionDetail(id)
	if err != nil {
		t.Fatal(err)
	}
	return detail.HistoryRevision
}

func TestBranchAtDisplayedMessage(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	defer s.shutdownAll("test")
	handler := s.handler()
	id, workspace := NewSessionId(), t.TempDir()
	file := filepath.Join(workspace, "work")
	if err := os.WriteFile(file, []byte("unsaved"), 0600); err != nil {
		t.Fatal(err)
	}
	parent := &Session{Id: id, Workspace: workspace, Model: "o:p/m", PermissionMode: "read-only", RemoteControl: true, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := SaveSession(parent); err != nil {
		t.Fatal(err)
	}
	messages := []parallelworks.ChatMessage{
		{Role: "user", Content: "first"},
		{Role: "user", Content: "<system-reminder>context</system-reminder>"},
		{Role: "assistant", Content: "reading", ReasoningContent: new("thinking"), ToolCalls: []parallelworks.ToolCall{toolCall("call", "Read")}},
		{Role: "tool", ToolCallID: new("call"), Content: "body"},
		{Role: "assistant", Content: "done"},
		{Role: "assistant", Content: "notice"},
		{Role: "user", Content: "second"},
		{Role: "assistant", Content: "later"},
	}
	messages[2].ResponsesOutput = []any{map[string]any{"type": "function_call", "name": "Read", "call_id": "call"}}
	setMessageProperty(&messages[5], displayKindProperty, "notice")
	markTurnEnd(&messages[4], serverapi.TurnEnd{EndedAt: time.Now()})
	markRecap(&messages[4], "recap")
	store := newCheckpointStore(id, workspace)
	for _, i := range []int{0, 6} {
		markMessageId(&messages[i])
		if err := store.begin(chatcontent.Text(messages[i].Content), "", i, messageId(messages[i]), nil, i); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := store.beforeWrite(file); err != nil {
				t.Fatal(err)
			}
		}
		store.end()
	}
	dir, err := store.dirPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "timelines", "timeline-1"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessagesBulk(id, messages); err != nil {
		t.Fatal(err)
	}
	for _, call := range []string{"call", "later"} {
		if err := AppendDecision(id, serverapi.ToolDecision{CallId: call, Status: serverapi.DecisionApproved}); err != nil {
			t.Fatal(err)
		}
	}
	path, err := sessionFilePath(id)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	original, err := s.readSavedTranscript(id, true)
	if err != nil || len(original.history) != 11 {
		t.Fatalf("original history = %+v, %v", original.history, err)
	}
	for _, tc := range []struct {
		name, kind             string
		index, count, provider int
	}{
		{"first prompt", "user", 0, 0, 0},
		{"before tool call", "assistant", 2, 3, 3},
		{"tool result", "assistant", 4, 5, 4},
		{"reply", "assistant", 5, 6, 5},
		{"turn end", "assistant", 6, 7, 5},
		{"recap", "assistant", 7, 8, 5},
		{"display only", "assistant", 8, 9, 5},
		{"later prompt", "user", 9, 9, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copyId := requestBranch(t, handler, id, serverapi.BranchRequest{HistoryIndex: tc.index, Kind: tc.kind, HistoryRevision: branchRevision(t, s, id), ExpectedTotal: len(original.history)}, true, http.StatusOK)
			copy, msgs, _, err := LoadSession(copyId)
			if err != nil || len(msgs) != tc.provider {
				t.Fatalf("provider history = %+v, %v", msgs, err)
			}
			if !copy.RemoteControl || copy.PermissionMode != parent.PermissionMode || copy.Workspace != workspace || copy.Worktree != nil {
				t.Fatalf("header = %+v", copy)
			}
			if _, hidden, err := summarizeSession(copyId); err != nil || hidden {
				t.Fatalf("hidden = %t, %v", hidden, err)
			}
			got, err := s.readSavedTranscript(copyId, true)
			if err != nil || !reflect.DeepEqual(wireHistory(got.history), original.history[:tc.count]) {
				t.Fatalf("branch history = %+v, %v", got.history, err)
			}
			if _, ok := copy.decisions["later"]; ok {
				t.Fatal("a later approval survived")
			}
			branchStore := newCheckpointStore(copyId, workspace)
			checkpoints, err := branchStore.load()
			if err != nil || (tc.count == 0 && len(checkpoints) != 0) || (tc.count > 0 && (len(checkpoints) != 1 || checkpoints[0].Prompt != "first")) {
				t.Fatalf("checkpoints = %+v, %v", checkpoints, err)
			}
			if tc.index == 2 || tc.index == 4 {
				if len(checkpoints[0].Files)+len(checkpoints[0].After) != 0 {
					t.Fatal("a partial turn retained file snapshots")
				}
			} else if tc.count > 0 && len(checkpoints[0].Files) != 1 {
				t.Fatal("completed turn lost its file snapshots")
			}
			if tc.index == 2 && msgs[2].ResponsesOutput != nil {
				t.Fatal("replaying provider output would restore the omitted call")
			}
			branchDir, err := branchStore.dirPath()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(branchDir, "timelines")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("timeline copied: %v", err)
			}
		})
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("parent transcript changed: %v", err)
	}
	if after, err := os.ReadFile(file); err != nil || string(after) != "unsaved" {
		t.Fatalf("workspace changed: %v", err)
	}
	if checkpoints, err := store.load(); err != nil || len(checkpoints) != 2 {
		t.Fatalf("parent checkpoints: %+v, %v", checkpoints, err)
	}
}

func TestBranchDraftImages(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	defer s.shutdownAll("test")
	id := NewSessionId()
	data := encodedPNG(t, 4, 4)
	seedImageSession(t, id, true, multimodalContent("compare [Image #3] with @other.png", []modelimage.Attachment{
		{Data: data, Mime: "image/png"}, {Data: encodedPNG(t, 8, 8), Mime: "image/png"},
	}))
	copy, err := s.branchSession(id, serverapi.BranchRequest{HistoryIndex: 0, Kind: "user", ExpectedTotal: 1, HistoryRevision: branchRevision(t, s, id)}, true)
	if err != nil || len(copy.DraftImages) != 1 {
		t.Fatalf("branch: %+v, %v", copy, err)
	}
	img := copy.DraftImages[0]
	if img.Placeholder != "[Image #3]" || img.Mime != "image/png" || img.PreviewMime == "" || len(img.Preview) == 0 {
		t.Fatalf("draft: %+v", img)
	}
	ls := &liveSession{id: copy.Id}
	attachments, err := ls.imageAttachments([]serverapi.ImageRef{{Placeholder: img.Placeholder, Path: img.Path, Mime: img.Mime}})
	if err != nil || len(attachments) != 1 || !bytes.Equal(attachments[0].Data, data) {
		t.Fatalf("branch attachment: %+v, %v", attachments, err)
	}
}

func TestBranchCompactedHistory(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	defer s.shutdownAll("test")
	handler := s.handler()
	id := NewSessionId()
	seedSession(t, id, "first")
	answer := parallelworks.ChatMessage{Role: "assistant", Content: "answer"}
	if err := AppendMessageAs(id, answer, ""); err != nil {
		t.Fatal(err)
	}
	PersistCompaction(id, []parallelworks.ChatMessage{{Role: "user", Content: compactSummaryMarker + "first"}, answer}, SessionCompaction{Summary: "one"}, nil)
	if err := AppendMessagesBulk(id, []parallelworks.ChatMessage{{Role: "user", Content: "second"}, {Role: "assistant", Content: "two"}}); err != nil {
		t.Fatal(err)
	}
	PersistCompaction(id, []parallelworks.ChatMessage{{Role: "user", Content: compactSummaryMarker + "second"}}, SessionCompaction{Summary: "two", Command: "/compact"}, nil)
	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "third"}, ""); err != nil {
		t.Fatal(err)
	}
	original, err := s.readSavedTranscript(id, true)
	if err != nil || len(original.history) != 7 {
		t.Fatalf("original = %+v, %v", original, err)
	}
	for _, tc := range []struct {
		index    int
		kind     string
		count    int
		provider []string
	}{
		{1, "assistant", 2, []string{"first", "answer"}},
		{2, "assistant", 3, []string{compactSummaryMarker + "first", "answer"}},
		{3, "user", 3, []string{compactSummaryMarker + "first", "answer"}},
		{4, "assistant", 5, []string{compactSummaryMarker + "first", "answer", "second", "two"}},
		{5, "user", 5, []string{compactSummaryMarker + "first", "answer", "second", "two"}},
		{6, "user", 6, []string{compactSummaryMarker + "second"}},
	} {
		copyId := requestBranch(t, handler, id, serverapi.BranchRequest{HistoryIndex: tc.index, Kind: tc.kind, HistoryRevision: branchRevision(t, s, id), ExpectedTotal: 7}, false, http.StatusOK)
		got, err := s.readSavedTranscript(copyId, true)
		if err != nil || !reflect.DeepEqual(got.history, original.history[:tc.count]) {
			t.Fatalf("at %d: history = %+v, %v", tc.index, got.history, err)
		}
		_, msgs, _, err := LoadSession(copyId)
		if err != nil {
			t.Fatal(err)
		}
		var provider []string
		for _, m := range msgs {
			provider = append(provider, chatcontent.Text(m.Content))
		}
		if !reflect.DeepEqual(provider, tc.provider) {
			t.Fatalf("at %d: provider = %v", tc.index, provider)
		}
	}
}

func TestBranchRejectsRewrittenHistoryOfSameLength(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	defer s.shutdownAll("test")
	id := NewSessionId()
	seedSession(t, id, "first timeline")
	original := branchRevision(t, s, id)
	PersistCompaction(id, []parallelworks.ChatMessage{{Role: "user", Content: "second timeline"}}, SessionCompaction{ResetHistory: true}, nil)
	req := serverapi.BranchRequest{HistoryIndex: 0, Kind: "user", ExpectedTotal: 1, HistoryRevision: original}
	requestBranch(t, s.handler(), id, req, false, http.StatusConflict)
	req.HistoryRevision = branchRevision(t, s, id)
	requestBranch(t, s.handler(), id, req, false, http.StatusOK)
}

func TestBranchDropsUnpairedProviderCalls(t *testing.T) {
	msg := parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{toolCall("call", "Read")}, ResponsesOutput: []any{"original call"}}
	if repaired := repairToolCallPairing([]parallelworks.ChatMessage{msg}); repaired[0].ResponsesOutput != nil {
		t.Fatal("unanswered call survived in cached provider output")
	}
}

func TestBranchGuards(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	defer s.shutdownAll("test")
	handler := s.handler()
	id := NewSessionId()
	req := serverapi.BranchRequest{HistoryIndex: 0, Kind: "user", ExpectedTotal: 1, HistoryRevision: "unknown"}
	requestBranch(t, handler, id, req, false, http.StatusNotFound)
	seedSession(t, id, "hello")
	req.HistoryRevision = branchRevision(t, s, id)
	requestBranch(t, handler, id, req, true, http.StatusForbidden)
	invalid := req
	invalid.ExpectedTotal = 2
	requestBranch(t, handler, id, invalid, false, http.StatusConflict)
	invalid = req
	invalid.Kind = "assistant"
	requestBranch(t, handler, id, invalid, false, http.StatusConflict)
	invalid = req
	invalid.HistoryIndex = 1
	requestBranch(t, handler, id, invalid, false, http.StatusUnprocessableEntity)
	requestBranch(t, handler, id, map[string]any{"kind": "user", "expectedTotal": 1, "historyRevision": req.HistoryRevision}, false, http.StatusUnprocessableEntity)

	checkBusy := func(t *testing.T, id string) {
		t.Helper()
		for _, tc := range []struct {
			action string
			body   any
		}{
			{"branch", req},
			{"fork", serverapi.ForkRequest{RequireIdle: true}},
		} {
			w := postSessionCopy(t, handler, id, tc.action, tc.body, true)
			if w.Code != http.StatusConflict || !bytes.Contains(w.Body.Bytes(), []byte("session_busy")) {
				t.Errorf("/%s: got %d, want 409 session_busy: %s", tc.action, w.Code, w.Body)
			}
		}
	}
	t.Run("unloaded limit wait", func(t *testing.T) {
		s.rememberUnload(id, unloadedSession{remoteControl: true, limitWait: &handedOffLimitWait{}})
		checkBusy(t, id)
	})
	t.Run("unloaded child wait", func(t *testing.T) {
		s.rememberUnload(id, unloadedSession{remoteControl: true, taskWaits: []handedOffTaskWait{{Task: "task-1"}}})
		checkBusy(t, id)
	})
	s.rememberUnload(id, unloadedSession{mode: permissions.ModeReadOnly, remoteControl: true})
	copyId := requestBranch(t, handler, id, req, true, http.StatusOK)
	if copy, _, _, err := LoadSession(copyId); err != nil || !copy.RemoteControl || copy.PermissionMode != permissions.ModeReadOnly.String() {
		t.Fatalf("unloaded settings: %+v, %v", copy, err)
	}
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m", RemoteControl: new(true)}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendMessageAs(ls.id, parallelworks.ChatMessage{Role: "user", Content: "hello"}, ""); err != nil {
		t.Fatal(err)
	}
	t.Run("active turn", func(t *testing.T) {
		ls.mu.Lock()
		ls.turnActive = true
		ls.mu.Unlock()
		defer func() { ls.mu.Lock(); ls.turnActive = false; ls.mu.Unlock() }()
		checkBusy(t, ls.id)
	})
	t.Run("queued work", func(t *testing.T) {
		ls.mu.Lock()
		ls.queued = []turnPrompt{{text: "next"}}
		ls.mu.Unlock()
		defer func() { ls.mu.Lock(); ls.queued = nil; ls.mu.Unlock() }()
		checkBusy(t, ls.id)
	})
	t.Run("pending subagent result", func(t *testing.T) {
		ls.agent.subagentsMu.Lock()
		ls.agent.recordSubagentOutcomeLocked(subagentOutcome{id: "task-1", content: "done"})
		ls.agent.subagentsMu.Unlock()
		checkBusy(t, ls.id)
		if got := ls.agent.takePendingSubagentResults(); len(got) != 1 || got[0].id != "task-1" {
			t.Fatalf("pending results after busy responses: %+v", got)
		}
	})
	t.Run("another operation holds the fork window", func(t *testing.T) {
		if err := ls.claimQuietWindow(); err != nil {
			t.Fatal(err)
		}
		defer ls.endFork()
		checkBusy(t, ls.id)
		ls.mu.Lock()
		defer ls.mu.Unlock()
		if !ls.forking {
			t.Fatal("busy response released another operation's fork window")
		}
	})
	requestBranch(t, handler, ls.id, req, true, http.StatusOK)
}
