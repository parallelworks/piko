package code

import (
	"strings"
	"testing"
)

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
