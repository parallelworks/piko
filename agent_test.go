package code

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func TestTurnConfirmRoutesThroughEventChannel(t *testing.T) {
	events := make(chan any, 1)
	var approved []string
	confirm := turnConfirmFunc(t.Context(), events, func(cmd string) { approved = append(approved, cmd) })

	done := make(chan struct{})
	var allowed bool
	go func() {
		defer close(done)
		allowed, _ = confirm("mkdir /tmp/x", "out-of-workspace")
	}()

	req := (<-events).(tui.ConfirmRequestMsg)
	if req.Command != "mkdir /tmp/x" || req.Reason != "out-of-workspace" {
		t.Errorf("unexpected request: %+v", req)
	}
	req.Result <- tui.ConfirmResult{Allowed: true, AllowDir: true}
	<-done

	if !allowed {
		t.Error("approved command reported as denied")
	}
	if len(approved) != 1 || approved[0] != "mkdir /tmp/x" {
		t.Errorf("AllowDir should approve the command's paths, got %v", approved)
	}
}

func TestTurnConfirmDeniesWhenCancelledBeforeSend(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	confirm := turnConfirmFunc(ctx, make(chan any), nil) // unbuffered: send would block forever
	if allowed, _ := confirm("ls", "shell command"); allowed {
		t.Error("cancelled context must deny")
	}
}

func TestTurnConfirmDeniesWhenCancelledAwaitingAnswer(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	events := make(chan any, 1)
	confirm := turnConfirmFunc(ctx, events, nil)

	go func() {
		<-events // prompt delivered but never answered
		cancel() // e.g. the user pressed Esc
	}()
	if allowed, _ := confirm("ls", "shell command"); allowed {
		t.Error("cancellation while awaiting an answer must deny")
	}
}

func TestRecordInterruptionAppendsMarker(t *testing.T) {
	a := &Agent{messages: []parallelworks.ChatMessage{
		{Role: "user", Content: "do a long task"},
		{Role: "assistant", Content: "on it"},
	}}
	a.recordInterruption()

	last := a.messages[len(a.messages)-1]
	if last.Role != "assistant" {
		t.Fatalf("marker role = %q, want assistant", last.Role)
	}
	if s, _ := last.Content.(string); !strings.Contains(s, "interrupted") {
		t.Errorf("marker content = %v, want an interruption note", last.Content)
	}
}

func TestRecordInterruptionClosesDanglingToolCalls(t *testing.T) {
	id1, id2 := "call_1", "call_2"
	a := &Agent{messages: []parallelworks.ChatMessage{
		{Role: "user", Content: "do it"},
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: &id1}, {ID: &id2}}},
	}}
	a.recordInterruption()

	closed := map[string]bool{}
	for _, m := range a.messages {
		if m.Role == "tool" && m.ToolCallID != nil {
			closed[*m.ToolCallID] = true
		}
	}
	if !closed["call_1"] || !closed["call_2"] {
		t.Errorf("dangling tool calls not closed: %v", closed)
	}
	if last := a.messages[len(a.messages)-1]; last.Role != "assistant" {
		t.Errorf("interruption marker should be last, got role %q", last.Role)
	}
}

// The session file is created lazily on the first message, so quitting without
// sending one leaves nothing behind. Once the file exists the header write must
// be a no-op so it can't clobber a /rename.
func TestEnsureSessionHeaderCreatesFileLazily(t *testing.T) {
	home := setTestHome(t)

	a := &Agent{model: "test-model", workspace: home, sessionId: NewSessionId()}

	if a.HasSavedSession() {
		t.Fatal("session file should not exist before the first message")
	}

	a.ensureSessionHeader()
	session, _, err := LoadSession(a.sessionId)
	if err != nil {
		t.Fatalf("LoadSession after ensureSessionHeader: %v", err)
	}
	if session.Model != "test-model" {
		t.Errorf("header model = %q, want %q", session.Model, "test-model")
	}

	if err := a.RenameSession("keeper"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	a.ensureSessionHeader()
	session, _, err = LoadSession(a.sessionId)
	if err != nil {
		t.Fatalf("LoadSession after rename: %v", err)
	}
	if session.Name != "keeper" {
		t.Errorf("re-ensuring clobbered the rename, name = %q", session.Name)
	}
}

// Headers are append-only and last-write-wins, so the header written at turn
// end must carry the name; a /rename would otherwise vanish after the next turn.
func TestRenameSurvivesTurnEnd(t *testing.T) {
	setTestHome(t)

	a := &Agent{model: "test-model", workspace: t.TempDir(), sessionId: NewSessionId(), usage: &UsageTracker{}}
	if err := a.RenameSession("keeper"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}

	a.compactAndSave(t.Context())
	session, _, err := LoadSession(a.sessionId)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if session.Name != "keeper" {
		t.Errorf("turn-end header dropped the rename, name = %q", session.Name)
	}
	if session.CreatedAt.IsZero() {
		t.Error("turn-end header dropped CreatedAt")
	}

	// A later process must seed its header state from disk, not fabricate it.
	b := &Agent{model: "test-model", workspace: a.workspace, sessionId: a.sessionId, usage: &UsageTracker{}}
	b.compactAndSave(t.Context())
	session, _, err = LoadSession(a.sessionId)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if session.Name != "keeper" {
		t.Errorf("fresh agent's turn-end header dropped the rename, name = %q", session.Name)
	}
}

// compactAndSave creates the session file, so it must record that the file now
// exists — otherwise the next append re-stats it needlessly.
func TestCompactAndSaveMarksHeaderSaved(t *testing.T) {
	setTestHome(t)

	a := &Agent{model: "test-model", workspace: t.TempDir(), sessionId: NewSessionId(), usage: &UsageTracker{}}
	if a.headerSaved {
		t.Fatal("headerSaved should start false")
	}
	a.compactAndSave(t.Context())
	if !a.headerSaved {
		t.Error("compactAndSave created the file but left headerSaved false")
	}
}

// A seeded header lets the turn-end write preserve a loaded Name without
// re-reading the transcript, while still reflecting the agent's current fields.
func TestSeedSessionHeaderPreservesLoadedName(t *testing.T) {
	setTestHome(t)

	id := NewSessionId()
	if err := SaveSession(&Session{Id: id, Name: "loaded", Model: "old-model"}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	loaded, _, err := LoadSession(id)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}

	a := &Agent{model: "new-model", workspace: t.TempDir(), sessionId: id, usage: &UsageTracker{}}
	a.SeedSessionHeader(loaded)
	a.compactAndSave(t.Context())

	session, _, err := LoadSession(id)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if session.Name != "loaded" {
		t.Errorf("seeded name not preserved, got %q", session.Name)
	}
	if session.Model != "new-model" {
		t.Errorf("header should reflect the agent's current model, got %q", session.Model)
	}
}

// WaitForTurn must block until the in-flight turn goroutine signals done, so a
// slash command can't mutate session state while an interrupted turn is draining.
func TestWaitForTurnBlocksUntilDone(t *testing.T) {
	a := &Agent{}
	a.WaitForTurn() // no turn in flight: must return immediately

	done := make(chan struct{})
	a.turnDone = done
	released := make(chan struct{})
	go func() {
		a.WaitForTurn()
		close(released)
	}()

	select {
	case <-released:
		t.Fatal("WaitForTurn returned before the turn's done channel closed")
	case <-time.After(20 * time.Millisecond):
	}

	close(done)
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("WaitForTurn did not return after done closed")
	}
}

// ResumeLoadedSession seeds the agent from an already-loaded session (no second
// disk read) and marks the header saved.
func TestResumeLoadedSessionSeedsFromMemory(t *testing.T) {
	setTestHome(t)

	loaded := &Session{Id: NewSessionId(), Name: "kept", Model: "old-model", CreatedAt: time.Now()}
	msgs := []parallelworks.ChatMessage{{Role: "user", Content: "hi"}}

	a := NewAgent(AgentConfig{Model: "start-model", Workspace: t.TempDir(), Mode: permissions.ModeReadOnly})
	a.ResumeLoadedSession(loaded, msgs)

	if a.sessionId != loaded.Id {
		t.Errorf("sessionId = %q, want %q", a.sessionId, loaded.Id)
	}
	if a.model != "old-model" {
		t.Errorf("model = %q, want old-model (adopted from the loaded session)", a.model)
	}
	if !a.headerSaved {
		t.Error("a resumed session's file exists, so headerSaved should be true")
	}
	if len(a.messages) != 2 || a.messages[0].Role != "system" || a.messages[1].Role != "user" {
		t.Errorf("expected [system, user] messages, got %+v", a.messages)
	}
}

// /clear starts an unpersisted session: no file until the next message, and no
// header state leaking from the old session.
func TestClearStartsUnpersistedSession(t *testing.T) {
	setTestHome(t)

	a := &Agent{model: "test-model", workspace: t.TempDir(), sessionId: NewSessionId(), usage: &UsageTracker{}}
	if err := a.RenameSession("old"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	oldId := a.sessionId

	if _, err := handleClear(t.Context(), a, ""); err != nil {
		t.Fatalf("handleClear: %v", err)
	}
	if a.sessionId == oldId {
		t.Fatal("clear should assign a new session id")
	}
	if a.HasSavedSession() {
		t.Error("cleared session should not persist a file until the next message")
	}

	a.ensureSessionHeader()
	session, _, err := LoadSession(a.sessionId)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if session.Name != "" {
		t.Errorf("old session name leaked into the new session: %q", session.Name)
	}
}
