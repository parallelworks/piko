package code

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// setTestHome isolates the user home and the XDG dirs; the XDG_*_HOME vars must
// be overridden too since paths prefers them over HOME, so a machine that
// exports them would otherwise have tests read and write the real user config.
func setTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir reads USERPROFILE on Windows
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	return home
}

// A session interrupted mid-tool-call leaves an assistant tool_calls message with
// no matching tool responses. repairToolCallPairing must strip the dangling
// tool_calls (keeping the assistant text) so the resumed history is a valid
// request, while leaving answered pairings intact.
func TestRepairToolCallPairingStripsDangling(t *testing.T) {
	messages := []parallelworks.ChatMessage{
		{Role: "user", Content: "hi"},
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new("call_1"), Function: parallelworks.FunctionCall{Name: "ReadFile"}}}},
		{Role: "tool", ToolCallID: new("call_1"), Content: "ok"},
		{Role: "assistant", Content: "working...", ToolCalls: []parallelworks.ToolCall{{ID: new("call_2"), Function: parallelworks.FunctionCall{Name: "Bash"}}}},
	}

	out := repairToolCallPairing(messages)

	if len(out[1].ToolCalls) != 1 {
		t.Errorf("answered tool call should survive, got %+v", out[1].ToolCalls)
	}
	if out[2].Role != "tool" {
		t.Errorf("answered tool result should survive, got role %q", out[2].Role)
	}
	last := out[len(out)-1]
	if last.Role != "assistant" || len(last.ToolCalls) != 0 {
		t.Errorf("dangling tool_calls should be stripped, got %+v", last)
	}
	if last.Content != "working..." {
		t.Errorf("assistant text should be preserved, got %v", last.Content)
	}
}

// A tool message with no preceding assistant tool_call (e.g. from a truncated
// line) is an orphan and must be dropped.
func TestRepairToolCallPairingDropsOrphanToolMessage(t *testing.T) {
	messages := []parallelworks.ChatMessage{
		{Role: "user", Content: "hi"},
		{Role: "tool", ToolCallID: new("ghost"), Content: "stale"},
		{Role: "assistant", Content: "answer"},
	}

	out := repairToolCallPairing(messages)

	for _, m := range out {
		if m.Role == "tool" {
			t.Errorf("orphan tool message should be dropped, got %+v", m)
		}
	}
	if len(out) != 2 {
		t.Errorf("expected user+assistant to remain, got %d messages", len(out))
	}
}

// The session message count reflects how many messages the user sent, not the
// total assistant and tool turns that followed.
func TestListSessionsCountsUserMessagesOnly(t *testing.T) {
	setTestHome(t)

	id := NewSessionId()
	if err := SaveSession(&Session{Id: id, Model: "test", UpdatedAt: time.Now()}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	msgs := []parallelworks.ChatMessage{
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "thinking", ToolCalls: []parallelworks.ToolCall{{ID: new("c1"), Function: parallelworks.FunctionCall{Name: "Bash"}}}},
		{Role: "tool", ToolCallID: new("c1"), Content: "ok"},
		{Role: "assistant", Content: "done"},
		{Role: "user", Content: "second"},
	}
	for _, m := range msgs {
		if err := AppendMessageAs(id, m, ""); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}

	summaries, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("expected 1 session, got %d", len(summaries))
	}
	if summaries[0].Messages != 2 {
		t.Errorf("expected 2 user messages, got %d", summaries[0].Messages)
	}
}

// Each compaction injects a synthetic summary with Role "user". The session
// count must exclude those summaries so it still reflects only the messages the
// user actually sent, no matter how many times the session was compacted.
func TestListSessionsExcludesCompactionSummaries(t *testing.T) {
	setTestHome(t)

	id := NewSessionId()
	if err := SaveSession(&Session{Id: id, Model: "test", UpdatedAt: time.Now()}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "real one"}, ""); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	const compactions = 3
	for i := range compactions {
		// Mirror the shape CompactMessages produces: a marker-prefixed summary
		// followed by the surviving real messages.
		summary := fmt.Sprintf("summary %d", i)
		compacted := []parallelworks.ChatMessage{
			{Role: "user", Content: compactSummaryMarker + "\n\n" + summary + "\n\n[End of summary. The conversation continues below with the most recent messages.]"},
			{Role: "user", Content: fmt.Sprintf("real %d", i)},
		}
		PersistCompaction(id, compacted, summary, 10)
	}

	summaries, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("expected 1 session, got %d", len(summaries))
	}
	// After the final compaction the surviving history is its summary + "real 2";
	// the summary must not be counted, leaving the single real user message.
	if summaries[0].Messages != 1 {
		t.Errorf("expected 1 user message excluding %d compaction summaries, got %d", compactions, summaries[0].Messages)
	}
}

// A launch where nothing was ever sent leaves a header-only file (from older
// versions that persisted the session at startup). Those must not appear in
// listings, while a session the user explicitly named is kept even when empty.
func TestListSessionsSkipsEmptyUnnamedSessions(t *testing.T) {
	setTestHome(t)

	stubId := NewSessionId()
	if err := SaveSession(&Session{Id: stubId, Model: "test", UpdatedAt: time.Now()}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	namedId := NewSessionId()
	if err := SaveSession(&Session{Id: namedId, Name: "keeper", Model: "test", UpdatedAt: time.Now()}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	activeId := NewSessionId()
	if err := SaveSession(&Session{Id: activeId, Model: "test", UpdatedAt: time.Now()}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	if err := AppendMessageAs(activeId, parallelworks.ChatMessage{Role: "user", Content: "hello"}, ""); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	summaries, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	listed := make(map[string]bool, len(summaries))
	for _, s := range summaries {
		listed[s.Id] = true
	}
	if listed[stubId] {
		t.Error("header-only session should be hidden")
	}
	if !listed[namedId] {
		t.Error("named session should be listed even without messages")
	}
	if !listed[activeId] {
		t.Error("session with messages should be listed")
	}
}

// A crash between the compaction marker and the message re-append leaves zero
// surviving entries; such a session still has history and must stay listed.
func TestListSessionsKeepsCompactionTailSessions(t *testing.T) {
	setTestHome(t)

	id := NewSessionId()
	if err := SaveSession(&Session{Id: id, Model: "test", UpdatedAt: time.Now()}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "hello"}, ""); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if err := AppendCompaction(id, SessionCompaction{Summary: "s", OriginalCount: 1}); err != nil {
		t.Fatalf("AppendCompaction: %v", err)
	}

	summaries, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(summaries) != 1 || summaries[0].Id != id {
		t.Fatalf("compaction-tail session should stay listed, got %+v", summaries)
	}
}

// A file whose header write failed or was interrupted must still be loadable
// and listed rather than stranding the transcript.
func TestHeaderlessSessionFileIsRecoverable(t *testing.T) {
	setTestHome(t)

	id := NewSessionId()
	if err := AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "orphan"}, ""); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	session, msgs, err := LoadSession(id)
	if err != nil {
		t.Fatalf("LoadSession should synthesize a missing header: %v", err)
	}
	if session.Id != id {
		t.Errorf("healed header id = %q, want %q", session.Id, id)
	}
	if len(msgs) != 1 {
		t.Errorf("expected the orphaned message to survive, got %d", len(msgs))
	}
	// The mtime stands in for both timestamps; a zero CreatedAt would persist as
	// year 1 on the next save.
	if session.CreatedAt.IsZero() {
		t.Error("healed header should populate CreatedAt from the file mtime")
	}

	summaries, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(summaries) != 1 || summaries[0].Id != id {
		t.Fatalf("headerless session should be listed, got %+v", summaries)
	}
}

// A multimodal user message (text + pasted image) must survive the JSONL
// round-trip: the reloaded []any content keeps the image part for replay to the
// provider, and the text stays extractable for previews.
func TestMultimodalMessageRoundTrip(t *testing.T) {
	setTestHome(t)

	id := NewSessionId()
	if err := SaveSession(&Session{Id: id, Model: "test", UpdatedAt: time.Now()}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	msg := parallelworks.ChatMessage{
		Role: "user",
		Content: []contentPart{
			{Type: "text", Text: "describe [Image #1]"},
			{Type: "image_url", ImageURL: &imageURLPart{URL: "data:image/png;base64,aGk="}},
		},
	}
	if err := AppendMessageAs(id, msg, ""); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	_, messages, err := LoadSession(id)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if len(messages) != 1 {
		t.Fatalf("expected 1 message, got %d", len(messages))
	}
	if got := contentText(messages[0].Content); got != "describe [Image #1]" {
		t.Errorf("contentText = %q, want the text part", got)
	}
	parts, ok := messages[0].Content.([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("reloaded content should be a 2-part array, got %T", messages[0].Content)
	}
	img, ok := parts[1].(map[string]any)
	if !ok || img["type"] != "image_url" {
		t.Fatalf("second part should be an image_url part, got %v", parts[1])
	}
	url, _ := img["image_url"].(map[string]any)
	if url["url"] != "data:image/png;base64,aGk=" {
		t.Errorf("image data URL lost in round-trip: %v", url)
	}

	summaries, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(summaries) != 1 || summaries[0].Preview != "describe [Image #1]" {
		t.Errorf("preview should use the text part, got %+v", summaries)
	}
}

func TestCleanupOldSessionsSweepsExpiredWithChildren(t *testing.T) {
	setTestHome(t)
	old, fresh := "20260101-000000-aaaa", "20260718-000000-bbbb"
	for _, id := range []string{old, fresh} {
		if err := SaveSession(&Session{Id: id, Model: "m"}); err != nil {
			t.Fatal(err)
		}
		if err := AppendMessageAs(SubagentSessionId(id, "task-1"), parallelworks.ChatMessage{Role: "user", Content: "q"}, ""); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := SessionDir()
	if err != nil {
		t.Fatal(err)
	}
	stale := time.Now().AddDate(0, 0, -40)
	if err := os.Chtimes(filepath.Join(dir, old+".jsonl"), stale, stale); err != nil {
		t.Fatal(err)
	}

	CleanupOldSessions(-1, "")
	if _, err := os.Stat(filepath.Join(dir, old+".jsonl")); err != nil {
		t.Fatal("negative retention must never delete")
	}

	// Zero — the default — keeps everything: the sweep is opt-in.
	CleanupOldSessions(0, "")
	if _, err := os.Stat(filepath.Join(dir, old+".jsonl")); err != nil {
		t.Fatal("zero retention (the default) must never delete")
	}

	CleanupOldSessions(30, "")
	if _, err := os.Stat(filepath.Join(dir, old+".jsonl")); err == nil {
		t.Error("expired session file survived the sweep")
	}
	if _, err := os.Stat(filepath.Join(dir, old)); err == nil {
		t.Error("expired session's subagents dir survived the sweep")
	}
	if _, err := os.Stat(filepath.Join(dir, fresh+".jsonl")); err != nil {
		t.Error("fresh session was deleted")
	}
	if _, err := os.Stat(filepath.Join(dir, fresh, "subagents")); err != nil {
		t.Error("fresh session's subagent transcripts were deleted")
	}
}

// A subagents dir stranded without its transcript (a sweep killed between the
// two deletes) must still age out instead of surviving forever.
func TestCleanupOldSessionsReclaimsOrphanedDirs(t *testing.T) {
	setTestHome(t)
	dir, err := SessionDir()
	if err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(dir, "20260101-000000-cccc", "subagents")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().AddDate(0, 0, -40)
	if err := os.Chtimes(filepath.Dir(orphan), stale, stale); err != nil {
		t.Fatal(err)
	}
	freshOrphan := filepath.Join(dir, "20260718-000000-dddd", "subagents")
	if err := os.MkdirAll(freshOrphan, 0o755); err != nil {
		t.Fatal(err)
	}

	CleanupOldSessions(30, "")
	if _, err := os.Stat(filepath.Dir(orphan)); err == nil {
		t.Error("aged orphaned session dir survived the sweep")
	}
	if _, err := os.Stat(filepath.Dir(freshOrphan)); err != nil {
		t.Error("fresh orphaned dir was deleted before aging out")
	}
}
