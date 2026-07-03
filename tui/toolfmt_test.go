package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestSummarizeToolArgs(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"grep priority order", `{"output_mode":"count","pattern":"admin"}`, `pattern: "admin", output_mode: "count"`},
		{"command", `{"command":"git status"}`, `command: "git status"`},
		{"omits content", `{"path":"a.txt","content":"a very long file body that should not appear"}`, `path: "a.txt"`},
		{"ask user question", `{"question":"Pick one","header":"Choice","multiSelect":true,"options":[{"label":"A","description":"first"}]}`, `question: "Pick one", header: "Choice", multiSelect: true`},
		{"empty", `{}`, ""},
		{"invalid json", `not json`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := summarizeToolArgs(tt.in); got != tt.want {
				t.Errorf("summarizeToolArgs(%s) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestSummarizeToolArgsHyperlinkURL(t *testing.T) {
	longURL := "https://example.com/very/long/path/segment/that/exceeds/the/fifty/rune/display/budget?q=1"
	got := summarizeToolArgs(`{"url":` + `"` + longURL + `"}`)

	if !strings.Contains(got, ansi.SetHyperlink(longURL)) {
		t.Errorf("expected OSC 8 hyperlink targeting full URL, got %q", got)
	}
	if !strings.Contains(got, ansi.ResetHyperlink()) {
		t.Errorf("expected OSC 8 reset closing the hyperlink, got %q", got)
	}
	// Visible text (escape codes stripped) must still be truncated.
	if visible := ansi.Strip(got); !strings.Contains(visible, "...") {
		t.Errorf("expected truncated visible text, got %q", visible)
	}
}

func TestSummarizeToolResult(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"single line", "Found 3 files", "Found 3 files"},
		{"multi line", "line one\nline two\nline three", "line one  (+2 lines)"},
		{"empty", "", "(no output)"},
		{"whitespace only", "   \n  ", "(no output)"},
		{"trailing newline", "only line\n", "only line"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := summarizeToolResult(tt.in); got != tt.want {
				t.Errorf("summarizeToolResult(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
