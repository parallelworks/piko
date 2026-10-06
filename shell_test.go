package code

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// shellTurnServer is a model endpoint that answers every request with one
// chunk and keeps the messages each request carried.
type shellTurnServer struct {
	*httptest.Server
	requests atomic.Int64
	mu       sync.Mutex
	messages [][]parallelworks.ChatMessage
}

func newShellTurnServer(t *testing.T) *shellTurnServer {
	s := &shellTurnServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []parallelworks.ChatMessage `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		s.messages = append(s.messages, req.Messages)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"on it\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *shellTurnServer) lastMessages() []parallelworks.ChatMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.messages) == 0 {
		return nil
	}
	return s.messages[len(s.messages)-1]
}

func newShellTurnAgent(t *testing.T, srv *shellTurnServer) *Agent {
	a := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "glm-4.6",
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits,
	})
	a.modelMetadataLoaded = true
	return a
}

// The recorded block is the content of the promptless turn that follows it,
// and of that turn only: a second continuation finds nothing new to send.
func TestShellRecordDrivesContinuationTurn(t *testing.T) {
	srv := newShellTurnServer(t)
	a := newShellTurnAgent(t, srv)

	if _, err := a.RunShellCommand(t.Context(), "echo hello-shell"); err != nil {
		t.Fatalf("RunShellCommand: %v", err)
	}
	out, err := a.RunTurn(t.Context(), "")
	if err != nil || out != "on it" {
		t.Fatalf("continuation turn = %q, %v", out, err)
	}
	if got := srv.requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	msgs := srv.lastMessages()
	if len(msgs) == 0 {
		t.Fatal("request carried no messages")
	}
	last := msgs[len(msgs)-1]
	if last.Role != "user" || !strings.Contains(contentText(last.Content), "<shell-input>echo hello-shell</shell-input>") {
		t.Fatalf("request did not end on the shell record: role=%q content=%q", last.Role, contentText(last.Content))
	}
	for _, msg := range a.Messages() {
		if msg.Role == "user" && strings.TrimSpace(contentText(msg.Content)) == "" {
			t.Error("continuation turn appended an empty user message")
		}
	}

	out, err = a.RunTurn(t.Context(), "")
	if err != nil || out != "" {
		t.Fatalf("second continuation = %q, %v; want silent no-op", out, err)
	}
	if got := srv.requests.Load(); got != 1 {
		t.Errorf("the record was sent again (%d requests)", got)
	}
}

// An interrupted command records nothing, so the continuation has nothing to
// send and skips the request.
func TestInterruptedShellCommandDrivesNoTurn(t *testing.T) {
	srv := newShellTurnServer(t)
	a := newShellTurnAgent(t, srv)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _ = a.RunShellCommand(ctx, "echo hello-shell")
	if out, err := a.RunTurn(t.Context(), ""); err != nil || out != "" {
		t.Fatalf("continuation after interrupt = %q, %v; want silent no-op", out, err)
	}
	if got := srv.requests.Load(); got != 0 {
		t.Errorf("an interrupted command drove a request (%d)", got)
	}
}

// /clear replaces the conversation the record was in; the continuation that
// would have carried it must not run on the fresh one.
func TestClearedShellRecordDrivesNoTurn(t *testing.T) {
	srv := newShellTurnServer(t)
	a := newShellTurnAgent(t, srv)

	if _, err := a.RunShellCommand(t.Context(), "echo hello-shell"); err != nil {
		t.Fatalf("RunShellCommand: %v", err)
	}
	a.SetMessages(a.Messages()[:1], nil)
	if out, err := a.RunTurn(t.Context(), ""); err != nil || out != "" {
		t.Fatalf("continuation after clear = %q, %v; want silent no-op", out, err)
	}
	if got := srv.requests.Load(); got != 0 {
		t.Errorf("a cleared record drove a request (%d)", got)
	}
}

func TestRunShellCommandRecordsTranscript(t *testing.T) {
	a := &Agent{workspace: t.TempDir()}

	out, err := a.RunShellCommand(t.Context(), "echo hello-shell")
	if err != nil {
		t.Fatalf("RunShellCommand: %v", err)
	}
	if !strings.Contains(out, "hello-shell") {
		t.Fatalf("returned output missing command result: %q", out)
	}

	if len(a.messages) != 1 {
		t.Fatalf("expected 1 recorded message, got %d", len(a.messages))
	}
	msg := a.messages[0]
	if msg.Role != "user" {
		t.Errorf("recorded message role = %q, want user", msg.Role)
	}
	content, ok := msg.Content.(string)
	if !ok {
		t.Fatalf("recorded content is not a string: %T", msg.Content)
	}
	if !strings.Contains(content, "<shell-input>echo hello-shell</shell-input>") {
		t.Errorf("transcript missing shell-input tag: %q", content)
	}
	if !strings.Contains(content, "<shell-stdout>") || !strings.Contains(content, "hello-shell") {
		t.Errorf("transcript missing shell-stdout output: %q", content)
	}
}

func TestRunShellCommandRecordsFailureExitCode(t *testing.T) {
	a := &Agent{workspace: t.TempDir()}

	out, err := a.RunShellCommand(t.Context(), "exit 3")
	if err != nil {
		t.Fatalf("a nonzero exit must not surface as a Go error: %v", err)
	}
	if !strings.Contains(out, "Exit code: 3") {
		t.Errorf("returned output missing exit code: %q", out)
	}
	if len(a.messages) != 1 {
		t.Fatalf("expected 1 recorded message, got %d", len(a.messages))
	}
	if content, _ := a.messages[0].Content.(string); !strings.Contains(content, "Exit code: 3") {
		t.Errorf("failure not recorded into transcript: %q", content)
	}
}

func TestRunShellCommandRunsInWorkspace(t *testing.T) {
	dir := t.TempDir()
	a := &Agent{workspace: dir}

	out, err := a.RunShellCommand(t.Context(), "pwd")
	if err != nil {
		t.Fatalf("RunShellCommand: %v", err)
	}
	// macOS symlinks /var → /private/var, so compare on the trailing element.
	if !strings.Contains(out, dir) && !strings.HasSuffix(strings.TrimSpace(out), strings.TrimPrefix(dir, "/private")) {
		t.Errorf("command did not run in workspace %q: %q", dir, out)
	}
}
