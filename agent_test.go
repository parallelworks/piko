package code

import (
	"context"
	"strings"
	"testing"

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
