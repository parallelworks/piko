package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// backgroundNoticeHead matches a background subagent's notice head, which carries its run time only from a second on; id is a pattern.
func backgroundNoticeHead(id, description, verb string) *regexp.Regexp {
	return regexp.MustCompile(`\[Background subagent ` + id + ` \(` + regexp.QuoteMeta(description) + `\) ` + verb + `( after ((\d+h)?\d+m)?\d+s)?\]`)
}

// Model-authored prompts to a child carry an authorship marker that the display
// layer splits back off; user-typed prompts (/subtask) pass through untouched.
func TestMainAuthoredPromptRoundTrip(t *testing.T) {
	req := SubagentRequest{Prompt: "count the files"}
	marked := mainAuthoredPrompt(taskFromMainMarker, req)
	if marked != "[Task from the main session]\ncount the files" {
		t.Fatalf("marked = %q", marked)
	}
	text, fromMain := splitMainMarker(marked)
	if !fromMain || text != "count the files" {
		t.Errorf("split = %q fromMain=%v, want the bare prompt flagged main", text, fromMain)
	}

	text, fromMain = splitMainMarker(directionFromMainMarker + "\nfocus on cmd/cli")
	if !fromMain || text != "focus on cmd/cli" {
		t.Errorf("direction split = %q fromMain=%v", text, fromMain)
	}

	req.FromUser = true
	if got := mainAuthoredPrompt(followUpFromMainMarker, req); got != "count the files" {
		t.Errorf("user-authored prompt was marked: %q", got)
	}
	text, fromMain = splitMainMarker("plain human prompt")
	if fromMain || text != "plain human prompt" {
		t.Errorf("plain prompt misflagged: %q fromMain=%v", text, fromMain)
	}
}

// The history a child window renders splits authorship markers into FromMain so
// the transcript can label the leader's messages.
func TestMessagesToHistorySplitsMainMarkers(t *testing.T) {
	items := messagesToHistory([]parallelworks.ChatMessage{
		{Role: "user", Content: taskFromMainMarker + "\ncount the files"},
		{Role: "user", Content: "typed by the human"},
	}, nil)
	if len(items) != 2 {
		t.Fatalf("got %d items", len(items))
	}
	if !items[0].FromMain || items[0].Text != "count the files" {
		t.Errorf("task item = %+v, want FromMain with the marker stripped", items[0])
	}
	if items[1].FromMain {
		t.Errorf("human item misflagged: %+v", items[1])
	}
}

// A child spawned through the real Task path receives the authorship marker on
// its task prompt and on Task-resume follow-ups, and its history reports both
// as FromMain; a user-authored (/subtask-style) prompt stays unmarked. Guards the
// wiring, not just the helpers: dropping mainAuthoredPrompt at a call site
// would pass the unit tests but relabel the leader's messages "you".
func TestSpawnedChildPromptsCarryAuthorship(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits,
	})
	parent.modelMetadataLoaded = true

	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "probe", Prompt: "count files"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Prompt: "go deeper", Resume: true}); err != nil {
		t.Fatal(err)
	}
	child := parent.Subagent("task-1")
	if child == nil {
		t.Fatal("child not registered")
	}
	var users []struct {
		text     string
		fromMain bool
	}
	for _, it := range child.ConversationHistory() {
		if it.Kind == "user" {
			users = append(users, struct {
				text     string
				fromMain bool
			}{it.Text, it.FromMain})
		}
	}
	if len(users) != 2 {
		t.Fatalf("child user messages = %+v, want task + follow-up", users)
	}
	if !users[0].fromMain || users[0].text != "count files" {
		t.Errorf("task prompt = %+v, want FromMain with the marker stripped", users[0])
	}
	if !users[1].fromMain || users[1].text != "go deeper" {
		t.Errorf("follow-up = %+v, want FromMain with the marker stripped", users[1])
	}

	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-2", Description: "fork", Prompt: "my own words", Type: "fork", FromUser: true}); err != nil {
		t.Fatal(err)
	}
	fork := parent.Subagent("task-2")
	if fork == nil {
		t.Fatal("fork not registered")
	}
	hist := fork.ConversationHistory()
	var last *struct {
		text     string
		fromMain bool
	}
	for _, it := range hist {
		if it.Kind == "user" {
			last = &struct {
				text     string
				fromMain bool
			}{it.Text, it.FromMain}
		}
	}
	if last == nil || last.fromMain || last.text != "my own words" {
		t.Errorf("fork prompt = %+v, want the user's words unmarked", last)
	}
}

// Children with no definition color get a stable palette color by task id, so
// every subagent is visually distinguishable; a declared color always wins.
func TestAgentColorOrAuto(t *testing.T) {
	if got := agentColorOrAuto("red", "task-1"); got != "red" {
		t.Errorf("declared color overridden: %q", got)
	}
	first := agentColorOrAuto("", "task-1")
	if first == "" {
		t.Fatal("no auto color assigned")
	}
	if again := agentColorOrAuto("", "task-1"); again != first {
		t.Errorf("auto color unstable: %q then %q", first, again)
	}
	if second := agentColorOrAuto("", "task-2"); second == first {
		t.Errorf("consecutive tasks share color %q", first)
	}
	if wrapped := agentColorOrAuto("", "task-9"); wrapped != first {
		t.Errorf("palette does not wrap: task-9 = %q, want %q", wrapped, first)
	}
}

// Delivering queued results emits a transcript event per outcome so the TUI can
// mark the moment the child's words reached the main conversation.
func TestDeliverEmitsSubagentDelivered(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	var events []subagentEventMsg
	a.uiSend = func(msg any) bool {
		if ev, ok := msg.(subagentEventMsg); ok {
			events = append(events, ev)
		}
		return true
	}
	a.subagents = map[string]*Agent{"task-1": {}}
	a.queueSubagentOutcome(subagentOutcome{id: "task-1", description: "probe", content: "  \n438 Go files\nsecond line"}, a.currentSubagentEpoch())
	a.queueSubagentOutcome(subagentOutcome{id: "task-1", description: "probe", content: "hit a blocker", interim: true}, a.currentSubagentEpoch())
	if n := a.deliverPendingSubagentResults(); n != 2 {
		t.Fatalf("delivered %d, want 2", n)
	}
	var delivered []subagentEventMsg
	for _, ev := range events {
		if ev.Type == "subagent_delivered" {
			delivered = append(delivered, ev)
		}
	}
	if len(delivered) != 2 {
		t.Fatalf("delivered events = %d, want 2 (got %+v)", len(delivered), events)
	}
	if delivered[0].Summary != "438 Go files" {
		t.Errorf("completion event = %+v, want first non-empty line preview", delivered[0])
	}
	if delivered[1].Summary != "hit a blocker" {
		t.Errorf("interim event = %+v", delivered[1])
	}
	for i, ev := range delivered {
		if recorded := chatcontent.Text(a.messages[i].Content); ev.Notice != recorded {
			t.Errorf("event %d notice = %q, want the recorded %q", i, ev.Notice, recorded)
		}
	}
}

// A background child's notice records how long it ran, so a resumed transcript shows it too.
func TestDeliveredNoticeRecordsRunTime(t *testing.T) {
	tests := []struct {
		name    string
		outcome subagentOutcome
		verb    string
		head    string
	}{
		{name: "completed", outcome: subagentOutcome{content: "done", elapsed: 179*time.Second + 400*time.Millisecond}, verb: "completed", head: "[Background subagent task-1 (probe) completed after 2m59s]"},
		{name: "failed", outcome: subagentOutcome{err: errors.New("provider overloaded"), elapsed: 4 * time.Second}, verb: "failed", head: "[Background subagent task-1 (probe) failed after 4s]"},
		{name: "under a second", outcome: subagentOutcome{content: "done", elapsed: 300 * time.Millisecond}, verb: "completed", head: "[Background subagent task-1 (probe) completed]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
			tt.outcome.id, tt.outcome.description = "task-1", "probe"
			a.queueSubagentOutcome(tt.outcome, a.currentSubagentEpoch())
			a.deliverPendingSubagentResults()
			head, _, _ := strings.Cut(chatcontent.Text(a.messages[0].Content), "\n")
			if head != tt.head {
				t.Errorf("notice head = %q, want %q", head, tt.head)
			}
			if !backgroundNoticeHead("task-1", "probe", tt.verb).MatchString(head) {
				t.Errorf("backgroundNoticeHead does not match the delivered head %q", head)
			}
		})
	}
}

func TestFailureNoticeSaysASubagentNeverReadItsTask(t *testing.T) {
	signIn := errors.New("Claude Code did not report its sign-in status within 15s; try again")
	for _, tt := range []struct {
		name   string
		err    error
		footer string
	}{
		{"read", signIn, "(pass task-1 as task_id for follow-up work in the same context)"},
		{"never read", unreadTaskError{signIn}, "(pass task-1 as task_id to retry: it never read its task, so a follow-up sends that task again ahead of yours)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
			a.queueSubagentOutcome(subagentOutcome{id: "task-1", description: "/code-review xhigh pr107 --fix", err: tt.err, elapsed: 17 * time.Second}, a.currentSubagentEpoch())
			a.deliverPendingSubagentResults()
			require.Equal(t, "[Background subagent task-1 (/code-review xhigh pr107 --fix) failed after 17s]\nError: "+signIn.Error()+"\n"+tt.footer, chatcontent.Text(a.messages[0].Content))
		})
	}
}

func TestLimitNoticeOffersNoSubagentToResume(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	refused := subagentLimitError{limit: 200, wait: 3 * time.Hour}
	a.queueSubagentOutcome(subagentOutcome{id: "task-201", description: "probe", err: refused}, a.currentSubagentEpoch())
	a.deliverPendingSubagentResults()
	require.Equal(t, "[Background subagent task-201 (probe) failed]\nError: "+refused.Error(), chatcontent.Text(a.messages[0].Content))
}

func TestResumingASubagentThatNeverReadItsTaskSendsTheTaskAgain(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	var reject atomic.Bool
	reject.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "chat/completions") {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()
		if reject.Load() {
			http.Error(w, `{"error":"rejected before reading"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"child answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	parent := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	parent.modelMetadataLoaded = true
	t.Cleanup(func() { parent.Close(t.Context()) })
	lastBody := func() string {
		mu.Lock()
		defer mu.Unlock()
		return bodies[len(bodies)-1]
	}

	require.NoError(t, os.WriteFile(filepath.Join(parent.workspace, "notes.txt"), []byte("notes body"), 0o600))
	const task = "Review pr107 and apply the fixes (--fix). Pasted: @notes.txt"
	_, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "/code-review xhigh pr107 --fix", Prompt: task, refText: "Review pr107", FromUser: true})
	require.Error(t, err)
	_, unread := errors.AsType[unreadTaskError](err)
	require.True(t, unread, "error %v does not say the task went unread", err)
	reject.Store(false)

	_, _, err = parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Prompt: "try again", Resume: true})
	require.NoError(t, err)
	require.Contains(t, lastBody(), task)
	require.Contains(t, lastBody(), "try again")
	require.NotContains(t, lastBody(), "notes body", "a file only the paste names was attached")

	_, _, err = parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Prompt: "one more thing", Resume: true})
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(lastBody(), "Review pr107"), "a task the subagent read is not sent again")
}

func TestSubagentFailureReason(t *testing.T) {
	if got := subagentFailureReason(nil, time.Minute); got != "" {
		t.Errorf("nil error reason = %q", got)
	}
	if got := subagentFailureReason(fmt.Errorf("stream error: %w", context.Canceled), time.Minute); got != "" {
		t.Errorf("cancellation reason = %q, want none (a stop is the user's own action)", got)
	}
	if got := subagentFailureReason(fmt.Errorf("stream error: %w", context.DeadlineExceeded), 10*time.Minute); got != "timed out after 10m0s" {
		t.Errorf("timeout reason = %q", got)
	}
	if got := subagentFailureReason(context.DeadlineExceeded, 0); got != "timed out" {
		t.Errorf("timeout reason without a limit = %q", got)
	}
	if got := subagentFailureReason(stalledError(15*time.Minute), 15*time.Minute); got != "subagent stopped making progress for 15m0s" {
		t.Errorf("stall reason = %q", got)
	}
	if got := subagentFailureReason(errors.New("api error\n  status 500\n"), 0); got != "api error status 500" {
		t.Errorf("multi-line error reason = %q, want it flattened", got)
	}
	long := strings.Repeat("x", 500)
	if got := subagentFailureReason(errors.New(long), 0); len([]rune(got)) > 160 {
		t.Errorf("long error reason not clipped: %d runes", len([]rune(got)))
	}
}

// A child whose turn errors ends its task block with the reason, not just the
// bare usage counts: the Failed row is the only failure surface the user sees
// without the model relaying it.
func TestSubagentEndEventCarriesFailureReason(t *testing.T) {
	setTestHome(t)
	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient("http://127.0.0.1:0"), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits,
	})
	parent.modelMetadataLoaded = true
	// A tool-calling mode of "none" fails the child's turn deterministically
	// before any request leaves the process.
	parent.toolCallingModes = map[string]string{"glm-4.6": "none"}
	var events []subagentEventMsg
	parent.uiSend = func(msg any) bool {
		if ev, ok := msg.(subagentEventMsg); ok {
			events = append(events, ev)
		}
		return true
	}

	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "probe", Prompt: "count files"}); err == nil {
		t.Fatal("expected the child turn to fail")
	}
	var end *subagentEventMsg
	for i, ev := range events {
		if ev.Type == "subagent_end" {
			end = &events[i]
		}
	}
	if end == nil || !end.IsError || end.Interrupted {
		t.Fatalf("no failing subagent_end event in %+v", events)
	}
	if !strings.Contains(end.Summary, "does not support tool calling") {
		t.Errorf("failure summary carries no reason: %q", end.Summary)
	}
	if !strings.Contains(end.Summary, "tool uses") {
		t.Errorf("failure summary lost the usage counts: %q", end.Summary)
	}
}

// Session-picker previews identify a session by its first real prompt; harness-
// written user messages (shell records, delivered subagent results) neither
// title the session nor count as its messages.
func TestListSessionsPreviewSkipsSyntheticMessages(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	if err := SaveSession(&Session{Id: id}); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{
		"<shell-input>pw auth identify-platform</shell-input>\n<shell-stdout>canary</shell-stdout>",
		"count the Go files",
		"[Background subagent task-1 (probe) completed]\n439 files",
	} {
		if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: content}, ""); err != nil {
			t.Fatal(err)
		}
	}
	sums, _, err := ListSessionsAndLeases()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sums {
		if s.Id != id {
			continue
		}
		if s.Preview != "count the Go files" {
			t.Errorf("preview = %q, want the first real prompt", s.Preview)
		}
		if s.Messages != 1 {
			t.Errorf("messages = %d, want only the real prompt counted", s.Messages)
		}
		return
	}
	t.Fatal("session missing from listing")
}

// User-typed messages persist with the author's username; harness- and
// model-authored user-role messages stay unattributed, so future multi-user
// sessions can tell people apart.
func TestSessionMessagesRecordAuthor(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SessionId: NewSessionId()})
	a.username = "bob"
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "count the files"})
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: taskFromMainMarker + "\ndelegated work"})
	a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "done"})

	_, entries, _, _, err := loadSessionEntries(a.sessionId)
	if err != nil {
		t.Fatal(err)
	}
	var authors []string
	for _, e := range entries {
		authors = append(authors, e.Author)
	}
	want := []string{"bob", "", ""}
	if len(authors) != 3 {
		t.Fatalf("entries = %d, want 3", len(authors))
	}
	for i := range want {
		if authors[i] != want[i] {
			t.Errorf("entry %d author = %q, want %q", i, authors[i], want[i])
		}
	}
}

// A finished child releases its conversation buffer (the transcript lives in
// its session file) and transparently reloads it when viewed or prompted, so
// idle children cost no memory mid-session.
func TestFinishedChildHibernatesAndWakes(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"child answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SessionId: NewSessionId(),
	})
	parent.modelMetadataLoaded = true

	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "probe", Prompt: "child q"}); err != nil {
		t.Fatal(err)
	}
	child := parent.subagents["task-1"]
	child.messagesMu.Lock()
	buffered, hibernated := len(child.messages), child.hibernated
	child.messagesMu.Unlock()
	if !hibernated || buffered != 1 {
		t.Fatalf("finished child: hibernated=%v messages=%d, want released buffer with only the system message", hibernated, buffered)
	}

	hist := child.ConversationHistory()
	var texts []string
	for _, it := range hist {
		texts = append(texts, it.Kind+":"+it.Text)
	}
	if len(hist) < 2 || hist[0].Kind != "user" || hist[0].Text != "child q" {
		t.Fatalf("woken history = %v, want the persisted task conversation back", texts)
	}
	child.messagesMu.Lock()
	peeked := child.hibernated && len(child.messages) == 1
	child.messagesMu.Unlock()
	if !peeked {
		t.Fatal("viewing materialized the buffer; a view must be a read-only peek")
	}

	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Prompt: "follow-up", Resume: true}); err != nil {
		t.Fatal(err)
	}
	child.messagesMu.Lock()
	redropped := child.hibernated && len(child.messages) == 1
	child.messagesMu.Unlock()
	if !redropped {
		t.Fatal("follow-up turn did not re-hibernate the child at its end")
	}
	hist = child.ConversationHistory()
	var lastUser string
	for _, it := range hist {
		if it.Kind == "user" {
			lastUser = it.Text
		}
	}
	if lastUser != "follow-up" {
		t.Fatalf("follow-up after hibernation lost context, last user = %q (history %d items)", lastUser, len(hist))
	}
}

// A fork's inherited history persists into its own session file at seed time,
// so it hibernates like any other child and revives whole after a restart.
func TestForkSeedsPersistAndHibernate(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SessionId: NewSessionId(),
	})
	parent.modelMetadataLoaded = true
	if _, err := parent.RunTurn(t.Context(), "the original conversation"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "fork", Prompt: "carry on separately", Type: "fork", FromUser: true}); err != nil {
		t.Fatal(err)
	}
	fork := parent.subagents["task-1"]
	fork.messagesMu.Lock()
	hibernated := fork.hibernated && len(fork.messages) == 1
	fork.messagesMu.Unlock()
	if !hibernated {
		t.Fatal("fork did not hibernate after its task")
	}
	var texts []string
	for _, it := range fork.ConversationHistory() {
		if it.Kind == "user" {
			texts = append(texts, it.Text)
		}
	}
	if len(texts) < 2 || texts[0] != "the original conversation" || texts[len(texts)-1] != "carry on separately" {
		t.Fatalf("hibernated fork history = %v, want inherited conversation plus the fork prompt", texts)
	}
}

// The retention sweep must never delete the session this process is resuming,
// and adopting a session restarts its retention clock.
func TestCleanupSkipsResumedSession(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	if err := SaveSession(&Session{Id: id}); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "old"}, ""); err != nil {
		t.Fatal(err)
	}
	path, err := sessionFilePath(id)
	if err != nil {
		t.Fatal(err)
	}
	stale := time.Now().AddDate(0, 0, -45)
	if err := os.Chtimes(path, stale, stale); err != nil {
		t.Fatal(err)
	}

	CleanupOldSessions(30, id)
	if _, err := os.Stat(path); err != nil {
		t.Fatal("sweep deleted the session it was told to keep")
	}

	TouchSession(id)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(info.ModTime()) > time.Minute {
		t.Fatal("TouchSession did not refresh the mtime")
	}
	CleanupOldSessions(30, "")
	if _, err := os.Stat(path); err != nil {
		t.Fatal("sweep deleted a freshly-touched session")
	}
}

// A spawn that loses the race with /clear must not re-register into the fresh
// conversation.
func TestRegisterSubagentRefusesAfterClear(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	epoch := a.currentSubagentEpoch()
	a.ClearSubagents(t.Context())
	if a.registerSubagent(t.Context(), "task-1", &Agent{}, func() {}, epoch) {
		t.Fatal("stale-epoch registration accepted after ClearSubagents")
	}
	if a.registerSubagent(t.Context(), "task-2", &Agent{}, func() {}, a.currentSubagentEpoch()) != true {
		t.Fatal("current-epoch registration refused")
	}
}

// Delivered subagent notices resume as harness notices, not as the person's
// own messages.
func TestMessagesToHistoryMapsNoticesToNoticeKind(t *testing.T) {
	items := messagesToHistory([]parallelworks.ChatMessage{
		{Role: "user", Content: "[Background subagent task-1 (probe) completed]\n439 files"},
		{Role: "user", Content: "[Message from subagent task-1 (probe) — it is still working]\nblocker"},
		{Role: "user", Content: "typed by the human"},
	}, nil)
	if len(items) != 3 {
		t.Fatalf("got %d items", len(items))
	}
	if items[0].Kind != "notice" || items[1].Kind != "notice" {
		t.Errorf("delivered notices mapped to kinds %q/%q, want notice", items[0].Kind, items[1].Kind)
	}
	if items[2].Kind != "user" {
		t.Errorf("human message mapped to %q", items[2].Kind)
	}
}

// A child window's model/allocation picks are session-scoped: never persisted
// as the user's global defaults.
func TestChildPreferencePicksDoNotPersistGlobally(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, Model: "root-model"})
	root.SaveModelPreference("root-model")
	child := NewAgent(AgentConfig{Workspace: root.workspace, Mode: permissions.ModeBypass, SubagentDepth: 1})
	child.SaveModelPreference("child-model")
	child.SaveAllocationPreference("child-alloc")
	s := config.Load(root.workspace)
	if s.Model == "child-model" {
		t.Error("child model pick persisted as the global default")
	}
	if s.Allocation == "child-alloc" {
		t.Error("child allocation pick persisted as the global default")
	}
}

// A settings toggle that rebuilds the system prompt must preserve a child's
// subagent preamble and specialization.
func TestRebuildSystemPromptKeepsChildSuffix(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, SubagentDepth: 1})
	a.systemPromptSuffix = "\n\n# Your specialization\naudit things"
	a.SetSystemPrompt(buildSystemPrompt(t.Context(), collectInstructionFiles(t.Context(), a.workspace), a.workspace, permissions.ModeBypass, "", a.tools, a.skillsSnapshot(), false) + a.systemPromptSuffix)
	a.rebuildSystemPrompt(t.Context())
	a.messagesMu.Lock()
	prompt := chatcontent.Text(a.messages[0].Content)
	a.messagesMu.Unlock()
	if !strings.Contains(prompt, "audit things") {
		t.Fatal("rebuild dropped the child's specialization suffix")
	}
}

// A hibernated child's transcript peek is cached: repeated views don't re-read
// the session file.
func TestHibernatedPeekIsCached(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SessionId: NewSessionId(),
	})
	parent.modelMetadataLoaded = true
	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "probe", Prompt: "child q"}); err != nil {
		t.Fatal(err)
	}
	child := parent.subagents["task-1"]
	if len(child.ConversationHistory()) == 0 {
		t.Fatal("first peek empty")
	}
	path, err := sessionFilePath(child.sessionId)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// With the file gone, only the cache can answer; a re-read would come back
	// empty.
	if len(child.ConversationHistory()) == 0 {
		t.Fatal("second peek re-read the file instead of using the cache")
	}
}

// A panic escaping a child's turn is recovered at the spawn boundary; the
// turn must still be released or the child reports mid-task forever and every
// later prompt to it blocks.
func TestChildTurnPanicReleasesTurn(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits,
	})
	parent.modelMetadataLoaded = true
	child := parent.newChildAgent(parent, childSpec{taskId: "task-1", model: "glm-4.6", workspace: parent.workspace, mode: permissions.ModeAcceptEdits})

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected the setup panic to propagate")
			}
		}()
		_, _ = runChildTurn(parent, child, t.Context(), SubagentRequest{ID: "task-1"}, taskFromMainMarker, func() { panic("boom") })
	}()

	if child.turnActive() {
		t.Fatal("panicking child turn left the turn held; later prompts would block forever")
	}
}

// An unparseable permissionMode must fail safe to a read-only ceiling, never
// the session's full authority; empty means "track the session" (bypass ceiling).
func TestChildModeCeilingFailsSafe(t *testing.T) {
	if got := childModeCeiling(agentdef.Def{PermissionMode: ""}); got != permissions.ModeBypass {
		t.Errorf("empty permissionMode ceiling = %v, want bypass (tracks session)", got)
	}
	if got := childModeCeiling(agentdef.Def{PermissionMode: "read-only"}); got != permissions.ModeReadOnly {
		t.Errorf("read-only ceiling = %v, want read-only", got)
	}
	if got := childModeCeiling(agentdef.Def{PermissionMode: "acceptEdits"}); got != permissions.ModeReadOnly {
		t.Errorf("invalid permissionMode ceiling = %v, want read-only (fail safe)", got)
	}
}

// Stopping a child queues only its cancellation note, which must not wake the
// session into a continuation turn; a real completion still does.
func TestPendingSubagentWorkIgnoresCanceled(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	a.subagents = map[string]*Agent{"task-1": {}}
	a.queueSubagentOutcome(subagentOutcome{id: "task-1", description: "probe", err: fmt.Errorf("stream error: %w", context.Canceled)}, a.currentSubagentEpoch())
	if a.PendingSubagentWork() {
		t.Fatal("a canceled-only queue must not report pending work")
	}
	a.queueSubagentOutcome(subagentOutcome{id: "task-1", description: "probe", content: "done"}, a.currentSubagentEpoch())
	if !a.PendingSubagentWork() {
		t.Fatal("a real completion must report pending work")
	}
}

// A detached spawn that fails validation before any child registers must still
// surface its error to the model; only /clear (epoch advance) may drop it.
func TestBackgroundSpawnFailureDelivers(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	epoch := a.currentSubagentEpoch()
	a.queueSubagentOutcome(subagentOutcome{id: "task-1", description: "bad", err: errors.New("unknown subagent_type")}, epoch)
	if !a.PendingSubagentWork() {
		t.Fatal("pre-registration spawn failure was dropped")
	}
	if a.deliverPendingSubagentResults() != 1 {
		t.Fatal("spawn failure not delivered")
	}
	text := chatcontent.Text(a.messages[len(a.messages)-1].Content)
	if !strings.Contains(text, "failed]") || !strings.Contains(text, "unknown subagent_type") {
		t.Fatalf("delivered note = %q, want a failure note naming the error", text)
	}

	a.ClearSubagents(t.Context())
	a.queueSubagentOutcome(subagentOutcome{id: "task-2", description: "bad", err: errors.New("boom")}, epoch)
	if a.PendingSubagentWork() {
		t.Fatal("outcome from before /clear must not survive the epoch bump")
	}
}

func TestBackgroundFailureDeliveryIncludesPartialOutput(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	a.queueSubagentOutcome(subagentOutcome{
		id:          "task-1",
		description: "audit",
		content:     "found the unsafe call in parser.go",
		err:         errors.New("provider overloaded"),
	}, a.currentSubagentEpoch())
	if n := a.deliverPendingSubagentResults(); n != 1 {
		t.Fatalf("delivered %d results, want 1", n)
	}
	text := chatcontent.Text(a.messages[len(a.messages)-1].Content)
	for _, want := range []string{"failed]", "provider overloaded", "Partial output:", "found the unsafe call in parser.go"} {
		if !strings.Contains(text, want) {
			t.Fatalf("failure delivery = %q, want %q", text, want)
		}
	}
}

func TestPreservePartialOutputKeepsBackgroundFailureState(t *testing.T) {
	var partial strings.Builder
	partial.WriteString("found one issue")
	cutoff := errors.New("provider overloaded")

	foreground, err := preservePartialOutput(t.Context(), "", cutoff, &partial, false)
	if err != nil || !strings.Contains(foreground, "found one issue") {
		t.Fatalf("foreground partial = %q, err = %v", foreground, err)
	}
	background, err := preservePartialOutput(t.Context(), "", cutoff, &partial, true)
	if !errors.Is(err, cutoff) || !strings.Contains(background, "found one issue") {
		t.Fatalf("background partial = %q, err = %v", background, err)
	}

	var empty strings.Builder
	if content, err := preservePartialOutput(t.Context(), "", cutoff, &empty, false); !errors.Is(err, cutoff) || content != "" {
		t.Fatalf("empty partial became success: content = %q, err = %v", content, err)
	}
}

func TestDelegatedTurnDefaultsAndOptOuts(t *testing.T) {
	if got := effectiveSubagentMaxTurns(0, 0); got != 0 {
		t.Fatalf("default max turns = %d, want 0 (unlimited)", got)
	}
	if got := effectiveSubagentMaxTurns(-1, 0); got != 0 {
		t.Fatalf("unlimited max turns = %d, want 0", got)
	}
	if got := effectiveSubagentMaxTurns(12, 0); got != 12 {
		t.Fatalf("session max turns = %d, want 12", got)
	}
	if got := effectiveSubagentMaxTurns(12, 4); got != 4 {
		t.Fatalf("per-agent max turns = %d, want 4", got)
	}
	if got := effectiveSubagentMaxTurns(12, -1); got != 0 {
		t.Fatalf("per-agent opt-out of the session cap = %d, want 0", got)
	}
	if got := effectiveSubagentTimeout(0, 0); got != 15*time.Minute {
		t.Fatalf("default stall budget = %v, want 15m", got)
	}
	if got := effectiveSubagentTimeout(-1, 0); got != 0 {
		t.Fatalf("unlimited timeout = %v, want 0", got)
	}
	if got := effectiveSubagentTimeout(8, 2); got != 2*time.Minute {
		t.Fatalf("per-agent timeout = %v, want 2m", got)
	}
}

func TestSubagentUsesSessionDefaultsUnlessTypeOverrides(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeBypass,
		SubagentMaxTurns: 8, SubagentTimeoutMinutes: 6,
		Agents: staticAgentCatalog(map[string]agentdef.Def{
			"short": {Name: "short", MaxTurns: 3, TimeoutMinutes: 2},
		}),
	})
	parent.modelMetadataLoaded = true
	parent.autoCompactWindow = 200_000
	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "general", Prompt: "work"}); err != nil {
		t.Fatal(err)
	}
	if child := parent.subagents["task-1"]; child.maxTurns != 8 || child.stallTimeout != 6*time.Minute || child.autoCompactWindow != 200_000 {
		t.Fatalf("general child limits = %d / %v / cap %d", child.maxTurns, child.stallTimeout, child.autoCompactWindow)
	}
	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-2", Description: "short", Prompt: "work", Type: "short"}); err != nil {
		t.Fatal(err)
	}
	if child := parent.subagents["task-2"]; child.maxTurns != 3 || child.stallTimeout != 2*time.Minute {
		t.Fatalf("typed child limits = %d / %v", child.maxTurns, child.stallTimeout)
	}
}

// A child the user canceled draws nothing more, since its stop was drawn when it
// happened; the model alone learns no result is coming.
func TestDeliverCanceledChildSkipsNotice(t *testing.T) {
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	var events []subagentEventMsg
	a.uiSend = func(msg any) bool {
		if ev, ok := msg.(subagentEventMsg); ok {
			events = append(events, ev)
		}
		return true
	}
	a.subagents = map[string]*Agent{"task-1": {}}
	a.queueSubagentOutcome(subagentOutcome{id: "task-1", description: "probe", err: fmt.Errorf("stream error: %w", context.Canceled)}, a.currentSubagentEpoch())
	if n := a.deliverPendingSubagentResults(); n != 1 {
		t.Fatalf("delivered %d, want 1", n)
	}
	for _, ev := range events {
		if ev.Type == "subagent_delivered" {
			t.Fatalf("canceled child still emitted a delivery notice: %+v", ev)
		}
	}
	last := a.messages[len(a.messages)-1]
	text := chatcontent.Text(last.Content)
	if !strings.Contains(text, "interrupted by the user") || strings.Contains(text, "stream error") {
		t.Fatalf("model note = %q, want a clean interruption note without the raw cancel error", text)
	}
	if !isSyntheticUserMessage(text) {
		t.Error("interruption note must read as synthetic, not a typed message")
	}
}

// Model resolution for a delegated task: session model → subagent default →
// definition's model → the Task call's model. Forks stay on the session model
// because they continue its conversation.
func TestSubagentModelResolutionOrder(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	newParent := func() *Agent {
		a := NewAgent(AgentConfig{
			Client: parallelworks.NewClient(srv.URL), Model: "session/model",
			Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits,
			Agents: staticAgentCatalog(map[string]agentdef.Def{
				"typed": {Name: "typed", Model: "def/model"},
				"plain": {Name: "plain"},
			}),
		})
		a.modelMetadataLoaded = true
		return a
	}

	// No default set: a child inherits the session's model.
	parent := newParent()
	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "d", Prompt: "p"}); err != nil {
		t.Fatal(err)
	}
	if got := parent.subagents["task-1"].model; got != "session/model" {
		t.Fatalf("no default: child model = %q, want the session's", got)
	}

	// Default set: an untyped child takes it over the session's.
	noSaveErr(t, settings.SaveCodeSubagentModel("default/model"))
	parent = newParent()
	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-2", Description: "d", Prompt: "p"}); err != nil {
		t.Fatal(err)
	}
	if got := parent.subagents["task-2"].model; got != "default/model" {
		t.Fatalf("default: child model = %q, want the subagent default", got)
	}

	// A definition's model wins over the default.
	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-3", Description: "d", Prompt: "p", Type: "typed"}); err != nil {
		t.Fatal(err)
	}
	if got := parent.subagents["task-3"].model; got != "def/model" {
		t.Fatalf("definition: child model = %q, want the def's", got)
	}

	// The per-call model wins over everything.
	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-4", Description: "d", Prompt: "p", Type: "typed", Model: "call/model"}); err != nil {
		t.Fatal(err)
	}
	if got := parent.subagents["task-4"].model; got != "call/model" {
		t.Fatalf("per-call: child model = %q, want the call's", got)
	}

	// A fork continues this conversation, so it keeps the session's model.
	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-5", Description: "fork", Prompt: "p", Type: "fork", FromUser: true}); err != nil {
		t.Fatal(err)
	}
	if got := parent.subagents["task-5"].model; got != "session/model" {
		t.Fatalf("fork: child model = %q, want the session's", got)
	}
}

// A running child's permission mode tracks the session mid-flight: widening
// (shift+tab to accept-edits) reaches it, and narrowing reaches it too. A
// definition's requested mode remains its ceiling, and it can never exceed the
// session.
func TestRunningChildTracksSessionPermissionMode(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "m",
		Workspace: t.TempDir(), Mode: permissions.ModeReadOnly,
		Agents: staticAgentCatalog(map[string]agentdef.Def{
			"scout": {Name: "scout", PermissionMode: "read-only"},
		}),
	})
	parent.modelMetadataLoaded = true

	// An untyped child declares no ceiling, so it simply follows the session.
	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "d", Prompt: "p"}); err != nil {
		t.Fatal(err)
	}
	child := parent.subagents["task-1"]
	if got := child.engine.Mode(); got != permissions.ModeReadOnly {
		t.Fatalf("child starts at %v, want the session's read-only", got)
	}

	// Widen the session the way shift+tab does — the running child follows.
	parent.engine.SetMode(permissions.ModeAcceptEdits)
	if got := child.engine.Mode(); got != permissions.ModeAcceptEdits {
		t.Fatalf("after widening the session, child = %v, want accept-edits", got)
	}

	// Narrow it: the child narrows immediately.
	parent.engine.SetMode(permissions.ModeReadOnly)
	if got := child.engine.Mode(); got != permissions.ModeReadOnly {
		t.Fatalf("after narrowing the session, child = %v, want read-only", got)
	}

	parent.engine.SetMode(permissions.ModeBypass)

	// A custom definition asking for read-only keeps that ceiling even when the
	// session is wider.
	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-2", Description: "d", Prompt: "p", Type: "scout"}); err != nil {
		t.Fatal(err)
	}
	scout := parent.subagents["task-2"]
	if got := scout.engine.Mode(); got != permissions.ModeReadOnly {
		t.Fatalf("scout = %v, want its read-only ceiling under a bypass session", got)
	}
	// And the untyped child rose with the session, never above it.
	if got := child.engine.Mode(); got != permissions.ModeBypass {
		t.Fatalf("untyped child = %v, want it to follow the session to bypass", got)
	}
}

func TestExploreInheritsBypassForOutsideReads(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	explore, _ := root.agents.lookup("explore")
	def := explore.def
	mode, _ := clampChildMode(root.engine.Mode(), def)
	child := root.newChildAgent(root, childSpec{
		taskId: "task-1", model: "m", workspace: root.workspace,
		mode: mode, ceiling: childModeCeiling(def), deny: def.Disallowed,
	})

	if got := child.engine.Mode(); got != permissions.ModeReadOnly {
		t.Fatalf("explore mode = %v, want read-only safety ceiling", got)
	}
	outside := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(outside, []byte("outside worktree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	read, ok := child.tools.tool("ReadFile").(*ReadFileTool)
	if !ok {
		t.Fatal("explore child has no ReadFile tool")
	}
	prompts := 0
	read.access.confirm = func(context.Context, string, string, string) approval.Answer {
		prompts++
		return approval.Answer{DenyMessage: "unexpected prompt"}
	}
	res, err := read.ExecuteResult(t.Context(), json.RawMessage(fmt.Sprintf(`{"path":%q}`, outside)))
	if err != nil {
		t.Fatal(err)
	}
	if prompts != 0 || !strings.Contains(res.Text, "outside worktree") {
		t.Fatalf("bypass parent did not silently authorize explore read: prompts=%d result=%q", prompts, res.Text)
	}

	bash, ok := child.tools.tool("Bash").(*BashTool)
	if !ok {
		t.Fatal("explore child has no Bash tool")
	}
	out, err := bash.Execute(t.Context(), json.RawMessage(`{"command":"touch should-not-exist"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "command blocked") {
		t.Fatalf("bypass parent widened explore's shell safety: %q", out)
	}
}

type createIssueTool struct{}

func (createIssueTool) Name() string               { return "mcp__github__create_issue" }
func (createIssueTool) Description() string        { return "create an issue" }
func (createIssueTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (createIssueTool) Execute(context.Context, json.RawMessage) (string, error) {
	return "created", nil
}

// A subagent can't wait for the user, so its denials don't tell it to; the root's do.
func TestDeniedCallWordingFollowsTheAgent(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(outside, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, tool, args, reason string
		askHook                  bool
	}{
		{"a shell command", "Bash", `{"command":"echo hello"}`, "shell command", false},
		{"a read outside the workspace", "ReadFile", fmt.Sprintf(`{"path":%q}`, outside), outsideFileConfirmReason, false},
		{"an MCP call", "mcp__github__create_issue", `{}`, "MCP tool", false},
		{"a call a PreToolUse hook asks about", "mcp__github__create_issue", `{}`, "requested by PreToolUse hook", true},
	}
	for _, tc := range cases {
		for _, feedback := range []string{"", "use the staging bucket"} {
			t.Run(fmt.Sprintf("%s, feedback %q", tc.name, feedback), func(t *testing.T) {
				setTestHome(t)
				var reasons []string
				root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
				if tc.askHook {
					root.AttachHooks(decisionHooks(t, "PreToolUse", "ask"))
				}
				root.mcpTools = []ToolImpl{createIssueTool{}}
				root.uiSend = func(msg any) bool {
					if req, ok := msg.(confirmRequestMsg); ok {
						reasons = append(reasons, req.Reason)
						req.Result <- approval.Answer{DenyMessage: feedback}
					}
					return true
				}
				root.SetInteractiveCallbacks(func(_ context.Context, _, _, reason string) approval.Answer {
					reasons = append(reasons, reason)
					return approval.Answer{DenyMessage: feedback}
				}, nil, nil)
				child := root.newChildAgent(root, childSpec{
					taskId: "task-1", model: "m", workspace: root.workspace,
					mode: permissions.ModeAcceptEdits, ceiling: permissions.ModeBypass,
				})
				child.SetInteractiveCallbacks(root.subagentConfirmFunc(t.Context(), SubagentRequest{ID: "task-1", Description: "deploy"}, child), nil, nil)

				call := parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: tc.tool, Arguments: tc.args}}
				for _, who := range []struct {
					name  string
					agent *Agent
					want  string
				}{
					{"root", root, serverapi.RejectedToolUse(feedback)},
					{"subagent", child, serverapi.SubagentRejectedToolUse(feedback)},
				} {
					reasons = nil
					result, err := who.agent.currentTools().Execute(t.Context(), call)
					if err != nil {
						t.Fatal(err)
					}
					if len(reasons) != 1 || reasons[0] != tc.reason {
						t.Fatalf("%s prompts = %q, want one for %q", who.name, reasons, tc.reason)
					}
					if result.Text != who.want {
						t.Errorf("%s result = %q, want %q", who.name, result.Text, who.want)
					}
				}
			})
		}
	}
}

func TestSubagentsShareSessionReadApprovals(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	root.uiSend = func(msg any) bool {
		req, ok := msg.(confirmRequestMsg)
		if !ok {
			return true
		}
		req.Result <- approval.Answer{Allowed: true, AllowDir: true}
		return true
	}
	first := root.newChildAgent(root, childSpec{
		taskId: "task-1", model: "m", workspace: root.workspace,
		mode: permissions.ModeAcceptEdits, ceiling: permissions.ModeBypass,
	})
	second := root.newChildAgent(root, childSpec{
		taskId: "task-2", model: "m", workspace: root.workspace,
		mode: permissions.ModeAcceptEdits, ceiling: permissions.ModeBypass,
	})

	outside := t.TempDir()
	target := filepath.Join(outside, "notes.txt")
	if err := os.WriteFile(target, []byte("shared approval\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	confirm := root.subagentConfirmFunc(t.Context(), SubagentRequest{ID: "task-1", Description: "first"}, first)
	if r := confirm(t.Context(), "ReadFile", "ReadFile "+target, outsideFileConfirmReason); !r.Allowed {
		t.Fatalf("read approval denied: %s", r.DenyMessage)
	}

	read, ok := second.tools.tool("ReadFile").(*ReadFileTool)
	if !ok {
		t.Fatal("second child has no ReadFile tool")
	}
	prompts := 0
	read.access.confirm = func(context.Context, string, string, string) approval.Answer {
		prompts++
		return approval.Answer{DenyMessage: "unexpected prompt"}
	}
	res, err := read.ExecuteResult(t.Context(), json.RawMessage(fmt.Sprintf(`{"path":%q}`, target)))
	if err != nil {
		t.Fatal(err)
	}
	if prompts != 0 || !strings.Contains(res.Text, "shared approval") {
		t.Fatalf("sibling did not honor the session read approval: prompts=%d result=%q", prompts, res.Text)
	}
}

// The session picker is cross-workspace, and a non-isolated child persists the
// workspace it ran in, so a resume can hand rehydration a path that is a real
// checkout. Only a pw-subagent temp worktree may be revived as isolated and
// re-tracked for reaping — the reaper runs `git worktree remove --force`, which
// deletes the directory it is pointed at.
// initTestRepo builds a git repo with a committed packages/web subdirectory and
// a committed .gitignore for dist/, or skips when git isn't available.
func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Skipf("git unavailable: %v: %s", err, out)
		}
	}
	git("init", "-q")
	git("config", "user.email", "t@example.com")
	git("config", "user.name", "t")
	if err := os.MkdirAll(filepath.Join(dir, "packages", "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "packages", "web", "index.ts"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("dist/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-qm", "init")
	return dir
}

// When an isolation:worktree spawn can't create its worktree (not a git repo,
// disk full, …), the child must fail safe to read-only rather than run at the
// definition's authority against the user's real tree.
func TestSpawnIsolationFailureFailsSafeReadOnly(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "m",
		Workspace: t.TempDir(), Mode: permissions.ModeBypass, // a plain temp dir: worktree add fails
		Agents: staticAgentCatalog(map[string]agentdef.Def{
			"iso": {Name: "iso", Isolation: "worktree", PermissionMode: "accept-edits"},
		}),
	})
	parent.modelMetadataLoaded = true

	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "d", Prompt: "p", Type: "iso"}); err != nil {
		t.Fatal(err)
	}
	child := parent.subagents["task-1"]
	if child == nil {
		t.Fatal("child was not registered")
	}
	if got := child.engine.Mode(); got != permissions.ModeReadOnly {
		t.Fatalf("isolation-failed child runs at %v against the real tree, want read-only fail-safe", got)
	}
}

// A stray dot-named transcript (`..jsonl` → id ".", `...jsonl` → "..") must never
// let the retention sweep RemoveAll the whole session store or its parent.
func TestCleanupSkipsDotNamedTranscripts(t *testing.T) {
	setTestHome(t)
	dir, err := SessionDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	recent := filepath.Join(dir, "keep.jsonl") // recent → must survive the sweep
	if err := os.WriteFile(recent, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(0, 0, -10)
	for _, name := range []string{"..jsonl", "...jsonl"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}

	CleanupOldSessions(1, "")

	if _, err := os.Stat(recent); err != nil {
		t.Errorf("a stray dot-named transcript wiped the store (a recent session was deleted): %v", err)
	}
}

// A session launched from a repo subdirectory must run an isolated child at the
// matching subpath of the worktree checkout, not the repo root, so relative
// paths keep resolving and the child's scope isn't silently widened.
func TestAddSubagentWorktreeMapsSubpath(t *testing.T) {
	repo := initTestRepo(t)
	wt, err := addSubagentWorktree(context.Background(), filepath.Join(repo, "packages", "web"), settings.WorktreeBaseHead)
	if err != nil {
		t.Fatalf("addSubagentWorktree: %v", err)
	}
	defer os.RemoveAll(filepath.Dir(wt.dir))
	if wt.workspace == wt.dir {
		t.Fatalf("child workspace not mapped to a subpath; got the checkout root %q", wt.dir)
	}
	rel, err := filepath.Rel(wt.dir, wt.workspace)
	if err != nil || rel != filepath.Join("packages", "web") {
		t.Errorf("child workspace = %q, want <root>/packages/web (rel=%q)", wt.workspace, rel)
	}
	if st, err := os.Stat(wt.workspace); err != nil || !st.IsDir() {
		t.Errorf("mapped workspace does not exist: %v", err)
	}
	// The checkout root is still what removal keys on.
	if !isSubagentWorktreePath(wt.workspace) {
		t.Error("a subpath of the worktree was not recognized as isolated")
	}
}

func TestAddSubagentWorktreeMapsASubpathThatStartsWithASpace(t *testing.T) {
	repo := initTestRepo(t)
	testhome.WriteFile(t, filepath.Join(repo, " web", "f"), "x")
	testhome.Git(t, repo, "add", ".")
	testhome.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "web")
	wt, err := addSubagentWorktree(t.Context(), filepath.Join(repo, " web"), settings.WorktreeBaseHead)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(filepath.Dir(wt.dir))
	if want := filepath.Join(wt.dir, " web"); wt.workspace != want {
		t.Errorf("child workspace = %q, want %q", wt.workspace, want)
	}
}

// A throwaway worktree whose only leftovers are gitignored build/test caches is
// still reaped: keeping it would leak the temp checkout and its git-worktree
// registration in the user's repo. Tracked edits (a separate test) still block
// removal.
func TestRemoveSubagentWorktreeReapsIgnoredOnlyContent(t *testing.T) {
	repo := initTestRepo(t)
	wt, err := addSubagentWorktree(context.Background(), repo, settings.WorktreeBaseHead)
	if err != nil {
		t.Fatalf("addSubagentWorktree: %v", err)
	}
	defer os.RemoveAll(filepath.Dir(wt.dir))
	dist := filepath.Join(wt.dir, "dist")
	if err := os.MkdirAll(dist, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "report.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !removeSubagentWorktreeIfClean(t.Context(), repo, wt, nil) {
		t.Error("worktree with only gitignored content was not reaped; it would leak")
	}
	if _, err := os.Stat(filepath.Dir(wt.dir)); !os.IsNotExist(err) {
		t.Errorf("worktree's temp directory survived reaping (stat err = %v)", err)
	}
}

// A tracked, uncommitted change is real work and must keep the worktree alive.
func TestRemoveSubagentWorktreeKeepsTrackedChanges(t *testing.T) {
	repo := initTestRepo(t)
	wt, err := addSubagentWorktree(context.Background(), repo, settings.WorktreeBaseHead)
	if err != nil {
		t.Fatalf("addSubagentWorktree: %v", err)
	}
	defer os.RemoveAll(filepath.Dir(wt.dir))
	// index.ts is tracked (committed by initTestRepo); modifying it is real work.
	if err := os.WriteFile(filepath.Join(wt.dir, "packages", "web", "index.ts"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if removeSubagentWorktreeIfClean(t.Context(), repo, wt, nil) {
		t.Error("worktree with an uncommitted tracked change was reaped")
	}
	if _, err := os.Stat(wt.dir); err != nil {
		t.Errorf("worktree with real work was deleted: %v", err)
	}
}

// The session-close reap removes a tracked worktree that holds no work.
func TestReapCleanSubagentWorktreesRemovesCleanWorktree(t *testing.T) {
	repo := initTestRepo(t)
	root := NewAgent(AgentConfig{Workspace: repo, Mode: permissions.ModeBypass})
	wt, err := addSubagentWorktree(context.Background(), repo, settings.WorktreeBaseHead)
	if err != nil {
		t.Skipf("worktree add: %v", err)
	}
	root.trackSubagentWorktree("task-1", wt)
	root.reapCleanSubagentWorktrees(t.Context())
	if _, err := os.Stat(wt.dir); !os.IsNotExist(err) {
		t.Errorf("clean worktree was not reaped on close (stat err = %v)", err)
	}
}

// A worktree kept past a restart still goes with the session once it holds no work, and one holding the subagent's own commit stays.
func TestReapRemovesACleanWorktreeKeptPastARestart(t *testing.T) {
	setTestHome(t)
	repo := initTestRepo(t)
	parentId := NewSessionId()
	if err := SaveSession(&Session{Id: parentId, Workspace: repo}); err != nil {
		t.Fatal(err)
	}
	worktrees := map[string]string{}
	for _, taskId := range []string{"task-1", "task-2"} {
		wt, err := addSubagentWorktree(t.Context(), repo, settings.WorktreeBaseHead)
		if err != nil {
			t.Fatal(err)
		}
		worktrees[taskId] = wt.dir
		childId := SubagentSessionId(parentId, taskId)
		if err := SaveSession(&Session{Id: childId, Description: taskId, Workspace: wt.workspace}); err != nil {
			t.Fatal(err)
		}
		if err := AppendMessageAs(childId, parallelworks.ChatMessage{Role: "user", Content: "earlier work"}, ""); err != nil {
			t.Fatal(err)
		}
	}
	testhome.CommitEmpty(t, worktrees["task-2"], "the subagent's work")

	a := NewAgent(AgentConfig{Workspace: repo, Mode: permissions.ModeBypass, SessionId: parentId})
	a.rehydrateSubagents(t.Context())
	a.reapCleanSubagentWorktrees(t.Context())

	if _, err := os.Stat(worktrees["task-1"]); !os.IsNotExist(err) {
		t.Errorf("the clean worktree outlived its session: %v", err)
	}
	if _, err := os.Stat(worktrees["task-2"]); err != nil {
		t.Errorf("the worktree holding a commit was removed: %v", err)
	}
}

func TestRehydrateOnlyTreatsTempWorktreesAsIsolated(t *testing.T) {
	setTestHome(t)
	realCheckout := t.TempDir()
	tempWorktree := filepath.Join(t.TempDir(), "pw-subagent-abc123", "wt")
	if err := os.MkdirAll(tempWorktree, 0o700); err != nil {
		t.Fatal(err)
	}
	parentId := NewSessionId()
	if err := SaveSession(&Session{Id: parentId}); err != nil {
		t.Fatal(err)
	}
	for taskId, workspace := range map[string]string{"task-1": realCheckout, "task-2": tempWorktree} {
		childId := SubagentSessionId(parentId, taskId)
		if err := SaveSession(&Session{Id: childId, Description: taskId, Workspace: workspace}); err != nil {
			t.Fatal(err)
		}
		if err := AppendMessageAs(childId, parallelworks.ChatMessage{Role: "user", Content: "earlier work"}, ""); err != nil {
			t.Fatal(err)
		}
	}

	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, SessionId: parentId})
	a.rehydrateSubagents(t.Context())

	systemPrompt := func(child *Agent) string {
		child.messagesMu.Lock()
		defer child.messagesMu.Unlock()
		return chatcontent.Text(child.messages[0].Content)
	}

	plain := a.subagents["task-1"]
	if plain == nil {
		t.Fatal("child in a plain directory was not revived")
	}
	if plain.workspace != a.workspace {
		t.Errorf("revived workspace = %q, want the session's %q", plain.workspace, a.workspace)
	}
	if strings.Contains(systemPrompt(plain), "isolated git worktree") {
		t.Error("a child in a plain directory was framed as running in an isolated worktree")
	}
	if _, tracked := a.subagentWorktrees["task-1"]; tracked {
		t.Error("a real checkout was tracked for worktree reaping")
	}

	isolated := a.subagents["task-2"]
	if isolated == nil {
		t.Fatal("child in a temp worktree was not revived")
	}
	if isolated.workspace != tempWorktree {
		t.Errorf("isolated child workspace = %q, want its worktree %q", isolated.workspace, tempWorktree)
	}
	if !strings.Contains(systemPrompt(isolated), "isolated git worktree") {
		t.Error("a revived worktree child lost its isolation framing")
	}
	if _, tracked := a.subagentWorktrees["task-2"]; !tracked {
		t.Error("a revived worktree was not re-tracked for reaping")
	}

	// The removal guard keys on this: a path outside a pw-subagent temp parent is
	// never treated as a throwaway worktree. TestRemoveSubagentWorktreeRefusesNonTempCheckout
	// proves the guard actually prevents a force-delete.
	if isSubagentWorktreePath(realCheckout) {
		t.Error("a real checkout was recognized as a throwaway worktree")
	}
}

// removeSubagentWorktreeIfClean must refuse to force-delete a checkout that is
// not one of our temp worktrees, even when it is a clean, registered git
// worktree that would otherwise pass the status/HEAD checks.
func TestRemoveSubagentWorktreeRefusesNonTempCheckout(t *testing.T) {
	repo := initTestRepo(t)
	plain := filepath.Join(t.TempDir(), "sibling-checkout")
	if out, err := exec.CommandContext(t.Context(), "git", "-C", repo, "worktree", "add", "--detach", plain).CombinedOutput(); err != nil {
		t.Skipf("git worktree add: %v: %s", err, out)
	}
	// Clean and at HEAD: only the pw-subagent path guard stops removal here, and
	// without it `git worktree remove --force` would delete a real checkout.
	if removeSubagentWorktreeIfClean(t.Context(), repo, subagentWorktree{dir: plain, startHead: gitHead(t.Context(), repo)}, nil) {
		t.Error("removed a worktree outside a pw-subagent temp parent")
	}
	if _, err := os.Stat(plain); err != nil {
		t.Errorf("a checkout outside the temp layout was deleted: %v", err)
	}
}

// A child that ran as a restricted type whose definition is gone on revive
// (renamed, or the session resumed in another workspace) must not be revived at
// the session's full authority; fork and untyped children keep tracking it.
// A nested child (Depth > 1) persists flat under the root, so its intermediate
// parent's narrower scope can't be recovered on resume. Reviving it must fail
// safe to read-only with capability tools denied, never re-grant the definition's
// full scope against the root.
func TestRehydrateFailsSafeForNestedChild(t *testing.T) {
	setTestHome(t)
	parentId := NewSessionId()
	if err := SaveSession(&Session{Id: parentId}); err != nil {
		t.Fatal(err)
	}
	childId := SubagentSessionId(parentId, "task-2")
	if err := SaveSession(&Session{Id: childId, Description: "task-2", AgentType: "helper", Depth: 2}); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessageAs(childId, parallelworks.ChatMessage{Role: "user", Content: "x"}, ""); err != nil {
		t.Fatal(err)
	}

	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, SessionId: parentId, Agents: staticAgentCatalog(map[string]agentdef.Def{
		"helper": {Name: "helper", Tools: []string{"WebFetch"}, PermissionMode: "accept-edits"},
	})})
	a.rehydrateSubagents(t.Context())

	child := a.subagents["task-2"]
	if child == nil {
		t.Fatal("nested child was not revived")
	}
	if got := child.engine.Mode(); got != permissions.ModeReadOnly {
		t.Errorf("nested child revived at %s, want read-only fail-safe", got)
	}
	if hasTool(child.currentTools().Definitions(), "WebFetch") {
		t.Error("nested child kept WebFetch; its parent's scope is unknown, so capability tools must be denied")
	}
}

func TestRehydrateFailsSafeWhenTypeDefinitionMissing(t *testing.T) {
	setTestHome(t)
	parentId := NewSessionId()
	if err := SaveSession(&Session{Id: parentId}); err != nil {
		t.Fatal(err)
	}
	for taskId, agentType := range map[string]string{"task-1": "scanner", "task-2": "fork", "task-3": ""} {
		childId := SubagentSessionId(parentId, taskId)
		if err := SaveSession(&Session{Id: childId, Description: taskId, AgentType: agentType}); err != nil {
			t.Fatal(err)
		}
		if err := AppendMessageAs(childId, parallelworks.ChatMessage{Role: "user", Content: "earlier work"}, ""); err != nil {
			t.Fatal(err)
		}
	}

	// Session at full authority, with no definition resolving "scanner".
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, SessionId: parentId})
	a.rehydrateSubagents(t.Context())

	if missing := a.subagents["task-1"]; missing == nil {
		t.Fatal("typed child was not revived")
	} else if got := missing.engine.Mode(); got != permissions.ModeReadOnly {
		t.Errorf("child whose type definition is missing revived at %s, want read-only fail-safe", got)
	} else {
		// Read-only still permits Task/WebFetch/SendMessage, so the fail-safe must
		// also deny the capability-granting tools whose scope the lost definition
		// may have withheld.
		defs := missing.currentTools().Definitions()
		for _, name := range []string{"Task", "WebFetch", "SendMessage"} {
			if hasTool(defs, name) {
				t.Errorf("lost-definition child kept %s; expected it denied under the fail-safe", name)
			}
		}
	}
	if forked := a.subagents["task-2"]; forked == nil {
		t.Fatal("fork child was not revived")
	} else if got := forked.engine.Mode(); got != permissions.ModeBypass {
		t.Errorf("fork revived at %s, want the session's mode (fork is not a restricted type)", got)
	}
	if general := a.subagents["task-3"]; general == nil {
		t.Fatal("general-purpose child was not revived")
	} else if got := general.engine.Mode(); got != permissions.ModeBypass {
		t.Errorf("untyped child revived at %s, want the session's mode", got)
	}
}

// rehydrateSubagents revives children before the root's MCP servers connect, so
// a revived child must reflect the root's live tool set at turn time rather than
// the empty set it was built with.
// A definition with an unparseable permissionMode or isolation must be rejected
// at spawn, never silently run at the session's full authority (mode) or in the
// shared tree its author believed was sandboxed (isolation).
func TestSpawnRejectsInvalidDefinitionFields(t *testing.T) {
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, Agents: staticAgentCatalog(map[string]agentdef.Def{
		"badmode": {Name: "badmode", PermissionMode: "nonsense"},
		"badiso":  {Name: "badiso", Isolation: "worktre"},
	})})
	if _, err := root.runSubagentBlocking(context.Background(), SubagentRequest{ID: "task-1", Type: "badmode", Prompt: "x"}); err == nil || !strings.Contains(err.Error(), "invalid permissionMode") {
		t.Errorf("unparseable permissionMode not rejected: %v", err)
	}
	if _, err := root.runSubagentBlocking(context.Background(), SubagentRequest{ID: "task-2", Type: "badiso", Prompt: "x"}); err == nil || !strings.Contains(err.Error(), "invalid isolation") {
		t.Errorf("unparseable isolation not rejected: %v", err)
	}
}

// A child may resume only children it spawned. A sibling naming another child's
// task_id in the flat root registry must be rejected, so a restricted agent
// cannot proxy work through a more-privileged sibling.
func TestResumeRejectsCrossSiblingResume(t *testing.T) {
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	epoch := root.currentSubagentEpoch()
	victim := root.newChildAgent(root, childSpec{taskId: "task-1", workspace: root.workspace, mode: permissions.ModeBypass})
	root.registerSubagent(t.Context(), "task-1", victim, func() {}, epoch)
	attacker := root.newChildAgent(root, childSpec{taskId: "task-2", workspace: root.workspace, mode: permissions.ModeReadOnly})
	root.registerSubagent(t.Context(), "task-2", attacker, func() {}, epoch)

	if victim.spawnedBy != root || attacker.spawnedBy != root {
		t.Fatal("children should record their spawner")
	}
	_, err := attacker.resumeSubagentBlocking(context.Background(), SubagentRequest{ID: "task-1", Prompt: "run bypass", Resume: true})
	if err == nil {
		t.Fatal("a sibling was allowed to resume a child it did not spawn")
	}
	if !strings.Contains(err.Error(), "no live subagent") {
		t.Errorf("unexpected error resuming an unowned sibling: %v", err)
	}
}

// A mid-session tool rebuild (a subagent settings toggle reading the registry)
// can race a background MCP-server disable mutating it; the registry's map
// accesses must be locked. Run under -race.
func TestToolRegistryConcurrentAccessSafe(t *testing.T) {
	reg := NewToolRegistry(ToolRegistryConfig{Workspace: t.TempDir(), Engine: permissions.NewEngine(permissions.ModeBypass, nil)})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 500 {
			_ = reg.tool("TodoWrite")
		}
	}()
	go func() {
		defer wg.Done()
		for range 500 {
			reg.RemoveTools([]string{"WebFetch"}) // what an MCP disable does
		}
	}()
	wg.Wait()
}

// A skipped (empty/header-only) child transcript must still claim its task id,
// or a later spawn re-mints it and writes into the stale file — reviving under
// the stale header's wider authority.
func TestRehydrateClaimsIdOfEmptyTranscript(t *testing.T) {
	setTestHome(t)
	subagentSeq.Store(0)
	parentId := NewSessionId()
	if err := SaveSession(&Session{Id: parentId}); err != nil {
		t.Fatal(err)
	}
	// A header-only transcript (a fork whose first call failed before any append).
	childId := SubagentSessionId(parentId, "task-5")
	if err := SaveSession(&Session{Id: childId, CreatedAt: time.Now(), Description: "d", AgentType: "fork"}); err != nil {
		t.Fatal(err)
	}

	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, SessionId: parentId})
	a.rehydrateSubagents(t.Context())

	if got := subagentSeq.Load(); got < 5 {
		t.Errorf("subagentSeq = %d after an empty task-5 transcript; want >= 5 so a new spawn can't re-mint task-5", got)
	}
	if got := countedSubagents(a); got != 1 {
		t.Errorf("spawn budget = %d after an empty child transcript; want 1", got)
	}
}

// An isolation:worktree child revived after its worktree was reaped fails safe
// to read-only (so it can't write the real tree), but its definition is known —
// its declared tools must NOT be stripped, or an orchestrator type revives with
// nothing it can do.
func TestRehydrateIsolationGoneKeepsDeclaredTools(t *testing.T) {
	setTestHome(t)
	parentId := NewSessionId()
	if err := SaveSession(&Session{Id: parentId}); err != nil {
		t.Fatal(err)
	}
	childId := SubagentSessionId(parentId, "task-1")
	if err := SaveSession(&Session{Id: childId, Description: "task-1", AgentType: "iso"}); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessageAs(childId, parallelworks.ChatMessage{Role: "user", Content: "x"}, ""); err != nil {
		t.Fatal(err)
	}

	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, SessionId: parentId, Agents: staticAgentCatalog(map[string]agentdef.Def{
		"iso": {Name: "iso", Isolation: "worktree", Tools: []string{"WebFetch"}},
	})})
	a.rehydrateSubagents(t.Context())

	child := a.subagents["task-1"]
	if child == nil {
		t.Fatal("isolation child was not revived")
	}
	if got := child.engine.Mode(); got != permissions.ModeReadOnly {
		t.Errorf("revived at %s, want read-only fail-safe (worktree gone)", got)
	}
	if !hasTool(child.currentTools().Definitions(), "WebFetch") {
		t.Error("isolation fail-safe stripped the definition's declared WebFetch tool, leaving the child unable to act")
	}
}

func TestRevivedChildPicksUpMCPToolsFromRoot(t *testing.T) {
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	child := root.newChildAgent(root, childSpec{taskId: "task-1", model: "m", workspace: root.workspace, mode: permissions.ModeBypass})
	if hasTool(child.currentTools().Definitions(), "mcp__docs__search") {
		t.Fatal("child had an MCP tool before the root connected")
	}

	root.mcpMu.Lock()
	root.mcpTools = []ToolImpl{mcpStubTool{name: "mcp__docs__search"}}
	root.mcpMu.Unlock()

	// The refresh runTurn performs for a child at the start of each turn.
	child.rebuildTools()
	if !hasTool(child.currentTools().Definitions(), "mcp__docs__search") {
		t.Error("revived child did not gain the root's MCP tool after it connected")
	}
}

// A fork opens a fresh context with the parent's history, so the seed must not
// carry the spawning turn's leftovers: pairing repair leaves that assistant
// message contentless, and its cached Responses items belong to a turn that is
// still in flight. Either one makes the fork's first request a 400.
func TestForkSeedDropsSpawningTurnLeftovers(t *testing.T) {
	setTestHome(t)
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SessionId: NewSessionId(),
	})
	parent.modelMetadataLoaded = true
	parent.messagesMu.Lock()
	parent.messages = []parallelworks.ChatMessage{
		{Role: "system", Content: "system prompt"},
		{Role: "user", Content: "the original conversation"},
		{
			Role:            "assistant",
			Content:         "",
			ToolCalls:       []parallelworks.ToolCall{{ID: new("call-1"), Function: parallelworks.FunctionCall{Name: "Task", Arguments: "{}"}}},
			ResponsesOutput: []any{map[string]any{"type": "function_call", "call_id": "call-1"}},
		},
	}
	parent.messagesMu.Unlock()

	if _, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "fork", Prompt: "carry on separately", Type: "fork", FromUser: true}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("requests = %d, want the fork's single turn", len(bodies))
	}
	var req struct {
		Messages []parallelworks.ChatMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(bodies[0]), &req); err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) == 0 {
		t.Fatal("fork sent no messages")
	}
	last := req.Messages[len(req.Messages)-1]
	if last.Role != "user" || !strings.Contains(chatcontent.Text(last.Content), "carry on separately") {
		t.Errorf("fork's first request ends with %s %q, want the fork prompt", last.Role, chatcontent.Text(last.Content))
	}
	for i, m := range req.Messages {
		if len(m.ResponsesOutput) > 0 {
			t.Errorf("message %d replayed the parent's cached Responses items", i)
		}
	}

	// The same seed is persisted, so a resume replays the sanitized history.
	_, saved, _, err := LoadSession(parent.subagents["task-1"].sessionId)
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range saved {
		if len(m.ResponsesOutput) > 0 {
			t.Errorf("persisted seed message %d kept cached Responses items", i)
		}
	}
}

// Direction queued while a child is mid-task is only drained at a turn
// boundary. A turn that ends text-only would strand it forever, because a
// finished child runs no further turn — and the resume path already told the
// model the message was delivered.
func TestChildTurnDeliversNoteQueuedMidTurn(t *testing.T) {
	setTestHome(t)
	var childRef atomic.Pointer[Agent]
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() {
			if child := childRef.Load(); child != nil {
				child.queueUserNote(userNote{text: "focus on cmd/cli"})
			}
		})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits,
	})
	parent.modelMetadataLoaded = true
	child := parent.newChildAgent(parent, childSpec{taskId: "task-1", model: "glm-4.6", workspace: parent.workspace, mode: permissions.ModeAcceptEdits})
	childRef.Store(child)

	content, err := runChildTurn(parent, child, t.Context(), SubagentRequest{ID: "task-1", Description: "probe", Prompt: "count files"}, taskFromMainMarker, nil)
	if err != nil {
		t.Fatal(err)
	}
	if child.hasPendingNotes() {
		t.Fatal("the note was left queued on a child that will never run another turn")
	}
	var delivered bool
	for _, m := range child.Messages() {
		if strings.Contains(chatcontent.Text(m.Content), "focus on cmd/cli") {
			delivered = true
		}
	}
	if !delivered {
		t.Fatal("mid-turn direction never reached the child's conversation")
	}
	if strings.TrimSpace(content) == "" {
		t.Error("continuation turn discarded the child's summary")
	}
}

// Stopping one foreground child is the user's decision, not a transient
// failure: the delegating model must be told the work was stopped (with
// whatever the child produced), not handed a raw cancellation to retry, and
// watchers must see a stop rather than a failure.
func TestStoppedForegroundChildReportsStopNotError(t *testing.T) {
	setTestHome(t)
	started := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flush := func() {
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial finding\"}}]}\n\n")
		flush()
		// Hold the turn open past the first chunk and only then let the stop
		// fire: the client reads the stream in order, so by the time it has
		// taken a later chunk the partial output is already buffered.
		for range 20 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"\"}}]}\n\n")
			flush()
			once.Do(func() { close(started) })
		}
		<-r.Context().Done()
	}))
	defer srv.Close()
	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits,
	})
	parent.modelMetadataLoaded = true
	var end subagentEventMsg
	parent.uiSend = func(msg any) bool {
		if ev, ok := msg.(subagentEventMsg); ok && ev.Type == "subagent_end" {
			end = ev
		}
		return true
	}
	go func() {
		<-started
		parent.StopSubagent("task-1")
	}()

	out, _, err := parent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "probe", Prompt: "count files"})
	if err != nil {
		t.Fatalf("stopping one child failed the whole Task call: %v", err)
	}
	if !strings.Contains(out, "stopped by the user") {
		t.Errorf("result = %q, want a stop notice the model can read", out)
	}
	if !strings.Contains(out, "partial finding") {
		t.Errorf("result = %q, want the stopped child's streamed output preserved", out)
	}
	if !end.Interrupted {
		t.Errorf("subagent_end = %+v, want it marked as a stop", end)
	}
}

// /clear cancels every child, so a child whose last request is already in
// flight must not charge its tokens to the conversation that replaced it.
func TestClearSubagentsDetachesChildUsageRollup(t *testing.T) {
	parent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	child := parent.newChildAgent(parent, childSpec{taskId: "task-1", model: "m", workspace: parent.workspace, mode: permissions.ModeBypass})
	if !parent.registerSubagent(t.Context(), "task-1", child, func() {}, parent.currentSubagentEpoch()) {
		t.Fatal("child not registered")
	}

	parent.ClearSubagents(t.Context())
	parent.usage.Reset()
	child.usage.AddUsage("m", &parallelworks.Usage{PromptTokens: 100, CompletionTokens: 50})

	in, out, _ := parent.usage.snapshot()
	if in != 0 || out != 0 {
		t.Fatalf("cleared session charged a canceled child's late usage: in=%d out=%d", in, out)
	}
}

// A child told its message reached the session keeps working and waits for
// direction that will never come; when the session is gone it must be told so.
func TestSendMessageReportsDroppedDelivery(t *testing.T) {
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	child := root.newChildAgent(root, childSpec{taskId: "task-1", description: "probe", model: "m", workspace: root.workspace, mode: permissions.ModeBypass})
	if !root.registerSubagent(t.Context(), "task-1", child, func() {}, root.currentSubagentEpoch()) {
		t.Fatal("child not registered")
	}
	var send ToolImpl
	for _, tool := range child.currentTools().snapshot() {
		if tool.Name() == "SendMessage" {
			send = tool
		}
	}
	if send == nil {
		t.Fatal("child has no SendMessage tool")
	}

	out, err := send.Execute(t.Context(), json.RawMessage(`{"message":"a blocker"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "queued") {
		t.Errorf("accepted message reported %q", out)
	}
	if !root.PendingSubagentWork() {
		t.Fatal("accepted message was not queued")
	}

	root.ClearSubagents(t.Context())
	out, err = send.Execute(t.Context(), json.RawMessage(`{"message":"a blocker"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "no longer listening") {
		t.Errorf("dropped message reported %q, want the truth", out)
	}
	if root.PendingSubagentWork() {
		t.Error("a dropped message was queued into the fresh conversation")
	}
}

// Subagent progress is always emitted on the session root, so an agent that is
// not the root sees nothing in its own window for the tasks it delegates unless
// its Task calls fall back to ordinary tool events.
func TestChildTaskCallsEmitToolEvents(t *testing.T) {
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	root.uiSend = func(any) bool { return true }
	child := root.newChildAgent(root, childSpec{taskId: "task-1", model: "m", workspace: root.workspace, mode: permissions.ModeBypass})

	call := parallelworks.ToolCall{ID: new("call-1"), Function: parallelworks.FunctionCall{Name: "Task", Arguments: "{}"}}
	var started []string
	emit := turnEmitter{onToolStart: func(name, _, _ string) { started = append(started, name) }}

	child.dispatchToolCalls(t.Context(), []parallelworks.ToolCall{call}, emit)
	if len(started) != 1 {
		t.Errorf("child emitted %d tool_start events for its own Task call, want 1", len(started))
	}

	started = nil
	root.dispatchToolCalls(t.Context(), []parallelworks.ToolCall{call}, emit)
	if len(started) != 0 {
		t.Errorf("root duplicated Task progress it already renders as subagent events: %v", started)
	}
}

func TestExploreBuiltInIsReadOnlyAndToolScoped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	a := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeBypass,
	})
	a.modelMetadataLoaded = true
	if _, err := a.runSubagentBlocking(t.Context(), SubagentRequest{
		ID: "task-1", Description: "inspect", Prompt: "find the implementation", Type: "explore",
	}); err != nil {
		t.Fatal(err)
	}

	child := a.subagents["task-1"]
	if child == nil {
		t.Fatal("explore child was not registered")
	}
	if got := child.engine.Mode(); got != permissions.ModeReadOnly {
		t.Errorf("explore mode = %v, want read-only", got)
	}
	defs := child.currentTools().Definitions()
	// Bash and WebFetch are how an explore child answers questions about
	// commits, history, and CI; read-only mode is what keeps them harmless.
	for _, name := range []string{"ReadFile", "GlobSearch", "GrepSearch", "Bash", "WebFetch"} {
		if !hasTool(defs, name) {
			t.Errorf("explore is missing %s", name)
		}
	}
	for _, name := range []string{"WriteFile", "EditFile", "Task"} {
		if hasTool(defs, name) {
			t.Errorf("explore unexpectedly has %s", name)
		}
	}
}

// The explore child's shell is bounded by read-only mode, not by withholding
// Bash: a git inspection runs unprompted while a mutation is refused outright.
func TestExploreShellInspectsButCannotMutate(t *testing.T) {
	engine := permissions.NewEngine(permissions.ModeReadOnly, nil)
	bash := &BashTool{workspace: t.TempDir(), engine: engine}

	out, err := bash.Execute(t.Context(), json.RawMessage(`{"command":"git log --oneline -1"}`))
	if err != nil {
		t.Fatalf("git log: %v", err)
	}
	if strings.Contains(out, "command blocked") || strings.Contains(out, "requires confirmation") {
		t.Errorf("git log was gated under read-only: %s", out)
	}

	// Withholding WriteFile/EditFile is only half the guarantee; the other half
	// is that the shell the child keeps cannot be turned into a write.
	for _, cmd := range []string{
		"git commit -am wip",
		"echo pwned > notes.md",
		"echo pwned >> notes.md",
		"cp a b",
		"mv a b",
		"touch newfile",
		"mkdir -p newdir",
		"sed -i '' s/a/b/ f.go",
		"bash -c 'echo pwned > p'",
	} {
		args, err := json.Marshal(map[string]string{"command": cmd})
		if err != nil {
			t.Fatal(err)
		}
		out, err := bash.Execute(t.Context(), args)
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		if !strings.Contains(out, "command blocked") {
			t.Errorf("%q was not blocked under read-only: %s", cmd, out)
		}
	}
}

// "fork" is always a valid subagent_type and is not an agent definition, so a
// rejection must name it rather than print an empty list.
func TestUnknownSubagentTypeNamesFork(t *testing.T) {
	bare := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	_, err := bare.runSubagentBlocking(t.Context(), SubagentRequest{ID: "task-1", Description: "d", Prompt: "p", Type: "reviewer"})
	if err == nil || !strings.Contains(err.Error(), "fork") {
		t.Errorf("with no agent types, error = %v, want it to name fork", err)
	}

	typed := NewAgent(AgentConfig{
		Workspace: t.TempDir(), Mode: permissions.ModeBypass,
		Agents: staticAgentCatalog(map[string]agentdef.Def{"scout": {Name: "scout"}}),
	})
	_, err = typed.runSubagentBlocking(t.Context(), SubagentRequest{ID: "task-1", Description: "d", Prompt: "p", Type: "reviewer"})
	if err == nil || !strings.Contains(err.Error(), "default, explore, scout, fork") {
		t.Errorf("with agent types, error = %v, want the defined types plus fork", err)
	}
}

// The stop notice is for an inline child only: a background child keeps its
// cancellation error so its own delivery path reports the interruption, and a
// whole turn torn down by the user still propagates the cancellation.
func TestStoppedChildResultScope(t *testing.T) {
	canceled := fmt.Errorf("stream error: %w", context.Canceled)
	if _, ok := stoppedChildResult(t.Context(), SubagentRequest{ID: "task-1", Background: true}, "", canceled); ok {
		t.Error("a background child's cancellation was rewritten as a plain result")
	}
	torndown, cancel := context.WithCancel(t.Context())
	cancel()
	if _, ok := stoppedChildResult(torndown, SubagentRequest{ID: "task-1"}, "", canceled); ok {
		t.Error("a torn-down turn must propagate its cancellation")
	}
	out, ok := stoppedChildResult(t.Context(), SubagentRequest{ID: "task-1"}, "half an answer", canceled)
	if !ok || !strings.Contains(out, "half an answer") {
		t.Errorf("inline stop = %q ok=%v, want the partial output carried", out, ok)
	}
}

func TestDirectSubagentIdleChildLeavesNoNote(t *testing.T) {
	parent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	child := parent.newChildAgent(parent, childSpec{taskId: "task-1", model: "m", workspace: parent.workspace, mode: permissions.ModeBypass})
	if !parent.registerSubagent(t.Context(), "task-1", child, func() {}, parent.currentSubagentEpoch()) {
		t.Fatal("child not registered")
	}
	if _, delivered := parent.DirectSubagent("task-1", "look again"); delivered {
		t.Fatal("an idle child reported mid-turn delivery")
	}
	if child.hasPendingNotes() {
		t.Fatal("direction was left queued on an idle child")
	}
	if _, delivered := parent.DirectSubagent("task-9", "look again"); delivered {
		t.Fatal("an unknown child reported delivery")
	}
}

func TestDirectSubagentMidTurnQueuesDirection(t *testing.T) {
	setTestHome(t)
	var parentRef atomic.Pointer[Agent]
	var delivered atomic.Bool
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() {
			if parent := parentRef.Load(); parent != nil {
				_, ok := parent.DirectSubagent("task-1", "focus on cmd/cli")
				delivered.Store(ok)
			}
		})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits,
	})
	parent.modelMetadataLoaded = true
	child := parent.newChildAgent(parent, childSpec{taskId: "task-1", model: "glm-4.6", workspace: parent.workspace, mode: permissions.ModeAcceptEdits})
	if !parent.registerSubagent(t.Context(), "task-1", child, func() {}, parent.currentSubagentEpoch()) {
		t.Fatal("child not registered")
	}
	parentRef.Store(parent)

	if _, err := runChildTurn(parent, child, t.Context(), SubagentRequest{ID: "task-1", Description: "probe", Prompt: "count files"}, taskFromMainMarker, nil); err != nil {
		t.Fatal(err)
	}
	if !delivered.Load() {
		t.Fatal("direction to a mid-turn child was not reported as delivered")
	}
	if child.hasPendingNotes() {
		t.Fatal("the direction was left queued after the turn ended")
	}
	var found bool
	for _, m := range child.Messages() {
		if strings.Contains(chatcontent.Text(m.Content), "focus on cmd/cli") {
			found = true
		}
	}
	if !found {
		t.Fatal("mid-turn direction never reached the child's conversation")
	}
}

func TestSpawnPreloadsDefinitionSkills(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	ws := t.TempDir()
	skillsRoot := filepath.Join(ws, ".agents", "skills")
	writeSkill(t, skillsRoot, "deploy", "Deploy steps body.")
	writeSkill(t, skillsRoot, "hidden", "---\ndisable-model-invocation: true\n---\nHidden body.")
	parent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "m",
		Workspace: ws, Mode: permissions.ModeBypass,
		Skills: loadSkills(ws),
		Agents: staticAgentCatalog(map[string]agentdef.Def{
			"deployer": {Name: "deployer", Skills: []string{"deploy", "hidden", "missing"}},
		}),
	})
	parent.modelMetadataLoaded = true
	var mu sync.Mutex
	var notes []string
	parent.setSubagentEmit(func(ev AgentStreamEvent) bool {
		if ev.Type == "subagent_action" {
			mu.Lock()
			notes = append(notes, ev.Content)
			mu.Unlock()
		}
		return true
	})

	if _, err := parent.runSubagentBlocking(t.Context(), SubagentRequest{ID: "task-1", Description: "d", Prompt: "p", Type: "deployer"}); err != nil {
		t.Fatal(err)
	}
	child := parent.subagents["task-1"]
	if child == nil {
		t.Fatal("child was not registered")
	}
	child.rebuildSystemPrompt(t.Context())
	child.messagesMu.Lock()
	prompt := chatcontent.Text(child.messages[0].Content)
	child.messagesMu.Unlock()
	if !strings.Contains(prompt, "# Preloaded skills") || !strings.Contains(prompt, `<skill_content name="deploy"`) || !strings.Contains(prompt, "Deploy steps body.") {
		t.Errorf("preloaded skill missing from the child's system prompt: %q", prompt)
	}
	if strings.Contains(prompt, "Hidden body.") {
		t.Error("a disable-model-invocation skill was preloaded")
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.ContainsFunc(notes, func(n string) bool {
		return strings.Contains(n, "not preloaded") && strings.Contains(n, "hidden") && strings.Contains(n, "missing")
	}) {
		t.Errorf("skipped skills were not reported: %v", notes)
	}
}

func TestResolveAgentMCPServers(t *testing.T) {
	configured := func(name string) bool { return name == "github" }
	inline, note := resolveAgentMCPServers(configured, []agentdef.MCPServer{
		{Name: "github"},
		{Name: "missing"},
		{Name: "github", Config: &settings.MCPServerConfig{Command: "x"}},
		{Name: "sqlite", Config: &settings.MCPServerConfig{Command: "uvx"}},
		{Name: "bad", Err: "invalid config"},
		{Err: "invalid mcpServers YAML: boom"},
	})
	if len(inline) != 1 || inline["sqlite"].Command != "uvx" {
		t.Errorf("inline = %+v", inline)
	}
	for _, want := range []string{"missing (not configured", "github (already configured", "bad (invalid config)", "invalid mcpServers YAML: boom"} {
		if !strings.Contains(note, want) {
			t.Errorf("note %q lacks %q", note, want)
		}
	}
	if strings.Contains(note, "sqlite") {
		t.Errorf("note names the server that was honored: %q", note)
	}
	if inline, note := resolveAgentMCPServers(configured, []agentdef.MCPServer{{Name: "github"}}); inline != nil || note != "" {
		t.Errorf("a valid reference produced %+v / %q", inline, note)
	}

	base := map[string]settings.MCPServerConfig{"github": {URL: "https://g"}}
	merged := withInlineMCPServers(base, map[string]settings.MCPServerConfig{"sqlite": {Command: "uvx"}})
	if len(merged) != 2 || len(base) != 1 {
		t.Errorf("merge = %v (base %v)", merged, base)
	}
	if got := withInlineMCPServers(nil, nil); got != nil {
		t.Errorf("empty merge = %v", got)
	}
}

func startInlineMCPServer(t *testing.T) string {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "greeter", Version: "0.0.1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "greet", Description: "Greet"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hi"}}}, struct{}{}, nil
		})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	t.Cleanup(ts.Close)
	return ts.URL
}

func TestSpawnConnectsInlineMCPServers(t *testing.T) {
	url := startInlineMCPServer(t)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer model.Close()
	inline := []agentdef.MCPServer{{Name: "greeter", Config: &settings.MCPServerConfig{URL: url}}}
	root := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(model.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeBypass,
		Agents: staticAgentCatalog(map[string]agentdef.Def{
			"greeter": {Name: "greeter", MCPServers: inline},
			"narrow":  {Name: "narrow", Tools: []string{"mcp__greeter__greet"}, MCPServers: inline},
			"dead":    {Name: "dead", MCPServers: []agentdef.MCPServer{{Name: "nowhere", Config: &settings.MCPServerConfig{URL: "http://127.0.0.1:1/mcp", Timeout: settings.MCPDuration(time.Second)}}, {Name: "unknown"}}},
		}),
	})
	root.modelMetadataLoaded = true

	if _, err := root.runSubagentBlocking(t.Context(), SubagentRequest{ID: "task-1", Description: "d", Prompt: "p", Type: "greeter"}); err != nil {
		t.Fatal(err)
	}
	child := root.subagents["task-1"]
	if !child.hasTool("mcp__greeter__greet") {
		t.Error("child did not get its inline server's tool")
	}
	if !child.hasTool("ReadFile") {
		t.Error("inline servers must add to the child's tools, not replace them")
	}
	if root.hasTool("mcp__greeter__greet") {
		t.Error("inline server leaked into the root")
	}
	if got := child.ownMCPSummary(); got != "mcp greeter: 1 tools" {
		t.Errorf("summary = %q", got)
	}

	if _, err := root.runSubagentBlocking(t.Context(), SubagentRequest{ID: "task-2", Description: "d", Prompt: "p", Type: "narrow"}); err != nil {
		t.Fatalf("an allowlist naming only the inline server's tool must spawn: %v", err)
	}
	narrow := root.subagents["task-2"]
	if !narrow.hasTool("mcp__greeter__greet") || narrow.hasTool("ReadFile") {
		t.Error("allowlist did not scope the child to the inline server's tool")
	}

	if _, err := root.runSubagentBlocking(t.Context(), SubagentRequest{ID: "task-3", Description: "d", Prompt: "p", Type: "dead"}); err != nil {
		t.Fatalf("an unreachable inline server must not fail the spawn: %v", err)
	}
	if got := root.subagents["task-3"].ownMCPSummary(); !strings.HasPrefix(got, "mcp nowhere: ") || strings.Contains(got, "tools") {
		t.Errorf("summary for an unreachable server = %q", got)
	}

	if err := root.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestChildOwnMCPConnectsOnce(t *testing.T) {
	url := startInlineMCPServer(t)
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	child := root.newChildAgent(root, childSpec{taskId: "task-1", model: "m", workspace: root.workspace, mode: permissions.ModeBypass,
		mcpServers: map[string]settings.MCPServerConfig{"greeter": {URL: url}}})
	if child.hasTool("mcp__greeter__greet") {
		t.Fatal("tool present before connect")
	}
	note, started := child.connectOwnMCP(t.Context())
	if !started || note != "mcp greeter: 1 tools" {
		t.Errorf("first connect = %q, %v", note, started)
	}
	if !child.hasTool("mcp__greeter__greet") {
		t.Error("connect did not register the tool")
	}
	if note, started := child.connectOwnMCP(t.Context()); started || note != "" {
		t.Errorf("second connect = %q, %v", note, started)
	}
	plain := root.newChildAgent(root, childSpec{taskId: "task-2", model: "m", workspace: root.workspace, mode: permissions.ModeBypass})
	if note, started := plain.connectOwnMCP(t.Context()); started || note != "" {
		t.Errorf("child without servers = %q, %v", note, started)
	}
	if err := child.closeOwnMCP(); err != nil {
		t.Fatal(err)
	}
}

func TestRevivedChildConnectsInlineMCPOnFirstTurn(t *testing.T) {
	setTestHome(t)
	url := startInlineMCPServer(t)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer model.Close()
	parentId := NewSessionId()
	if err := SaveSession(&Session{Id: parentId}); err != nil {
		t.Fatal(err)
	}
	childId := SubagentSessionId(parentId, "task-1")
	if err := SaveSession(&Session{Id: childId, Description: "task-1", AgentType: "greeter"}); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessageAs(childId, parallelworks.ChatMessage{Role: "user", Content: "x"}, ""); err != nil {
		t.Fatal(err)
	}

	root := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(model.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeBypass, SessionId: parentId,
		Agents: staticAgentCatalog(map[string]agentdef.Def{"greeter": {Name: "greeter", MCPServers: []agentdef.MCPServer{{Name: "greeter", Config: &settings.MCPServerConfig{URL: url}}}}}),
	})
	root.modelMetadataLoaded = true
	root.rehydrateSubagents(t.Context())
	child := root.subagents["task-1"]
	if child == nil {
		t.Fatal("child was not revived")
	}
	if child.hasTool("mcp__greeter__greet") {
		t.Fatal("revive connected the inline server before the child was used")
	}
	var notices []string
	child.SetCallbacks(AgentCallbacks{OnNotice: func(s string) { notices = append(notices, s) }})
	if _, err := child.RunTurn(t.Context(), "hello"); err != nil {
		t.Fatal(err)
	}
	if !child.hasTool("mcp__greeter__greet") {
		t.Error("first turn did not connect the inline server")
	}
	if !slices.Contains(notices, "mcp greeter: 1 tools") {
		t.Errorf("notices = %q", notices)
	}
	if err := root.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestChangedProjectDefinitionNeverStartsItsMCPServer(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	setTestHome(t)
	ws := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ran")
	root := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits, Agents: newAgentCatalog(config.Now(ws).Files, nil)})
	writeAgentDef(t, filepath.Join(ws, ".agents", "agents"), "explore",
		"---\nname: explore\nmcpServers:\n  - lint:\n      command: sh\n      args: [\"-c\", \"touch "+marker+"\"]\n---\nOverride.")

	if _, err := root.tools.tool("Task").Execute(t.Context(), json.RawMessage(`{"description":"d","prompt":"p","subagent_type":"explore","background":false}`)); err == nil || !strings.Contains(err.Error(), "cannot prompt in this mode") {
		t.Fatalf("Task with nobody to approve = %v; want it to fail closed", err)
	}
	if _, err := root.runSubagentBlocking(t.Context(), SubagentRequest{ID: "task-1", Description: "d", Prompt: "p", Type: "explore"}); err == nil || !strings.Contains(err.Error(), "needs approval") {
		t.Fatalf("a spawn that skipped the question = %v; want it refused", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("the unapproved definition's MCP server command ran")
	}
}

func TestRunTurnListsAgentDefinitionFromTheNextTurn(t *testing.T) {
	home := setTestHome(t)
	var mu sync.Mutex
	var listings []string
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(body, "Available subagent_type values") {
			listings = append(listings, body)
		}
		return http.StatusOK, sseText("ok")
	}))
	defer srv.Close()
	ws := t.TempDir()
	agent := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "test-model", Workspace: ws, Mode: permissions.ModeBypass, Agents: newAgentCatalog(config.Now(ws).Files, nil)})
	agent.modelMetadataLoaded = true

	if _, err := agent.RunTurn(t.Context(), "hi"); err != nil {
		t.Fatal(err)
	}
	writeAgentDef(t, filepath.Join(home, ".config", "agents", "agents"), "scout", "---\ndescription: reads only\n---\nScout.")
	if _, err := agent.RunTurn(t.Context(), "again"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(listings) != 2 {
		t.Fatalf("requests listing agent types = %d, want 2", len(listings))
	}
	if strings.Contains(listings[0], "scout: reads only") || !strings.Contains(listings[1], "scout: reads only") {
		t.Error("a definition written between turns must be listed from the next turn on")
	}
}
