package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// The recorded notice carries the whole report for the model. A resume used to
// paste all of it into the main transcript, uncollapsible, duplicating the Task
// block that already stands for that child.
func TestReplayedSubagentReportIsOneLine(t *testing.T) {
	report := "I have all the information I need. Here is the design analysis.\n\n---\n\n# Design Analysis\n\n" +
		strings.Repeat("a paragraph of the full report\n", 40)
	notice := "[Background subagent task-6 (Analyze pw code agent loop) completed]\n" +
		report + "\n(pass task-6 as task_id for follow-up work in the same context)"

	items := buildTranscriptItems([]HistoryItem{{Kind: "notice", Text: notice}}, "me:test/model", "bob", 160, "", nil)
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	// Wide enough that the marker fits one row; narrower wraps, as live does too.
	lines := items[0].render(160)
	body := ansi.Strip(strings.Join(lines, "\n"))

	if len(lines) != 1 {
		t.Errorf("a delivered report rendered %d lines, want 1:\n%s", len(lines), body)
	}
	if !strings.Contains(body, "Analyze pw code agent loop") {
		t.Errorf("the child is not named:\n%s", body)
	}
	if !strings.Contains(body, "reported back") {
		t.Errorf("missing the delivery marker:\n%s", body)
	}
	if strings.Contains(body, "a paragraph of the full report") {
		t.Errorf("the full report leaked into the main transcript:\n%s", body)
	}
	if strings.Contains(body, "task_id") {
		t.Errorf("harness plumbing leaked into the transcript:\n%s", body)
	}
}

func TestParseSubagentNotice(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want *subagentNotice
	}{
		{
			name: "completed", in: "[Background subagent task-6 (Analyze the loop) completed]\n439 files scanned\n(pass task-6 as task_id for follow-up work in the same context)",
			want: &subagentNotice{id: "task-6", description: "Analyze the loop", preview: "439 files scanned", body: "439 files scanned"},
		},
		{
			name: "failed keeps the error as the preview", in: "[Background subagent task-2 (probe) failed]\nError: provider overloaded\n(pass task-2 as task_id for follow-up work in the same context)",
			want: &subagentNotice{id: "task-2", description: "probe", preview: "Error: provider overloaded", body: "Error: provider overloaded"},
		},
		{
			name: "interim", in: "[Message from subagent task-3 (scan) — it is still working]\nhalfway through\n(pass task-3 as task_id to send it direction)",
			want: &subagentNotice{id: "task-3", description: "scan", preview: "halfway through", body: "halfway through", interim: true},
		},
		{
			name: "a description keeps its own parentheses", in: "[Background subagent task-8 (Analyze (nested) loop) completed]\ndone\n(pass task-8 as task_id for follow-up work in the same context)",
			want: &subagentNotice{id: "task-8", description: "Analyze (nested) loop", preview: "done", body: "done"},
		},
		{
			name: "interrupted is silent and has no body", in: "[Background subagent task-4 (deploy) was interrupted by the user and returned no result]\n(pass task-4 as task_id to resume it)",
			want: &subagentNotice{id: "task-4", description: "deploy", silent: true},
		},
		{
			name: "background command exit", in: "[Background command bash-1 (npm test) exited with code 0]\n(use BashOutput with bash_id bash-1 to read its output)",
			want: &subagentNotice{id: "bash-1", description: "npm test", preview: "exited with code 0"},
		},
		{
			name: "background command label keeps its own parentheses", in: "[Background command bash-2 (run (all) tests) exited with code 2]\n(use BashOutput with bash_id bash-2 to read its output)",
			want: &subagentNotice{id: "bash-2", description: "run (all) tests", preview: "exited with code 2"},
		},
		{name: "bracketed command notice without a label", in: "[Background command bash-3 exited]\nbody"},
		// Anything else is an ordinary notice and must keep its full text.
		{name: "plain notice", in: "Connection interrupted. Reconnecting…"},
		{name: "bracketed but not a subagent", in: "[pw code: something else]\nbody"},
		{name: "no description", in: "[Background subagent task-9 completed]\nbody"},
		{name: "unclosed description", in: "[Background subagent task-9 (deploy completed]\nbody"},
		{name: "empty", in: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseSubagentNotice(tt.in)
			if (got == nil) != (tt.want == nil) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			if got != nil && *got != *tt.want {
				t.Errorf("got %+v, want %+v", *got, *tt.want)
			}
		})
	}
}

// The user stopping a child is told to the model only: the live root transcript
// draws nothing, so a replay must not claim the child reported back.
func TestReplayedInterruptedSubagentDrawsNothing(t *testing.T) {
	items := buildTranscriptItems([]HistoryItem{{
		Kind: "notice",
		Text: "[Background subagent task-4 (deploy) was interrupted by the user and returned no result]\n(pass task-4 as task_id to resume it)",
	}}, "me:test/model", "bob", 160, "", nil)
	if len(items) != 0 {
		body := ansi.Strip(strings.Join(items[0].render(160), "\n"))
		t.Errorf("an interrupted child rendered %d items, want 0:\n%s", len(items), body)
	}
}

// An ordinary notice keeps its full text.
func TestReplayedPlainNoticeIsUnchanged(t *testing.T) {
	items := buildTranscriptItems([]HistoryItem{
		{Kind: "notice", Text: "Connection interrupted.\nReconnecting in about 1s…"},
	}, "me:test/model", "bob", 80, "", nil)
	body := ansi.Strip(strings.Join(items[0].render(80), "\n"))
	if !strings.Contains(body, "Reconnecting in about 1s") {
		t.Errorf("a plain notice lost its body:\n%s", body)
	}
}
