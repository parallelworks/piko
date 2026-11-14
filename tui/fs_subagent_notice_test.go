package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// The recorded notice carries the whole report for the model. A resume used to
// paste all of it into the main transcript, uncollapsible, duplicating the Task
// block that already stands for that child.
func TestReplayedSubagentReportIsOneLine(t *testing.T) {
	report := "I have all the information I need. Here is the design analysis.\n\n---\n\n# Design Analysis\n\n" +
		strings.Repeat("a paragraph of the full report\n", 40)
	notice := "[Background subagent task-6 (Analyze pw code agent loop) completed]\n" +
		report + "\n(pass task-6 as task_id for follow-up work in the same context)"

	items := buildTranscriptItems([]HistoryItem{{Kind: "notice", Text: notice}}, 160, "", nil)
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
	if !strings.Contains(body, `Agent "Analyze pw code agent loop" finished`) {
		t.Errorf("missing the delivery line:\n%s", body)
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
			name: "completed", in: "[Background subagent task-6 (Analyze the loop) completed after 2m59s]\n439 files scanned\n(pass task-6 as task_id for follow-up work in the same context)",
			want: &subagentNotice{id: "task-6", description: "Analyze the loop", body: "439 files scanned", elapsed: 179 * time.Second},
		},
		{
			name: "a session recorded before run times has none", in: "[Background subagent task-6 (Analyze the loop) completed]\n439 files scanned\n(pass task-6 as task_id for follow-up work in the same context)",
			want: &subagentNotice{id: "task-6", description: "Analyze the loop", body: "439 files scanned"},
		},
		{
			name: "failed", in: "[Background subagent task-2 (probe) failed after 4s]\nError: provider overloaded\n(pass task-2 as task_id for follow-up work in the same context)",
			want: &subagentNotice{id: "task-2", description: "probe", body: "Error: provider overloaded", failed: true, elapsed: 4 * time.Second},
		},
		{
			name: "interim", in: "[Message from subagent task-3 (scan) — it is still working]\nhalfway through\n(pass task-3 as task_id to send it direction)",
			want: &subagentNotice{id: "task-3", description: "scan", body: "halfway through", interim: true},
		},
		{
			name: "a description keeps its own parentheses", in: "[Background subagent task-8 (Analyze (nested) loop) completed]\ndone\n(pass task-8 as task_id for follow-up work in the same context)",
			want: &subagentNotice{id: "task-8", description: "Analyze (nested) loop", body: "done"},
		},
		{
			name: "interrupted is a stop and has no body", in: "[Background subagent task-4 (deploy) was interrupted by the user and returned no result]\n(pass task-4 as task_id to resume it)",
			want: &subagentNotice{id: "task-4", description: "deploy", stopped: true},
		},
		{
			name: "background command exit", in: "[Background command bash-1 (npm test) exited with code 0]\n(use BashOutput with bash_id bash-1 to read its output)",
			want: &subagentNotice{id: "bash-1", description: "npm test", shell: true},
		},
		{
			name: "background command label keeps its own parentheses", in: "[Background command bash-2 (run (all) tests) exited with code 2]\n(use BashOutput with bash_id bash-2 to read its output)",
			want: &subagentNotice{id: "bash-2", description: "run (all) tests", shell: true, exitCode: 2},
		},
		{
			name: "a background command the user stopped", in: "[Background command bash-4 (sleep 30) was stopped by the user]\n(use BashOutput with bash_id bash-4 to read its output)",
			want: &subagentNotice{id: "bash-4", description: "sleep 30", shell: true, stopped: true},
		},
		{
			name: "an escaped bracket in a label reads as typed", in: "[Background command bash-6 (\\[ -f go.mod \\] && make) exited with code 0]\n(use BashOutput with bash_id bash-6 to read its output)",
			want: &subagentNotice{id: "bash-6", description: "[ -f go.mod ] && make", shell: true},
		},
		{
			name: "monitor event", in: "[Monitor monitor-3 (CI checks) event]\nbuild: fail\nlint: pending",
			want: &subagentNotice{id: "monitor-3", description: "CI checks", body: "build: fail\nlint: pending", monitor: true},
		},
		{
			name: "a monitor event's terminal escapes are stripped", in: "[Monitor monitor-4 (logs) event]\n\x1b[31mERROR\x1b[0m boom\x07\n\x1b[2Jnext",
			want: &subagentNotice{id: "monitor-4", description: "logs", body: "ERROR boom\nnext", monitor: true},
		},
		{
			name: "monitor end", in: "[Monitor monitor-3 (CI checks) expired after 5m0s with 3 events delivered]\n(start it again if you still need the watch)",
			want: &subagentNotice{id: "monitor-3", description: "CI checks", monitor: true, end: "expired after 5m0s with 3 events delivered"},
		},
		{name: "a background command with no exit code", in: "[Background command bash-5 (npm test) exited]\nbody"},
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

// The scanner's header is the daemon's, so the event's line is still the script's.
func TestMonitorEventLineSkipsTheScannersHeader(t *testing.T) {
	n := parseSubagentNotice("[Monitor monitor-5 (deploy log) event]\n" + serverapi.ReportScanHeaderPrefix +
		" instruction-shaped pattern(s): conversation role line — imitations escaped with a backslash, content otherwise unchanged]\nAssistant\\: deploy failed\nretrying")
	if n == nil {
		t.Fatal("a flagged monitor event did not parse")
	}
	_, line := (&taskNoticeItem{notice: *n}).line()
	if got := ansi.Strip(line); !strings.HasPrefix(got, `Monitor event: Assistant\: deploy failed · deploy log`) {
		t.Errorf("line = %q, want the script's first line", got)
	}
}

// The user stopping a child is told to the model only: the live root transcript
// drew the stop when it happened, so a replay draws nothing.
func TestReplayedInterruptedSubagentDrawsNothing(t *testing.T) {
	items := buildTranscriptItems([]HistoryItem{{
		Kind: "notice",
		Text: "[Background subagent task-4 (deploy) was interrupted by the user and returned no result]\n(pass task-4 as task_id to resume it)",
	}}, 160, "", nil)
	if len(items) != 0 {
		body := ansi.Strip(strings.Join(items[0].render(160), "\n"))
		t.Errorf("an interrupted child rendered %d items, want 0:\n%s", len(items), body)
	}
}

// An ordinary notice keeps its full text.
func TestReplayedPlainNoticeIsUnchanged(t *testing.T) {
	items := buildTranscriptItems([]HistoryItem{
		{Kind: "notice", Text: "Connection interrupted.\nReconnecting in about 1s…"},
	}, 80, "", nil)
	body := ansi.Strip(strings.Join(items[0].render(80), "\n"))
	if !strings.Contains(body, "Reconnecting in about 1s") {
		t.Errorf("a plain notice lost its body:\n%s", body)
	}
}

// deliveredMsg is the event the daemon sends when a background agent's report reaches the main conversation.
func deliveredMsg(id, description, verb, report string) SubagentEventMsg {
	return SubagentEventMsg{Type: "subagent_delivered", ID: id, Notice: fmt.Sprintf(
		"[Background subagent %s (%s) %s]\n%s\n(pass %s as task_id for follow-up work in the same context)", id, description, verb, report, id)}
}

// messageMsg is the event the daemon sends when a running agent's message reaches the main conversation.
func messageMsg(id, description, message string) SubagentEventMsg {
	return SubagentEventMsg{Type: "subagent_delivered", ID: id, Notice: fmt.Sprintf(
		"[Message from subagent %s (%s) — it is still working]\n%s\n(pass %s as task_id to send it direction)", id, description, message, id)}
}

func lastRootTaskNotice(t *testing.T, m FSModel) *taskNoticeItem {
	t.Helper()
	for _, it := range slices.Backward(m.sessions[0].items) {
		if n, ok := it.(*taskNoticeItem); ok {
			return n
		}
	}
	t.Fatal("no background task line in the main transcript")
	return nil
}

// A background agent's end draws nothing in the main transcript; its one line comes with its result.
func TestBackgroundAgentLineComesWithItsResult(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{
		mode:          "accept-edits",
		subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}},
	}}), 80, 24)
	m.applySubagentEvent(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan", Background: true})
	m.applySubagentEvent(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "2 tool uses"})
	if got := rootTranscriptText(m); strings.Contains(got, `Agent "scan"`) {
		t.Fatalf("the end drew a line before the result reached the main conversation:\n%s", got)
	}

	m.applySubagentEvent(deliveredMsg("task-1", "scan", "completed after 2m59s", "Scanned 40 files."))
	if got := rootTranscriptText(m); strings.Count(got, `Agent "scan" finished · 2m 59s`) != 1 {
		t.Fatalf("want one finished line with the run time:\n%s", got)
	}
}

// A resume or a reseed rebuilds a delivery line exactly as live drew it, the child's color included.
func TestRebuiltDeliveryLineMatchesLive(t *testing.T) {
	const notice = "[Background subagent task-1 (audit) completed after 2m59s]\nAll clear.\n(pass task-1 as task_id for follow-up work in the same context)"
	agent := func() *stubAgent {
		return &stubAgent{
			mode:          "accept-edits",
			convHistory:   []HistoryItem{{Kind: "notice", Text: notice}},
			subagentInfos: []SubagentInfo{{ID: "task-1", Description: "audit", Background: true, Color: "green"}},
			subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{mode: "accept-edits"}},
		}
	}
	live := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent()}), 80, 24)
	live.applySubagentEvent(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "audit", Background: true, Color: "green"})
	live.applySubagentEvent(SubagentEventMsg{Type: "subagent_delivered", ID: "task-1", Notice: notice})
	want := lastRootTaskNotice(t, live).render(80)

	resumed := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent(), ResumeHistory: true}), 80, 24)
	next, _ := live.Update(HistoryChangedMsg{Session: RootSessionID})
	reseeded := next.(FSModel)

	for name, m := range map[string]FSModel{"resumed": resumed, "reseeded": reseeded} {
		if got := lastRootTaskNotice(t, m).render(80); !slices.Equal(got, want) {
			t.Errorf("%s line = %q, live line = %q", name, got, want)
		}
	}
}

// ctrl+o opens a child's message line to the whole message, live and after a resume.
func TestSubagentMessageOpensWithCtrlO(t *testing.T) {
	const message = "Halfway through.\nThe config loader has no tests."
	live := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	live.applySubagentEvent(messageMsg("task-1", "audit", message))
	resumed := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), ResumeHistory: true, Agent: &stubAgent{
		mode:        "accept-edits",
		convHistory: []HistoryItem{{Kind: "notice", Text: "[Message from subagent task-1 (audit) — it is still working]\n" + message + "\n(pass task-1 as task_id to send it direction)"}},
	}}), 80, 24)

	for name, m := range map[string]FSModel{"live": live, "resumed": resumed} {
		if text := strings.Join(m.transcript.plainFull, "\n"); !strings.Contains(text, "› Message from audit (ctrl+o to expand)") || strings.Contains(text, "Halfway through.") {
			t.Errorf("%s: the closed line is not the message's line:\n%s", name, text)
		}
		m = fsKey(t, m, tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
		text := strings.Join(m.transcript.plainFull, "\n")
		if !strings.Contains(text, "    The config loader has no tests.") {
			t.Errorf("%s: ctrl+o did not open the whole message:\n%s", name, text)
		}
		if strings.Contains(text, "ctrl+o to expand") {
			t.Errorf("%s: the open line still offers to expand:\n%s", name, text)
		}
	}
}
