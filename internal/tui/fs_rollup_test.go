package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/internal/browser"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/serverapi"
)

// runTools drives a turn's worth of tool calls through the live event path.
func runTools(t *testing.T, m FSModel, calls ...[3]string) FSModel {
	t.Helper()
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: make(chan any)})
	m = started.(FSModel)
	for _, c := range calls {
		s, _ := m.Update(agentToolStartMsg{Name: c[0], Args: c[1]})
		m = s.(FSModel)
		e, _ := m.Update(agentToolEndMsg{Name: c[0], Result: c[2]})
		m = e.(FSModel)
	}
	return m
}

// openCall and openRun record the choice a click would, so a test opens a block
// the way the user does rather than writing the derived flag.
func openCall(m FSModel, ordinal int) { m.cur().collapse.set(blockRef{ordinal: ordinal}, false) }
func openRun(m FSModel, ordinal int) {
	m.cur().collapse.set(blockRef{ordinal: ordinal, run: true}, false)
}

func itemTypes(items []transcriptItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		switch v := it.(type) {
		case *toolGroupItem:
			out[i] = "group"
			if len(v.tools) > 1 {
				out[i] = "group" + strings.Repeat("+", len(v.tools)-1)
			}
		case *toolItem:
			out[i] = "tool:" + v.name
		case *assistantItem:
			out[i] = "assistant"
		case *userItem:
			out[i] = "user"
		case *noticeItem:
			out[i] = "notice"
		default:
			out[i] = "other"
		}
	}
	return out
}

func TestAppendToolBlockGrouping(t *testing.T) {
	read := func() *toolItem { return &toolItem{name: "ReadFile"} }
	grep := func() *toolItem { return &toolItem{name: "GrepSearch"} }
	edit := func() *toolItem { return &toolItem{name: "EditFile"} }

	t.Run("a lone call starts a run", func(t *testing.T) {
		got := appendToolBlock(nil, read())
		if want := []string{"group"}; !equalStrings(itemTypes(got), want) {
			t.Errorf("items = %v, want %v", itemTypes(got), want)
		}
	})

	t.Run("the second call joins it", func(t *testing.T) {
		got := appendToolBlock(appendToolBlock(nil, read()), grep())
		if want := []string{"group+"}; !equalStrings(itemTypes(got), want) {
			t.Errorf("items = %v, want %v", itemTypes(got), want)
		}
	})

	t.Run("a third call extends the run", func(t *testing.T) {
		got := appendToolBlock(appendToolBlock(appendToolBlock(nil, read()), grep()), read())
		if g := got[0].(*toolGroupItem); len(g.tools) != 3 {
			t.Errorf("run holds %d calls, want 3", len(g.tools))
		}
	})

	t.Run("an edit stands alone and splits the run", func(t *testing.T) {
		var items []transcriptItem
		for _, tl := range []*toolItem{read(), grep(), edit(), read(), grep()} {
			items = appendToolBlock(items, tl)
		}
		want := []string{"group+", "tool:EditFile", "group+"}
		if !equalStrings(itemTypes(items), want) {
			t.Errorf("items = %v, want %v", itemTypes(items), want)
		}
	})

	t.Run("a non-tool item splits the run", func(t *testing.T) {
		items := appendToolBlock(nil, read())
		items = append(items, &assistantItem{raw: "thinking"})
		items = appendToolBlock(items, grep())
		want := []string{"group", "assistant", "group"}
		if !equalStrings(itemTypes(items), want) {
			t.Errorf("items = %v, want %v", itemTypes(items), want)
		}
	})

	t.Run("a thought between two calls folds into the run", func(t *testing.T) {
		items := appendToolBlock(nil, read())
		items = append(items, &thinkingItem{raw: "**Checking**"})
		items = appendToolBlock(items, grep())
		if want := []string{"group+"}; !equalStrings(itemTypes(items), want) {
			t.Fatalf("items = %v, want %v", itemTypes(items), want)
		}
		g := items[0].(*toolGroupItem)
		if len(g.members) != 3 || len(g.tools) != 2 {
			t.Errorf("run holds %d members and %d calls, want 3 and 2", len(g.members), len(g.tools))
		}
		if _, ok := g.members[1].(*thinkingItem); !ok {
			t.Errorf("the thought is not between the calls: %T", g.members[1])
		}
	})

	t.Run("a thought before the first call keeps its own line", func(t *testing.T) {
		items := []transcriptItem{&thinkingItem{raw: "**Planning**"}}
		items = appendToolBlock(items, read())
		items = appendToolBlock(items, grep())
		if want := []string{"other", "group+"}; !equalStrings(itemTypes(items), want) {
			t.Errorf("items = %v, want %v", itemTypes(items), want)
		}
	})

	t.Run("an opened run shows the folded thought, a closed one does not", func(t *testing.T) {
		items := appendToolBlock(nil, &toolItem{name: "ReadFile", done: true, result: "x"})
		items = append(items, &thinkingItem{raw: "**Checking the count**"})
		items = appendToolBlock(items, &toolItem{name: "GrepSearch", done: true, result: "y"})
		g := items[0].(*toolGroupItem)
		g.collapsed = true
		if body := ansi.Strip(strings.Join(g.render(80), "\n")); strings.Contains(body, "Checking the count") {
			t.Errorf("closed run shows the thought:\n%s", body)
		}
		g.collapsed = false
		if body := ansi.Strip(strings.Join(g.render(80), "\n")); !strings.Contains(body, "Checking the count") {
			t.Errorf("open run hides the thought:\n%s", body)
		}
	})

	t.Run("an approval folds into its call's run", func(t *testing.T) {
		items := appendToolBlock(nil, read())
		items = appendDecision(items, nil, serverapi.ToolDecision{By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionApproved, Action: "cat a.go"}, false)
		items = appendToolBlock(items, grep())
		if want := []string{"group+"}; !equalStrings(itemTypes(items), want) {
			t.Fatalf("items = %v, want %v", itemTypes(items), want)
		}
		if _, ok := items[0].(*toolGroupItem).members[1].(*noticeItem); !ok {
			t.Errorf("the approval is not under its call: %T", items[0].(*toolGroupItem).members[1])
		}
	})

	t.Run("an approval that arrives before its call stays in view", func(t *testing.T) {
		items := appendToolBlock(nil, &toolItem{name: "ReadFile", done: true})
		items = appendDecision(items, nil, serverapi.ToolDecision{By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionApproved, Action: "cat b.go"}, false)
		if want := []string{"group", "notice"}; !equalStrings(itemTypes(items), want) {
			t.Errorf("items = %v, want %v", itemTypes(items), want)
		}
	})

	t.Run("an approval that saved rules stays in view", func(t *testing.T) {
		items := appendToolBlock(nil, read())
		items = appendDecision(items, nil, serverapi.ToolDecision{By: serverapi.DecisionByUser, Status: serverapi.DecisionApproved, Note: "rules saved for this repository", Action: "cat a.go"}, true)
		if want := []string{"group", "notice"}; !equalStrings(itemTypes(items), want) {
			t.Errorf("items = %v, want %v", itemTypes(items), want)
		}
	})

	t.Run("a denial stays in view and ends the run", func(t *testing.T) {
		items := appendToolBlock(nil, read())
		items = appendDecision(items, nil, serverapi.ToolDecision{By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionDenied, Action: "cat a.go"}, false)
		items = appendToolBlock(items, grep())
		if want := []string{"group", "notice", "group"}; !equalStrings(itemTypes(items), want) {
			t.Errorf("items = %v, want %v", itemTypes(items), want)
		}
	})

	t.Run("Task never joins a run", func(t *testing.T) {
		items := appendToolBlock(appendToolBlock(nil, &toolItem{name: "Task"}), &toolItem{name: "Task"})
		want := []string{"tool:Task", "tool:Task"}
		if !equalStrings(itemTypes(items), want) {
			t.Errorf("items = %v, want %v", itemTypes(items), want)
		}
	})
}

// The live and replayed paths must produce the same transcript shape, or a
// resume would redraw a conversation differently from how it was watched.
func TestRollupLiveAndReplayAgree(t *testing.T) {
	calls := [][3]string{
		{"ReadFile", `{"path":"a.go"}`, "     1\tpackage a\n"},
		{"GrepSearch", `{"pattern":"x"}`, "a.go\nb.go"},
		{"Bash", `{"command":"ls"}`, "a.go"},
		{"EditFile", `{"path":"a.go","old_string":"a","new_string":"b"}`, "Edited a.go: replaced 1 occurrence(s)"},
		{"ReadFile", `{"path":"b.go"}`, "     1\tpackage b\n"},
		{"GrepSearch", `{"pattern":"y"}`, "No matches found."},
	}

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m = runTools(t, m, calls...)

	history := []HistoryItem{}
	for _, c := range calls {
		history = append(history,
			HistoryItem{Kind: "tool_call", ToolName: c[0], ToolArgs: c[1]},
			HistoryItem{Kind: "tool_result", Text: c[2]},
		)
	}
	replayed := buildTranscriptItems(history, 80, "", nil)

	live := itemTypes(m.cur().items)
	if got := itemTypes(replayed); !equalStrings(got, live) {
		t.Errorf("replay = %v\nlive   = %v", got, live)
	}
	if want := []string{"group++", "tool:EditFile", "group+"}; !equalStrings(live, want) {
		t.Errorf("grouping = %v, want %v", live, want)
	}
}

func TestRollupCollapsedRendersOneLine(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m,
		[3]string{"ReadFile", `{"path":"a.go"}`, strings.Repeat("     1\tx\n", 40)},
		[3]string{"GrepSearch", `{"pattern":"x"}`, strings.Repeat("hit.go\n", 30)},
		[3]string{"Bash", `{"command":"ls"}`, strings.Repeat("out\n", 30)},
	)

	g, ok := m.cur().items[len(m.cur().items)-1].(*toolGroupItem)
	if !ok {
		t.Fatalf("tail is %T, want a rollup", m.cur().items[len(m.cur().items)-1])
	}
	lines := g.render(m.contentWidth())
	if len(lines) != 1 {
		t.Fatalf("collapsed rollup rendered %d lines, want 1:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	if got := ansi.Strip(lines[0]); !strings.Contains(got, "Searched for 1 pattern, read 1 file, ran 1 shell command") {
		t.Errorf("rollup line = %q", got)
	}
}

// stepOut runs the viewed session's calls past holdRunningCall, after which each shows under its run's line.
func stepOut(m FSModel) FSModel {
	for _, t := range m.cur().running {
		t.arrived = time.Now().Add(-holdRunningCall)
	}
	m.rebuild()
	return m
}

// A quick call counts in the run's line from its start with nothing under it, so finishing only changes the line.
func TestRollupHoldsAQuickCallInItsLine(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"})
	s, _ := m.Update(agentToolStartMsg{Name: "GrepSearch", Args: `{"pattern":"quick"}`})
	m = s.(FSModel)

	g := m.cur().items[len(m.cur().items)-1].(*toolGroupItem)
	running := ansi.Strip(strings.Join(g.render(m.contentWidth()), "\n"))
	if running != "● Searching for 1 pattern, reading 1 file…" {
		t.Errorf("a call just started left the run's line:\n%s", running)
	}

	e, _ := m.Update(agentToolEndMsg{Name: "GrepSearch", Result: "hit\n"})
	m = e.(FSModel)
	if done := ansi.Strip(strings.Join(g.render(m.contentWidth()), "\n")); done != "  Searched for 1 pattern, read 1 file" {
		t.Errorf("finishing a quick call did more than change the line's tense:\n%s", done)
	}
}

// A call waiting on a prompt shows under the line at once, so the prompt's command is in view.
func TestRollupShowsACallWaitingOnAPrompt(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"})
	s, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"rm -rf build"}`})
	s, _ = s.(FSModel).Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "recursive or forced deletion with rm", Result: make(chan ConfirmResult, 1)})
	m = s.(FSModel)

	g := m.cur().items[len(m.cur().items)-1].(*toolGroupItem)
	lines := g.render(m.contentWidth())
	if got := ansi.Strip(lines[0]); got != "● Reading 1 file, running 1 shell command…" {
		t.Errorf("rollup line = %q, want the call waiting on the prompt counted as running", got)
	}
	if body := ansi.Strip(strings.Join(lines, "\n")); !strings.Contains(body, "rm -rf build") {
		t.Errorf("the call waiting on the prompt is not shown:\n%s", body)
	}
}

// A prompt names no call, so a batch's calls all show, the one it asks about among them.
func TestPromptShowsTheCallItAsksAboutInABatch(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"})
	s, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"rm -rf build"}`, CallID: "a"})
	s, _ = s.(FSModel).Update(agentToolStartMsg{Name: "GrepSearch", Args: `{"pattern":"quick"}`, CallID: "b"})
	s, _ = s.(FSModel).Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "recursive or forced deletion with rm", Result: make(chan ConfirmResult, 1)})
	m = s.(FSModel)

	g := m.cur().items[len(m.cur().items)-1].(*toolGroupItem)
	if body := ansi.Strip(strings.Join(g.render(m.contentWidth()), "\n")); !strings.Contains(body, "rm -rf build") {
		t.Errorf("the batch's call waiting on the prompt is not shown:\n%s", body)
	}
}

// A child's prompt shows over the root's window, but it is the child's call that waits on it.
func TestPromptReleasesTheAskingSessionsCall(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"})
	child := &agentSession{id: "task-3", name: "audit", agent: &stubAgent{mode: "accept-edits"}, taskRunning: true}
	asked := &toolItem{name: "Bash", args: `{"command":"rm -rf build"}`, started: time.Now(), arrived: time.Now()}
	child.items = appendToolBlock(child.items, asked)
	child.running = []*toolItem{asked}
	m.sessions = append(m.sessions, child)
	m.sessionByID[child.id] = child

	s, _ := m.Update(agentToolStartMsg{Name: "GrepSearch", Args: `{"pattern":"quick"}`})
	s, _ = s.(FSModel).Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Agent: "audit", Session: child.id, Result: make(chan ConfirmResult, 1)})
	m = s.(FSModel)

	if asked.held() {
		t.Error("the child's call waiting on the prompt is still held back")
	}
	if !m.cur().running[0].held() {
		t.Error("the root's call lost its hold to the child's prompt")
	}
}

// A call still in flight hangs under the run's line, which reads as running until it finishes.
func TestRollupShowsTheRunningCall(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"})
	s, _ := m.Update(agentToolStartMsg{Name: "GrepSearch", Args: `{"pattern":"slow"}`})
	m = stepOut(s.(FSModel))

	g := m.cur().items[len(m.cur().items)-1].(*toolGroupItem)
	lines := g.render(m.contentWidth())
	if got := ansi.Strip(lines[0]); got != "● Searching for 1 pattern, reading 1 file…" {
		t.Errorf("rollup line = %q, want every call counted as running behind the dot", got)
	}
	if got := ansi.Strip(lines[1]); got != "  ⎿ Grep(slow)" {
		t.Errorf("the running call does not hang off the line: %q", got)
	}
	body := ansi.Strip(strings.Join(lines, "\n"))
	if strings.Contains(body, "a.go") {
		t.Errorf("the finished call kept its block under the rollup:\n%s", body)
	}

	e, _ := m.Update(agentToolEndMsg{Name: "GrepSearch", Result: "hit\n"})
	m = e.(FSModel)
	body = ansi.Strip(strings.Join(g.render(m.contentWidth()), "\n"))
	if body != "  Searched for 1 pattern, read 1 file" {
		t.Errorf("the finished call did not fold into the run:\n%s", body)
	}
}

// The point of showing the running call is reading what it is about to do, so
// its arguments are the full ones, not the clipped summary.
func TestRunningCallShowsUnclippedArgs(t *testing.T) {
	command := "pw workflows runs logs --run-level --tail 80 nightly-build-workflow-00001 2>&1 | tail -90"
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m, [3]string{"Bash", `{"command":"go vet ./..."}`, "ok\n"})
	s, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"` + command + `"}`})
	m = stepOut(s.(FSModel))

	g := m.cur().items[len(m.cur().items)-1].(*toolGroupItem)
	body := ansi.Strip(strings.Join(g.render(m.contentWidth()), "\n"))
	// The command wraps, so compare it with its wrapping removed.
	flat := strings.Join(strings.Fields(body), " ")
	if !strings.Contains(flat, strings.Join(strings.Fields(command), " ")) {
		t.Errorf("the running command was not shown in full:\n%s", body)
	}
}

// A failed call folds into the run like any other, counted in the tally rather
// than kept as its own block.
func TestRollupFoldsFailures(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"})
	s, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"nope"}`})
	m = s.(FSModel)
	e, _ := m.Update(agentToolEndMsg{Name: "Bash", Result: "command not found", IsError: true})
	m = e.(FSModel)

	g := m.cur().items[len(m.cur().items)-1].(*toolGroupItem)
	body := ansi.Strip(strings.Join(g.render(m.contentWidth()), "\n"))
	if !strings.Contains(body, "ran 1 shell command") {
		t.Errorf("a failed call was left out of the rollup:\n%s", body)
	}
	if strings.Contains(body, "command not found") {
		t.Errorf("a failed call kept its block under the rollup:\n%s", body)
	}
}

func TestRollupSummaryStaysNeutralAfterFailure(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		isError      bool
	}{
		{name: "tool error", result: "Error: shell could not start", isError: true},
		{name: "nonzero exit", result: "Exit code: 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
			m = sizedFS(t, m, 100, 24)
			m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"})
			s, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"false"}`})
			m = s.(FSModel)
			e, _ := m.Update(agentToolEndMsg{Name: "Bash", Result: tc.result, IsError: tc.isError})
			m = e.(FSModel)
			s, _ = m.Update(agentToolStartMsg{Name: "ReadFile", Args: `{"path":"b.go"}`})
			m = s.(FSModel)
			g := rollupIn(t, m)

			for _, visible := range []bool{false, true} {
				if visible {
					m = stepOut(m)
				}
				if line := g.render(m.contentWidth())[0]; line != stepDotStyle.Render("●")+" Reading 2 files, running 1 shell command…" {
					t.Errorf("a failed member colored the working summary (visible call: %t):\n%q", visible, line)
				}
			}

			e, _ = m.Update(agentToolEndMsg{Name: "ReadFile", Result: "     1\ty\n"})
			m = e.(FSModel)
			if line := g.render(m.contentWidth())[0]; line != "  "+toolResultStyle.Render("Read 2 files, ran 1 shell command")+toolResultStyle.Render(" · ")+errorStyle.Render("1 failed") {
				t.Errorf("finished summary = %q, want it neutral with the failure counted in red after it", line)
			}

			m = fsKey(t, m, tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
			if body := strings.Join(g.render(m.contentWidth()), "\n"); !strings.Contains(body, errorStyle.Render(tc.result)) {
				t.Errorf("expanding the run did not show the failure in red:\n%q", body)
			}

			replayed := buildTranscriptItems([]HistoryItem{
				{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"a.go"}`},
				{Kind: "tool_result", Text: "     1\tx\n"},
				{Kind: "tool_call", ToolName: "Bash", ToolArgs: `{"command":"false"}`},
				{Kind: "tool_result", Text: tc.result},
				{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"b.go"}`},
				{Kind: "tool_result", Text: "     1\ty\n"},
			}, m.contentWidth(), "", nil)
			m.cur().collapse.applyTo(replayed, false)
			if got, want := replayed[0].(*toolGroupItem).render(m.contentWidth()), g.render(m.contentWidth()); !slices.Equal(got, want) {
				t.Errorf("live failure styling changed after replay:\n%q\nwant:\n%q", got, want)
			}
		})
	}
}

// Only a call that ran and failed counts on its run's line: not one the user turned down or stopped, nobody could approve, or whose turn ended first.
func TestRunLineCountsOnlyFailedCalls(t *testing.T) {
	g := &toolGroupItem{collapsed: true}
	for _, result := range []string{
		"boom\nExit code: 1",
		serverapi.RejectedToolUse(""),
		serverapi.UnattendedToolUse("rm -rf build"),
		serverapi.UserInterruptedTool("Bash"),
		orphanedCallResult,
	} {
		g.add(&toolItem{name: "Bash", done: true, result: result, isError: true})
	}
	g.add(&toolItem{name: "Bash", done: true, result: "ok"})

	if line := g.render(80)[0]; line != "  "+toolResultStyle.Render("Ran 6 shell commands")+toolResultStyle.Render(" · ")+errorStyle.Render("1 failed") {
		t.Errorf("line = %q, want only the exit counted as failed", line)
	}
}

// A turn that fails mid-call sends no end for it, so its run must stop reading as running.
func TestAgentErrorSettlesTheRunningCall(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"})
	s, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"sleep 5"}`})
	m = s.(FSModel)
	g := m.cur().items[len(m.cur().items)-1].(*toolGroupItem)

	e, _ := m.Update(agentErrorMsg{Err: errors.New("stream reset")})
	m = e.(FSModel)
	if line := ansi.Strip(g.render(m.contentWidth())[0]); line != "  Read 1 file, ran 1 shell command" {
		t.Errorf("a failed turn left its run reading as running: %q", line)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if body := ansi.Strip(strings.Join(g.render(m.contentWidth()), "\n")); strings.Contains(body, serverapi.UserInterruptedTool("Bash")) {
		t.Errorf("a failed turn's call reads as stopped by the user:\n%s", body)
	}
}

func TestCtrlOTogglesVerboseTranscriptWide(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m,
		[3]string{"ReadFile", `{"path":"a.go"}`, strings.Repeat("     1\tx\n", 20)},
		[3]string{"GrepSearch", `{"pattern":"x"}`, strings.Repeat("hit.go\n", 20)},
	)
	g := m.cur().items[len(m.cur().items)-1].(*toolGroupItem)
	collapsed := len(g.render(m.contentWidth()))

	m = fsKey(t, m, tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if !m.transcript.verbose {
		t.Fatal("ctrl+o did not turn verbose on")
	}
	if g.collapsed {
		t.Error("verbose left the rollup collapsed")
	}
	for _, tl := range g.tools {
		if tl.collapsed {
			t.Errorf("verbose left %s collapsed", tl.name)
		}
	}
	if got := len(g.render(m.contentWidth())); got <= collapsed {
		t.Errorf("expanded rollup (%d lines) not larger than collapsed (%d)", got, collapsed)
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if m.transcript.verbose || !g.collapsed {
		t.Error("a second ctrl+o did not collapse everything again")
	}
}

// Tools that arrive while verbose is on show their full output immediately.
func TestVerboseSeedsNewBlocksExpanded(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, strings.Repeat("     1\tx\n", 20)})

	if tl := callNamed(m.cur().items, "ReadFile"); tl == nil || tl.collapsed {
		t.Fatalf("block appended under verbose should be expanded: %+v", tl)
	}
}

// A row resolves to the one member under it; the rollup line and separators
// belong to the run itself.
func TestRollupRowResolvesToOneMember(t *testing.T) {
	g := &toolGroupItem{collapsed: true, tools: []*toolItem{
		{name: "ReadFile", args: `{"path":"a.go"}`, result: "     1\tx\n", done: true, collapsed: true},
		{name: "GrepSearch", args: `{"pattern":"x"}`, result: "a.go\nb.go", done: true, collapsed: true},
	}}
	g.render(80) // collapsed: only the rollup line
	if got := g.memberAt(0); got != -1 {
		t.Errorf("the rollup line belongs to the run, got member %d", got)
	}

	g.setCollapsed(false)
	lines := g.render(80)
	if len(lines) < 4 {
		t.Fatalf("expanded run rendered %d lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	// The rollup line heads the expanded run, so it stays the row that closes it.
	if got := g.memberAt(0); got != -1 {
		t.Errorf("the rollup header belongs to the run, got member %d", got)
	}
	if got := g.memberAt(1); got != 0 {
		t.Errorf("row 1 should be the first call, got member %d", got)
	}
	if got := g.memberAt(len(lines) - 1); got != 1 {
		t.Errorf("last row should be the second call, got member %d", got)
	}
	if got := g.memberAt(999); got != -1 {
		t.Errorf("an out-of-range row should fall back to the run, got member %d", got)
	}
}

// A narrow window wraps the rollup line instead of overflowing it, and every
// wrapped row still opens and closes the run.
func TestRollupLineWrapsAtNarrowWidth(t *testing.T) {
	g := &toolGroupItem{tools: []*toolItem{
		{name: "mcp__linear-server__get_issue", args: `{}`, result: "ok", done: true, collapsed: true},
		{name: "mcp__github__get_file", args: `{}`, result: "ok", done: true, collapsed: true},
	}}
	const width = 24
	lines := g.render(width)
	var rollup []string
	for i, l := range lines {
		if g.memberAt(i) == 0 {
			break
		}
		if ansi.StringWidth(l) > width {
			t.Errorf("rollup row %d overflows %d columns: %q", i, width, ansi.Strip(l))
		}
		rollup = append(rollup, strings.TrimSpace(ansi.Strip(l)))
	}
	if got, want := strings.Join(rollup, " "), "Called linear-server 1 time, called github 1 time"; got != want {
		t.Errorf("wrapped rollup reads %q, want %q", got, want)
	}
}

// A batch's ends arrive out of order: Claude Code starts the whole batch before
// any call ends, and the native agent ends a batch's Task calls after the rest.
// Only the call id says which block an end closes.
func TestParallelCallsEndByCallID(t *testing.T) {
	const mcp = "mcp__linear__get_issue"
	start := func(name, id string) tea.Msg {
		return agentToolStartMsg{Name: name, Args: `{"id":"` + id + `"}`, CallID: id}
	}
	end := func(name, id string) tea.Msg { return agentToolEndMsg{Name: name, CallID: id, Result: "result " + id} }
	tests := []struct {
		name   string
		events []tea.Msg
	}{
		{"claude code batch", []tea.Msg{start(mcp, "a"), start(mcp, "b"), start(mcp, "c"), end(mcp, "b"), end(mcp, "c"), end(mcp, "a")}},
		{"native batch with tasks", []tea.Msg{start("Task", "a"), start("Bash", "b"), end("Bash", "b"), start("Task", "c"), end("Task", "a"), end("Task", "c")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := runTools(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 100, 24))
			for _, ev := range tt.events {
				next, _ := m.Update(ev)
				m = next.(FSModel)
			}

			got := map[string]string{}
			for _, tl := range transcriptCalls(m.cur().items) {
				got[tl.callID] = tl.result
				if !tl.done {
					got[tl.callID] = "still running"
				}
			}
			if want := map[string]string{"a": "result a", "b": "result b", "c": "result c"}; !maps.Equal(got, want) {
				t.Errorf("calls = %v, want each finished with its own result %v", got, want)
			}
		})
	}
}

// A call still open when its stopped turn ends never ran; it closes as the session records it,
// so it does not read as forever-running inside its rollup.
func TestInterruptFinalizesTheInFlightCall(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"})
	s, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"sleep 100"}`})
	m = s.(FSModel)
	pending := callNamed(m.cur().items, "Bash")

	next, _ := m.interruptTurn()
	endStoppedTurn(t, next.(FSModel))

	if !pending.done || pending.result != serverapi.UserInterruptedTool("Bash") {
		t.Fatalf("interrupted call left as %+v", pending)
	}
}

// The window that stops a turn keeps reading it, so a stopped call draws what the session recorded and a resume reads the same.
func TestAStoppedCallReadsLiveAsItsRecordReplays(t *testing.T) {
	interrupt := func(m FSModel) FSModel {
		next, _ := m.interruptTurn()
		return next.(FSModel)
	}
	atPrompt := func(m FSModel) FSModel {
		next, _ := m.Update(ctrlC)
		return next.(FSModel)
	}
	fromAgentsRow := func(m FSModel) FSModel {
		m.stopSession(0)
		return m
	}
	printed := "1\n2\n3\n" + serverapi.ExitCodePrefix + "-1"
	for _, tc := range []struct {
		name, tool, args string
		prompt           bool
		stop             func(FSModel) FSModel
		record, shown    string
	}{
		{name: "a running command", tool: "Bash", args: `{"command":"seq 3; sleep 100"}`, stop: interrupt, record: printed, shown: "Exit code: -1"},
		{name: "another running tool", tool: "GrepSearch", args: `{"pattern":"TODO"}`, stop: interrupt, record: serverapi.UserInterruptedTool("GrepSearch"), shown: "The user interrupted GrepSearch before it finished."},
		{name: "a call stopped with ctrl+c at its permission prompt", tool: "Bash", args: `{"command":"rm -rf build"}`, prompt: true, stop: atPrompt, record: serverapi.RejectedToolUse(""), shown: "Tool use rejected"},
		{name: "a running command stopped from the agents row", tool: "Bash", args: `{"command":"seq 3; sleep 100"}`, stop: fromAgentsRow, record: printed, shown: "Exit code: -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := runTools(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 100, 24))
			s, _ := m.Update(agentToolStartMsg{Name: tc.tool, Args: tc.args})
			m = s.(FSModel)
			if tc.prompt {
				s, _ = m.Update(ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Result: make(chan ConfirmResult, 1), Done: make(chan struct{})})
				m = s.(FSModel)
			}
			live := callNamed(m.cur().items, tc.tool)
			m = tc.stop(m)
			s, _ = m.Update(agentToolEndMsg{Name: tc.tool, Result: tc.record, Session: rootSessionID})
			endStoppedTurn(t, s.(FSModel))

			replayed := callNamed(buildTranscriptItems([]HistoryItem{
				{Kind: "tool_call", ToolName: tc.tool, ToolArgs: tc.args},
				{Kind: "tool_result", Text: tc.record},
			}, 100, "", nil), tc.tool)
			live.collapsed, replayed.collapsed = true, true
			got, want := live.render(100), replayed.render(100)
			if !slices.Equal(got, want) {
				t.Fatalf("live block\n%s\nreplays as\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if text := ansi.Strip(strings.Join(got, "\n")); !strings.Contains(text, tc.shown) {
				t.Errorf("block does not read %q:\n%s", tc.shown, text)
			}
		})
	}
}

// An edit the stop cut off may not have been written, so it reads as its record, not as applied.
func TestAnInterruptedEditReadsAsNotApplied(t *testing.T) {
	const args = `{"path":"a.go","old_string":"a","new_string":"b"}`
	rejected := (&toolItem{name: "EditFile", args: args, result: serverapi.RejectedToolUse(""), done: true}).render(100)
	for name, result := range map[string]string{
		"recorded now":           serverapi.UserInterruptedTool("EditFile"),
		"recorded by older piko": "Tool execution was interrupted by the user.",
	} {
		lines := (&toolItem{name: "EditFile", args: args, result: result, done: true}).render(100)
		if !slices.Contains(lines, resultGutter()+toolResultStyle.Render(result)) {
			t.Errorf("%s: an interrupted edit does not read as interrupted:\n%s", name, ansi.Strip(strings.Join(lines, "\n")))
		}
		if !slices.Equal(lines[2:], rejected[2:]) {
			t.Errorf("%s: an interrupted edit's diff is not dimmed as a rejected one's is:\n%s", name, strings.Join(lines, "\n"))
		}
	}
}

// A session read again has only the text of each result, which has to tell a call that never ran, or that the turn's end cut off, from one that did its work.
func TestAReplayedCallThatTheTurnsEndLeftOpenDoesNotReadAsMade(t *testing.T) {
	calls := map[string]struct{ args, made string }{
		"WriteFile":    {`{"path":"a.go","content":"one\ntwo\n"}`, "Wrote 8 bytes to a.go"},
		"EditFile":     {`{"path":"a.go","old_string":"a","new_string":"b"}`, "Edited a.go: replaced 1 occurrence(s)"},
		"NotebookEdit": {`{"notebook_path":"a.ipynb","cell_id":"one","new_source":"b"}`, "Replaced cell one in a.ipynb."},
	}
	replay := func(tool, args, result string) string {
		items := buildTranscriptItems([]HistoryItem{
			{Kind: "tool_call", ToolName: tool, ToolArgs: args, CallId: "c1"},
			{Kind: "tool_result", Text: result, CallId: "c1"},
		}, 200, "", nil)
		if len(items) != 1 {
			t.Fatalf("%s replays as %d items, want its call", tool, len(items))
		}
		return ansi.Strip(strings.Join(items[0].render(200), "\n"))
	}
	texts := map[string]func(tool string) string{
		"cut off by a daemon's stop, by older piko": func(string) string { return "Tool execution was interrupted because the piko daemon stopped." },
		"cut off by a time limit, by older piko": func(tool string) string {
			return tool + " was cut off before it finished: the turn ran out of time."
		},
	}
	for name, cause := range map[string]error{
		"the user's stop":             context.Canceled,
		"a call alongside stopped it": turnstop.ErrCallWithdrawn,
		"the daemon's stop":           turnstop.Reason("because the piko daemon stopped"),
		"the turn's time limit":       context.DeadlineExceeded,
	} {
		ctx, end := context.WithCancelCause(t.Context())
		end(cause)
		texts["not run, "+name] = func(tool string) string { return turnstop.NotRun(ctx, tool) }
		texts["unfinished, "+name] = func(tool string) string { return turnstop.Unfinished(ctx, tool) }
	}
	for name, text := range texts {
		for tool, call := range calls {
			result := text(tool)
			if shown := replay(tool, call.args, result); !strings.Contains(shown, result) || shown == replay(tool, call.args, call.made) {
				t.Errorf("%s: %s replays as\n%s\nwant it to say %q", name, tool, shown, result)
			}
			if summary := ToolSummary(tool, call.args, result, false); !strings.HasPrefix(result, strings.TrimSuffix(summary, "…")) {
				t.Errorf("%s: %s sums up as %q, want %q", name, tool, summary, result)
			}
		}
	}
}

// runWithRollup builds a transcript ending in one rollup of two calls.
func runWithRollup(t *testing.T, clicks bool) (FSModel, *toolGroupItem) {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: clicks}})
	m = sizedFS(t, m, 100, 40)
	m.mouseClicks = clicks
	m = runTools(t, m,
		[3]string{"ReadFile", `{"path":"a.go"}`, strings.Repeat("     1\tbody\n", 20)},
		[3]string{"GrepSearch", `{"pattern":"x"}`, "a.go\nb.go"},
	)
	m.rebuild()
	return m, m.cur().items[len(m.cur().items)-1].(*toolGroupItem)
}

// clickRow sends a bare click at a content row and returns the updated model.
func clickRow(t *testing.T, m FSModel, row int) FSModel {
	t.Helper()
	y := row - m.transcript.vp.YOffset()
	next, _ := m.Update(tea.MouseClickMsg{X: 3, Y: y, Button: tea.MouseLeft})
	m = next.(FSModel)
	next, _ = m.Update(tea.MouseReleaseMsg{X: 3, Y: y, Button: tea.MouseLeft})
	return next.(FSModel)
}

// A run maps each rendered row back to the member that drew it, and a header now
// spans several rows, so a click on a wrapped command line has to resolve to
// that call rather than to the run around it.
func TestFSRunResolvesClickOnWrappedHeaderRow(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 90, 40)
	m.mouseClicks = true
	m = runTools(t, m,
		[3]string{"ReadFile", `{"path":"a.go"}`, strings.Repeat("     1\tbody\n", 20)},
		[3]string{"Bash", bashArgs(t, 8), "14"},
		[3]string{"GrepSearch", `{"pattern":"handleFoo"}`, "a.go\nb.go"},
	)
	m.rebuild()
	m = clickRow(t, m, rowOf(t, m, "Searched"))

	// "step 5" can only be a wrapped continuation row of the Bash header.
	b, ref, ok := m.transcript.collapsibleAt(rowOf(t, m, "step 5"), m.cur().items, m.contentWidth())
	if !ok || ref.run {
		t.Fatalf("click on a wrapped header row resolved to ok=%v run=%v, want the call itself", ok, ref.run)
	}
	if tl, isTool := b.(*toolItem); !isTool || tl.name != "Bash" {
		t.Errorf("click resolved to %T (%v), want the Bash call", b, ref)
	}
}

// Clicking a Bash block used to reveal only its output: the command itself was
// clipped to 50 runes with nothing in the UI able to show the rest.
func TestFSClickShowsWholeCommand(t *testing.T) {
	args := bashArgs(t, 20)

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 100, 40)
	m.mouseClicks = true
	m = runTools(t, m, [3]string{"Bash", args, "14"})
	m.rebuild()
	m = clickRow(t, m, rowOf(t, m, "Ran 1 shell command"))

	joined := strings.Join(m.transcript.plainLines, "\n")
	if strings.Contains(joined, "step 20") {
		t.Fatalf("test setup: the collapsed header already showed the whole command:\n%s", joined)
	}

	m = clickRow(t, m, rowOf(t, m, "step 1"))

	if joined := strings.Join(m.transcript.plainLines, "\n"); !strings.Contains(joined, "step 20") {
		t.Errorf("clicking the block did not reveal the rest of the command:\n%s", joined)
	}
}

// rowOf finds the content row whose text contains want.
func rowOf(t *testing.T, m FSModel, want string) int {
	t.Helper()
	for i, l := range m.transcript.plainLines {
		if strings.Contains(l, want) {
			return i
		}
	}
	t.Fatalf("no transcript row contains %q:\n%s", want, strings.Join(m.transcript.plainLines, "\n"))
	return -1
}

// Clicking one rollup opens only that run: ctrl+o is the transcript-wide
// control, a click is the per-block one.
func TestClickRollupExpandsOnlyThatRun(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", mouseClicks: true}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 100, 40)
	m.mouseClicks = true
	m = runTools(t, m,
		[3]string{"ReadFile", `{"path":"a.go"}`, strings.Repeat("     1\tfirst run\n", 20)},
		[3]string{"GrepSearch", `{"pattern":"alpha"}`, "a.go\nb.go"},
	)
	m.cur().items = append(m.cur().items, &assistantItem{raw: "now the second run"})
	m = runTools(t, m,
		[3]string{"ReadFile", `{"path":"b.go"}`, strings.Repeat("     1\tsecond run\n", 20)},
		[3]string{"GrepSearch", `{"pattern":"beta"}`, "c.go\nd.go"},
	)
	m.rebuild()

	first := m.cur().items[len(m.cur().items)-3].(*toolGroupItem)
	second := m.cur().items[len(m.cur().items)-1].(*toolGroupItem)
	if !first.collapsed || !second.collapsed {
		t.Fatal("both runs should start collapsed")
	}

	m = clickRow(t, m, rowOf(t, m, "Searched for 1 pattern, read 1 file"))

	if first.collapsed {
		t.Error("clicking the rollup line did not expand its run")
	}
	if !second.collapsed {
		t.Error("clicking one rollup expanded the other run too")
	}
	if m.transcript.verbose {
		t.Error("a click must not flip transcript-wide verbose mode")
	}
	// Opening a run reveals the calls it folded, each still on its own summary
	// line; their full output is the next level down.
	body := strings.Join(m.transcript.plainLines, "\n")
	if !strings.Contains(body, `Read(a.go)`) {
		t.Errorf("expanding the run did not reveal its calls:\n%s", body)
	}
	if strings.Contains(body, "first run") {
		t.Errorf("expanding the run should not dump a call's output too:\n%s", body)
	}
}

// Gating the rollup behind the mouse-clicks setting would leave its single line
// a dead end for anyone who turned clicks off. Expanding is navigation, not an
// activation, and works without the setting.
func TestClickRollupWorksWithClicksOff(t *testing.T) {
	m, g := runWithRollup(t, false)
	if m.mouseClicks {
		t.Fatal("this test needs clicks off")
	}

	m = clickRow(t, m, rowOf(t, m, "Searched for 1 pattern, read 1 file"))
	if g.collapsed {
		t.Error("clicking the rollup did nothing with the mouse-clicks setting off")
	}
}

// Opening a run must not be undone by auto-follow. Following pins every rebuild
// to the bottom, so a click that left it on scrolled the revealed lines straight
// back out of view — the run stayed open but looked like it had snapped shut.
func TestClickRollupStopsFollowingOutput(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	// Enough history to scroll, with the run near the tail and the assistant's
	// wrap-up under it — the shape a real turn ends in.
	for range 30 {
		m.cur().items = append(m.cur().items, &noticeItem{text: "earlier conversation", style: dimStyle})
	}
	m = runTools(t, m,
		[3]string{"ReadFile", `{"path":"a.go"}`, strings.Repeat("     1\tbody\n", 20)},
		[3]string{"GrepSearch", `{"pattern":"x"}`, "a.go"},
	)
	m.cur().items = append(m.cur().items, &noticeItem{text: "assistant wraps up", style: dimStyle})
	m.transcript.follow = true
	m.rebuild()

	const sentence = "Searched for 1 pattern, read 1 file"
	screenRow := func(m FSModel) int { return rowOf(t, m, sentence) - m.transcript.vp.YOffset() }
	before := screenRow(m)
	if before < 0 || before >= m.transcript.vp.Height() {
		t.Fatalf("test needs the rollup on screen, got row %d of %d", before, m.transcript.vp.Height())
	}

	m = clickRow(t, m, rowOf(t, m, sentence))
	if m.transcript.follow {
		t.Error("opening a run left auto-follow on")
	}
	if got := screenRow(m); got != before {
		t.Errorf("the clicked line moved from screen row %d to %d", before, got)
	}

	// Later output must not drag the view off it either.
	next, _ := m.Update(agentNoticeMsg{Content: "still working", Session: rootSessionID})
	m = next.(FSModel)
	if got := screenRow(m); got != before {
		t.Errorf("later output slid the opened run from screen row %d to %d", before, got)
	}
}

// The rollup line heads the run in both states, so the same click closes it.
func TestClickRollupHeaderCollapsesAgain(t *testing.T) {
	m, g := runWithRollup(t, true)

	sentence := "Searched for 1 pattern, read 1 file"
	m = clickRow(t, m, rowOf(t, m, sentence))
	if g.collapsed {
		t.Fatal("first click should expand")
	}
	clickRow(t, m, rowOf(t, m, sentence))
	if !g.collapsed {
		t.Error("clicking the rollup header again should collapse the run")
	}
}

// Inside an expanded run, a click reveals the output of the one call under the
// cursor and leaves its siblings and the run alone.
func TestClickMemberInsideExpandedRun(t *testing.T) {
	m, g := runWithRollup(t, true)
	openRun(m, 0)
	m.rebuild()

	m = clickRow(t, m, rowOf(t, m, `Read(a.go)`))

	if g.tools[0].collapsed {
		t.Error("clicking a call's header did not open its output")
	}
	if !g.tools[1].collapsed {
		t.Error("clicking one call opened its sibling too")
	}
	if g.collapsed {
		t.Error("clicking a call collapsed the whole run")
	}
	if !strings.Contains(strings.Join(m.transcript.plainLines, "\n"), "body") {
		t.Error("the clicked call's output is still hidden")
	}
}

// ctrl+o once did nothing at all on a transcript of short tool calls, because
// it only toggled a block whose body already exceeded 12 lines. The transcript
// below is like the one that showed it — a todo list, a one-line Bash error, a
// one-line 404 — and every block is under the old threshold.
func TestCtrlOTogglesShortBlocks(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 40)
	m = runTools(t, m,
		[3]string{"TodoWrite", `{}`, "Todo List:\n#1: inspect\n#2: worktree\n#3: fix\n#4: verify\n#5: ship"},
		[3]string{"Bash", `{"command":"npm install -g x"}`, "Error: plan mode allows only non-mutating shell commands (change to global packages with npm install)"},
		[3]string{"WebFetch", `{"url":"https://github.com/x"}`, "HTTP 404: 404 Not Found"},
	)

	for _, it := range m.cur().items {
		if b, ok := it.(collapsibleBlock); ok && b.canCollapse(m.contentWidth()) {
			goto found
		}
	}
	t.Fatal("no block reports itself collapsible, so ctrl+o would have nothing to act on")
found:
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if !m.transcript.verbose {
		t.Fatal("ctrl+o did not enter verbose mode")
	}
	for _, it := range m.cur().items {
		if tl, ok := it.(*toolItem); ok && tl.collapsed {
			t.Errorf("%s still collapsed after ctrl+o", tl.name)
		}
		if g, ok := it.(*toolGroupItem); ok && g.collapsed {
			t.Error("rollup still collapsed after ctrl+o")
		}
	}
}

// The todo list is the whole value of a TodoWrite block, so it survives a
// collapse rather than folding to "Todo List:  (+5 lines)".
func TestTodoListSurvivesCollapse(t *testing.T) {
	tl := &toolItem{
		name: "TodoWrite", args: `{}`, done: true, collapsed: true,
		result: "Todo List:\n#1: inspect\n#2: worktree\n#3: fix",
	}
	body := ansi.Strip(strings.Join(tl.render(80), "\n"))
	for _, want := range []string{"#1: inspect", "#2: worktree", "#3: fix"} {
		if !strings.Contains(body, want) {
			t.Errorf("collapsed TodoWrite hid %q:\n%s", want, body)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// paintBackground must survive lipgloss's short "\x1b[m" reset; a plain search
// for "\x1b[0m" misses it and the band dies at the first colored span.
func TestPaintBackgroundSurvivesShortReset(t *testing.T) {
	const bg = "\x1b[48;5;237m"
	got := paintBackground("ab\x1b[90mcd\x1b[mef", bg, 10)

	if !strings.HasPrefix(got, bg) {
		t.Errorf("band does not open the line: %q", got)
	}
	if !strings.Contains(got, "\x1b[m"+bg) {
		t.Errorf("band not re-armed after the short reset: %q", got)
	}
	if !strings.Contains(got, "\x1b[90m") {
		t.Errorf("band flattened the line's own color: %q", got)
	}
	if w := ansi.StringWidth(got); w != 10 {
		t.Errorf("padded width = %d, want 10", w)
	}
	if !strings.HasSuffix(got, sgrReset) {
		t.Errorf("band not closed: %q", got)
	}
}

// An opened run is shaded end to end so its extent is obvious; a collapsed one
// is not.
func TestExpandedRunIsBanded(t *testing.T) {
	g := &toolGroupItem{collapsed: true, tools: []*toolItem{
		{name: "ReadFile", args: `{"path":"a.go"}`, result: "     1\tx\n", done: true, collapsed: true},
		{name: "Bash", args: `{"command":"ls"}`, result: "a.go", done: true, collapsed: true},
	}}
	const width = 40
	bg := bandSGR()

	for _, l := range g.render(width) {
		if strings.Contains(l, bg) {
			t.Errorf("collapsed run should not be banded: %q", l)
		}
	}

	g.setCollapsed(false)
	lines := g.render(width)
	if len(lines) < 4 {
		t.Fatalf("expanded run rendered %d lines", len(lines))
	}
	for i, l := range lines {
		if !strings.HasPrefix(l, bg) {
			t.Errorf("row %d not banded: %q", i, l)
		}
		if w := ansi.StringWidth(l); w != width {
			t.Errorf("row %d width = %d, want %d (band must reach the edge)", i, w, width)
		}
	}
}

// An opened run shades only what its line counts; the call still running sits
// below it, as it does under the collapsed line.
func TestOpenRunLeavesTheRunningCallBelowIt(t *testing.T) {
	g := &toolGroupItem{tools: []*toolItem{
		{name: "ReadFile", args: `{"path":"a.go"}`, result: "     1\tx\n", done: true, collapsed: true},
		{name: "Bash", args: `{"command":"sleep 30"}`, collapsed: true},
	}}
	bg := bandSGR()

	lines := g.render(40)
	gap := slices.Index(lines, "")
	if gap < 0 {
		t.Fatalf("no blank row between the run and the running call:\n%s", strings.Join(lines, "\n"))
	}
	for i, l := range lines {
		if banded := strings.HasPrefix(l, bg); banded != (i < gap) {
			t.Errorf("row %d banded = %v, want %v: %q", i, banded, i < gap, l)
		}
	}
	if got := ansi.Strip(strings.Join(lines[gap+1:], "\n")); !strings.Contains(got, "Bash(sleep 30)") {
		t.Errorf("the running call is not below the run:\n%s", got)
	}
	if got := g.memberAt(gap + 1); got != 1 {
		t.Errorf("the running call's row resolves to member %d, want 1", got)
	}
}

func rollupIn(t *testing.T, m FSModel) *toolGroupItem {
	t.Helper()
	for _, it := range m.cur().items {
		if g, ok := it.(*toolGroupItem); ok {
			return g
		}
	}
	t.Fatalf("no rollup in the transcript: %v", itemTypes(m.cur().items))
	return nil
}

// A running subagent reseeds its viewed transcript from history on every action,
// which rebuilds every block from scratch. A block the user opened must survive
// that, or it snaps shut within a fraction of a second.
func TestReseedKeepsUserExpandedBlocks(t *testing.T) {
	m, _ := childViewing(t, twoCallHistory)
	rollupIn(t, m)
	openRun(m, 0)
	m.rebuild()

	// One subagent action, then the spinner tick that applies the queued reseed.
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_action", ID: "task-1", Action: "GrepSearch"})
	m = next.(FSModel)
	if !m.reseedPending {
		t.Fatal("a subagent action on the viewed child should queue a reseed")
	}
	next, _ = m.Update(spinner.TickMsg{})
	m = next.(FSModel)

	if rollupIn(t, m).collapsed {
		t.Error("the reseed re-collapsed a rollup the user had opened")
	}
}

// A Task block the user opened stays open when its subagent finishes.
func TestSubagentEndKeepsAnOpenedTaskBlock(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 30)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "audit"})
	m = next.(FSModel)
	next, _ = m.Update(SubagentEventMsg{Type: "subagent_action", ID: "task-1", Action: "ReadFile"})
	m = next.(FSModel)

	block := m.subBlocks["task-1"]
	if block == nil {
		t.Fatal("no Task block on the root transcript")
	}
	openCall(m, 0)
	m.rebuild()

	next, _ = m.Update(SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "3 tool uses"})
	m = next.(FSModel)

	if block.collapsed {
		t.Error("finishing the subagent shut a Task block the user had opened")
	}
}

// Choices are keyed by tool-call ordinal, so a transcript that grew keeps the
// leading calls' state and new ones stay at the default.
func TestCollapseChoicesToleratesGrowth(t *testing.T) {
	var c collapseChoices
	c.set(blockRef{ordinal: 0}, false)

	items := []transcriptItem{
		&toolItem{name: "ReadFile"},
		&subagentItem{},
		&toolItem{name: "Bash"},
	}
	c.applyTo(items, true)

	if items[0].(*toolItem).collapsed {
		t.Error("the opened call was not restored")
	}
	if !items[2].(*toolItem).collapsed {
		t.Error("a call with no choice should keep the default")
	}
	c.applyTo(nil, true) // must not panic on an empty transcript
}

// A run and its first call share an ordinal but keep separate choices, so
// opening one leaves the other as it was, and a call that joins later takes the default.
func TestCollapseChoicesKeepRunsAndCallsApart(t *testing.T) {
	var c collapseChoices
	c.set(blockRef{ordinal: 0}, false)
	c.set(blockRef{ordinal: 0, run: true}, false)

	run := &toolGroupItem{tools: []*toolItem{
		{name: "ReadFile"},
		{name: "GrepSearch"},
	}}
	c.applyTo([]transcriptItem{run}, true)

	if run.collapsed {
		t.Error("the run did not take its own choice")
	}
	if run.tools[0].collapsed {
		t.Error("the opened call did not take its own choice")
	}
	if !run.tools[1].collapsed {
		t.Error("the call that joined later should keep the default")
	}
}

// childViewing builds a viewed subagent session over the given history.
func childViewing(t *testing.T, hist []HistoryItem) (FSModel, *stubAgent) {
	t.Helper()
	childAgent := &stubAgent{mode: "accept-edits", convHistory: hist}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 40)
	child := &agentSession{id: "task-1", name: "audit", agent: childAgent, fromHistory: true, taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)
	return m, childAgent
}

var oneReadHistory = []HistoryItem{
	{Kind: "user", Text: "audit", FromMain: true},
	{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"config.go"}`},
	{Kind: "tool_result", Text: "     1\tUNIQUEBODY\n     2\tmore\n"},
}

var oneGrepMore = []HistoryItem{
	{Kind: "tool_call", ToolName: "GrepSearch", ToolArgs: `{"pattern":"err"}`},
	{Kind: "tool_result", Text: "config.go"},
}

// twoCallHistory already holds a run of two groupable calls, i.e. one rollup.
var twoCallHistory = append(append([]HistoryItem{}, oneReadHistory...), oneGrepMore...)

// transcriptCalls is every call in items, whether it stands alone or sits in a run.
func transcriptCalls(items []transcriptItem) []*toolItem {
	var out []*toolItem
	for _, it := range items {
		switch v := it.(type) {
		case *toolItem:
			out = append(out, v)
		case *toolGroupItem:
			out = append(out, v.tools...)
		}
	}
	return out
}

// callNamed is the last call named name.
func callNamed(items []transcriptItem, name string) *toolItem {
	for _, tl := range slices.Backward(transcriptCalls(items)) {
		if tl.name == name {
			return tl
		}
	}
	return nil
}

// The user opens a run and the call in it, then history grows the run on a
// reseed, which rebuilds every block from scratch. Keying by tool-call ordinal
// keeps both choices; the call that arrived takes the default.
func TestReseedKeepsExpansionAsTheRunGrows(t *testing.T) {
	m, childAgent := childViewing(t, oneReadHistory)
	rollupIn(t, m)
	openRun(m, 0)
	openCall(m, 0)
	m.rebuild()
	if !strings.Contains(strings.Join(m.transcript.plainLines, "\n"), "UNIQUEBODY") {
		t.Fatal("the opened call's body should be on screen to begin with")
	}

	childAgent.convHistory = append(childAgent.convHistory, oneGrepMore...)
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_action", ID: "task-1", Action: "GrepSearch"})
	m = next.(FSModel)
	next, _ = m.Update(spinner.TickMsg{})
	m = next.(FSModel)

	g := rollupIn(t, m)
	if g.collapsed || g.tools[0].collapsed {
		t.Errorf("the reseed closed what the user opened: run collapsed=%v, call collapsed=%v", g.collapsed, g.tools[0].collapsed)
	}
	if !g.tools[1].collapsed {
		t.Error("the newly arrived call should keep the default")
	}
	if !strings.Contains(strings.Join(m.transcript.plainLines, "\n"), "UNIQUEBODY") {
		t.Error("the opened call's body left the screen when the run grew")
	}
}

// The tick is not the only reseed: switching away and back reseeds a dirty
// child too, so an expansion has to survive that path as well.
func TestReseedKeepsExpansionAcrossSwitchIn(t *testing.T) {
	m, _ := childViewing(t, twoCallHistory)
	rollupIn(t, m)
	openRun(m, 0)
	m.rebuild()

	m.cur().dirty = true
	m.switchSession(0)
	m.switchSession(1)

	if rollupIn(t, m).collapsed {
		t.Error("switching back into the child re-collapsed a rollup the user had opened")
	}
}

// History records no error flag, so a rebuilt transcript has to read failure off
// the recorded text or every replayed failure renders as a success. A
// tool_result carries no tool name either, so the predicate has to be given the
// name off the call it is pairing with — the in-band records (Bash's exit-code
// footer, WebFetch's HTTP status) are the ones that need it, and they are how a
// real failure is recorded.
func TestReseedDetectsInBandFailures(t *testing.T) {
	m, _ := childViewing(t, []HistoryItem{
		{Kind: "user", Text: "audit", FromMain: true},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"a.go"}`},
		{Kind: "tool_result", Text: "     1\tbody\n"},
		{Kind: "tool_call", ToolName: "Bash", ToolArgs: `{"command":"go test ./..."}`},
		{Kind: "tool_result", Text: "--- FAIL: TestFoo\nFAIL\tpkg\n\nExit code: 1"},
		{Kind: "tool_call", ToolName: "WebFetch", ToolArgs: `{"url":"https://x"}`},
		{Kind: "tool_result", Text: "HTTP 500: Internal Server Error"},
	})

	g := rollupIn(t, m)
	for _, i := range []int{1, 2} {
		if !g.tools[i].isError {
			t.Errorf("replayed %s failure read as a success", g.tools[i].name)
		}
	}
}

// DiffStartLine feeds the diff's line-number gutter and is not in history, so a
// rebuild has to recompute it or every replayed edit loses its gutter.
func TestReseedKeepsTheDiffGutter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.go")
	// DiffStartLine locates the hunk by finding new_string in the post-edit file.
	if err := os.WriteFile(path, []byte("package main\n\nfunc Load() error {\n\treturn err\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := `{"path":"config.go","old_string":"return nil","new_string":"return err"}`
	items := buildTranscriptItems([]HistoryItem{
		{Kind: "tool_call", ToolName: "EditFile", ToolArgs: args},
		{Kind: "tool_result", Text: "Edited config.go: replaced 1 occurrence(s)"},
	}, 80, dir, nil)

	for _, it := range items {
		if tl, ok := it.(*toolItem); ok {
			if want := serverapi.DiffStartLine(dir, "EditFile", args); tl.startLine != want || want == 0 {
				t.Errorf("startLine = %d, want the live path's %d", tl.startLine, want)
			}
			return
		}
	}
	t.Fatal("no tool block in the rebuilt transcript")
}

// Bash and WebFetch report failure in the result text with a nil error, so a
// reader of only the harness flag calls them successes and renders their output
// as a one-line summary, hiding the message that is the point.
func TestInBandFailuresAreDetected(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 40)
	m = runTools(t, m,
		[3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"},
		[3]string{"Bash", `{"command":"go test ./..."}`, "--- FAIL: TestFoo\nFAIL\tpkg\n\nExit code: 1"},
		[3]string{"WebFetch", `{"url":"https://x"}`, "HTTP 500: Internal Server Error"},
	)

	g := rollupIn(t, m)
	for _, i := range []int{1, 2} {
		if !g.tools[i].isError {
			t.Errorf("%s's in-band failure read as a success", g.tools[i].name)
		}
	}
	body := ansi.Strip(strings.Join(g.render(m.contentWidth()), "\n"))
	if !strings.Contains(body, "ran 1 shell command") || !strings.Contains(body, "fetched 1 URL") {
		t.Errorf("a failed call was left out of the rollup:\n%s", body)
	}
}

// Closing a block shows less transcript, so the tail can keep the view; only
// opening one has to stop following.
func TestClickCollapsingKeepsFollowing(t *testing.T) {
	m, g := runWithRollup(t, true)
	sentence := "Searched for 1 pattern, read 1 file"

	m = clickRow(t, m, rowOf(t, m, sentence))
	if g.collapsed {
		t.Fatal("first click should expand")
	}
	m.transcript.follow = true
	m = clickRow(t, m, rowOf(t, m, sentence))
	if !g.collapsed {
		t.Fatal("second click should collapse")
	}
	if !m.transcript.follow {
		t.Error("collapsing a run stopped the transcript following the tail")
	}
}

// ctrl+o changes the height of every block at once, so an absolute line offset
// lands on unrelated content. The item at the top of the viewport stays put.
func TestCtrlOKeepsTheScrolledPosition(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	// The runs sit above the anchor, so expanding them is what moves its row.
	m = runTools(t, m,
		[3]string{"ReadFile", `{"path":"a.go"}`, strings.Repeat("     1\tbody\n", 40)},
		[3]string{"GrepSearch", `{"pattern":"x"}`, strings.Repeat("hit.go\n", 40)},
	)
	for i := range 30 {
		text := "later conversation"
		if i == 12 {
			text = "ANCHORLINE"
		}
		m.cur().items = append(m.cur().items, &noticeItem{text: text, style: dimStyle})
	}
	m.transcript.follow = false
	m.rebuild()
	before := rowOf(t, m, "ANCHORLINE")
	m.transcript.vp.SetYOffset(before)

	m = fsKey(t, m, tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})

	if after := rowOf(t, m, "ANCHORLINE"); after == before {
		t.Fatalf("test needs ctrl+o to move the anchored line; it stayed at row %d", before)
	} else if after != m.transcript.vp.YOffset() {
		t.Errorf("ctrl+o scrolled off the anchored line: it sits at row %d, the viewport top is %d", after, m.transcript.vp.YOffset())
	}
}

// A tool kept out of rollups still caps its body when collapsed; without that a
// nested Task dumps its whole report into the transcript.
func TestNonGroupableBodyIsCappedWhenCollapsed(t *testing.T) {
	tl := &toolItem{name: "Task", args: `{}`, done: true, collapsed: true, result: strings.Repeat("report\n", 60)}

	body := ansi.Strip(strings.Join(tl.render(80), "\n"))
	if got := strings.Count(body, "report"); got > fsToolBodyLines {
		t.Errorf("collapsed Task rendered %d body lines, want at most %d:\n%s", got, fsToolBodyLines, body)
	}
	if !strings.Contains(body, "more lines") {
		t.Errorf("the capped body has no note saying so:\n%s", body)
	}

	tl.collapsed = false
	if got := strings.Count(ansi.Strip(strings.Join(tl.render(80), "\n")), "report"); got != 60 {
		t.Errorf("expanded Task rendered %d body lines, want 60", got)
	}
}

// Choices are keyed by tool-call ordinal, so /clear and /resume have to drop
// them or the next conversation's calls inherit the last one's.
func TestResetDropsCollapseChoices(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, strings.Repeat("     1\tbody\n", 40)})
	openCall(m, 0)
	m.rebuild()

	m.resetToRootSession(true)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"b.go"}`, strings.Repeat("     1\tbody\n", 40)})
	m.rebuild()

	if !rollupIn(t, m).tools[0].collapsed {
		t.Error("the new conversation's first call inherited the old one's expansion")
	}
}

// Compaction replaces the history, so the ordinals the choices are keyed by now
// point at different calls.
func TestCompactingReseedDropsStaleChoices(t *testing.T) {
	m, childAgent := childViewing(t, twoCallHistory)
	rollupIn(t, m)
	openCall(m, 0)
	m.rebuild()

	childAgent.convHistory = []HistoryItem{
		{Kind: "user", Text: "summary of the work so far", FromMain: true},
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"z.go"}`},
		{Kind: "tool_result", Text: strings.Repeat("     1\tAFTERCOMPACT\n", 40)},
	}
	next, _ := m.Update(SubagentEventMsg{Type: "subagent_action", ID: "task-1", Action: "ReadFile"})
	m = next.(FSModel)
	next, _ = m.Update(spinner.TickMsg{})
	m = next.(FSModel)

	if !rollupIn(t, m).tools[0].collapsed {
		t.Error("a choice recorded before the compaction was applied to a different call")
	}
}

// Closing a run closes what is inside it. Opening a run, opening one call in it,
// then clicking the rollup again must leave one line — not a folded rollup with
// the opened call still dumped underneath.
func TestClickRollupClosesAnOpenedMember(t *testing.T) {
	m, g := runWithRollup(t, true)
	sentence := "Searched for 1 pattern, read 1 file"

	m = clickRow(t, m, rowOf(t, m, sentence))
	if g.collapsed {
		t.Fatal("first click should open the run")
	}
	m = clickRow(t, m, rowOf(t, m, `Read(a.go)`))
	if g.tools[0].collapsed {
		t.Fatal("clicking a call inside the run should open it")
	}
	if !strings.Contains(strings.Join(m.transcript.plainLines, "\n"), "body") {
		t.Fatal("the opened call's output should be on screen to begin with")
	}

	m = clickRow(t, m, rowOf(t, m, sentence))

	if !g.collapsed {
		t.Fatal("clicking the rollup again should close the run")
	}
	if strings.Contains(strings.Join(m.transcript.plainLines, "\n"), "body") {
		t.Errorf("closing the run left the opened call on screen:\n%s", strings.Join(m.transcript.plainLines, "\n"))
	}
	if g.tools[0].collapsed {
		t.Error("the call's own choice should survive the run closing over it")
	}
}

// A thought folds to how long it ran, whatever its summary opens with.
func TestThinkingLabel(t *testing.T) {
	for _, raw := range []string{"**Verifying route counts**\n\nmore", "## Planning the inventory", "The user wants a list of routes"} {
		if got := (&thinkingItem{raw: raw, duration: 5 * time.Second}).label(); got != "Thought for 5s" {
			t.Errorf("timed label(%q) = %q", raw, got)
		}
		if got := (&thinkingItem{raw: raw}).label(); got != "Thought process" {
			t.Errorf("untimed label(%q) = %q", raw, got)
		}
	}
}

// A summary that opens with a heading streams as its newest heading alone, so its parts don't pile up; prose streams whole.
func TestStreamingThinkingRows(t *testing.T) {
	cases := []struct {
		raw  string
		want []string
	}{
		{"**Designing favicon state sync**\n\n**Tuning favicon contrast**", []string{"Tuning favicon contrast"}},
		{"**Designing favicon state sync**\n\nSync the icon with the clock.\n\n**Tuning fav", []string{"Designing favicon state sync"}},
		{"**Designing fav", nil},
		{"**Formulating** a plan", []string{"Formulating a plan"}},
		{"Check the branch first.\n\nThen run the tests.", []string{"Check the branch first.", "", "Then run the tests."}},
	}
	for _, tc := range cases {
		th := &thinkingItem{raw: tc.raw, streaming: true}
		renderThinking(th, 80)
		var got []string
		for _, row := range th.render(80) {
			got = append(got, strings.TrimSpace(ansi.Strip(row)))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("streaming %q shows %q, want %q", tc.raw, got, tc.want)
		}
	}
}

// Two thoughts with nothing drawn between them read as one line, on replay and live.
func TestAdjacentThinkingMerges(t *testing.T) {
	items := appendThinking(nil, &thinkingItem{raw: "**First**"}, 80)
	items = appendThinking(items, &thinkingItem{raw: "**Second**"}, 80)
	if len(items) != 1 {
		t.Fatalf("replay kept %d thoughts, want 1", len(items))
	}
	if th := items[0].(*thinkingItem); th.raw != "**First**\n\n**Second**" {
		t.Errorf("merged thought = %+v", th)
	}

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.cur().cancelTurn = func() {}
	started, _ := m.Update(agentStartedMsg{events: make(chan any)})
	m = started.(FSModel)
	for _, step := range []any{
		agentReasoningMsg{Content: "**First**"},
		agentToolStartMsg{Name: "TodoWrite", Args: `{"todos":[]}`},
		agentToolEndMsg{Name: "TodoWrite", Result: "ok"},
		agentReasoningMsg{Content: "**Second**"},
		agentToolStartMsg{Name: "Bash", Args: `{"command":"ls"}`},
	} {
		next, _ := m.Update(step)
		m = next.(FSModel)
	}
	var thoughts int
	for _, it := range m.cur().items {
		if _, ok := it.(*thinkingItem); ok {
			thoughts++
		}
	}
	if thoughts != 1 {
		t.Errorf("live kept %d thoughts across a hidden TodoWrite, want 1: %v", thoughts, itemTypes(m.cur().items))
	}
}

// A delivered report folds to its one line and opens to the report itself,
// on replay and live alike.
func TestSubagentReportOpens(t *testing.T) {
	items := buildTranscriptItems([]HistoryItem{
		{Kind: "notice", Text: "[Background subagent task-2 (Audit) completed]\nAll clear.\nNothing else to do.\n(pass task-2 as task_id for follow-up work in the same context)"},
	}, 80, "", nil)
	n, ok := items[0].(*taskNoticeItem)
	if !ok || n.notice.body != "All clear.\nNothing else to do." {
		t.Fatalf("replayed notice = %#v", items[0])
	}
	if body := ansi.Strip(strings.Join(n.render(80), "\n")); strings.Contains(body, "Nothing else") {
		t.Errorf("closed notice shows the report:\n%s", body)
	}
	n.setCollapsed(false)
	if body := ansi.Strip(strings.Join(n.render(80), "\n")); !strings.Contains(body, "Nothing else to do.") {
		t.Errorf("open notice hides the report:\n%s", body)
	}

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	m.applySubagentEvent(deliveredMsg("task-2", "Audit", "completed", "All clear.\nNothing else to do."))
	last := m.cur().items[len(m.cur().items)-1].(*taskNoticeItem)
	if !last.canCollapse(80) || last.notice.body == "" {
		t.Errorf("live delivery is not openable: %#v", last)
	}
}

func fakeClickClock(t *testing.T) *time.Time {
	t.Helper()
	now := time.Unix(0, 0)
	clickClock = func() time.Time { return now }
	t.Cleanup(func() { clickClock = time.Now })
	return &now
}

func clickTranscriptAt(t *testing.T, m FSModel, now *time.Time, x, row int) (FSModel, tea.Cmd) {
	t.Helper()
	y := row - m.transcript.vp.YOffset()
	next, _ := m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	next, cmd := next.(FSModel).Update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
	*now = now.Add(100 * time.Millisecond)
	return next.(FSModel), cmd
}

func TestDoubleClickSelectsAWordInAnOpenCallsOutput(t *testing.T) {
	now := fakeClickClock(t)
	m, g := runWithRollup(t, true)
	openRun(m, 0)
	m.rebuild()
	m = clickRow(t, m, rowOf(t, m, `Read(a.go)`))
	if g.tools[0].collapsed {
		t.Fatal("clicking a call's header did not open its output")
	}

	row := rowOf(t, m, "body")
	x := strings.Index(m.transcript.plainLines[row], "body") + 1
	m, _ = clickTranscriptAt(t, m, now, x, row)
	m, cmd := clickTranscriptAt(t, m, now, x, row)

	if g.tools[0].collapsed {
		t.Error("clicking the call's output closed it")
	}
	if cmd == nil || m.transcript.sel.text != "body" {
		t.Errorf("double click selected %q (copy=%v), want the word", m.transcript.sel.text, cmd != nil)
	}

	m = clickRow(t, m, rowOf(t, m, `Read(a.go)`))
	if !g.tools[0].collapsed {
		t.Error("clicking the open call's header did not close it")
	}
}

func TestDoubleClickOnALinkOpensItOnceAndSelectsIt(t *testing.T) {
	now := fakeClickClock(t)
	var opened []string
	openLink = func(_ context.Context, url string) bool {
		opened = append(opened, url)
		return true
	}
	t.Cleanup(func() { openLink = browser.Open })

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: true}})
	m = sizedFS(t, m, 80, 24)
	m.mouseClicks = true
	m.cur().items = append(m.cur().items, &noticeItem{text: "see " + ansi.SetHyperlink("https://example.com") + "example" + ansi.ResetHyperlink(), style: lipgloss.NewStyle()})
	m.rebuild()

	row := rowOf(t, m, "see example")
	m, _ = clickTranscriptAt(t, m, now, 6, row)
	m, cmd := clickTranscriptAt(t, m, now, 6, row)

	if len(opened) != 1 {
		t.Errorf("double click opened %d tabs, want 1", len(opened))
	}
	if cmd == nil || m.transcript.sel.text != "example" {
		t.Errorf("double click selected %q (copy=%v), want the link text", m.transcript.sel.text, cmd != nil)
	}
}

// A run's line shows from its first call on, so nothing appears and then steps aside; a slow call adds its command under it.
func TestRollupLineStaysFromTheFirstCall(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = runTools(t, sizedFS(t, m, 100, 24))
	s, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"sleep 5"}`})
	m = s.(FSModel)
	view := func() string {
		var rows []string
		for _, it := range m.cur().items {
			if g, ok := it.(*toolGroupItem); ok {
				rows = append(rows, ansi.Strip(strings.Join(g.render(m.contentWidth()), "\n")))
			}
		}
		return strings.Join(rows, "\n")
	}
	if held := view(); held != "● Running 1 shell command…" {
		t.Errorf("a held first call should show only the line:\n%s", held)
	}
	m = stepOut(m)
	if slow := view(); slow != "● Running 1 shell command…\n  ⎿ $ sleep 5" {
		t.Errorf("a slow first call should keep the line and add its command under it:\n%s", slow)
	}
	e, _ := m.Update(agentToolEndMsg{Name: "Bash", Result: ""})
	m = e.(FSModel)
	if done := view(); !strings.Contains(done, "Ran 1 shell command") {
		t.Errorf("the finished call did not fold into the line:\n%s", done)
	}
}

// An open run already shows every call, so a new one has its block from the start.
func TestOpenRunShowsANewCallAtOnce(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 100, 24)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"})
	g := m.cur().items[len(m.cur().items)-1].(*toolGroupItem)
	openRun(m, 0)
	s, _ := m.Update(agentToolStartMsg{Name: "GrepSearch", Args: `{"pattern":"new"}`})
	m = s.(FSModel)

	lines := g.render(m.contentWidth())
	if got := strings.TrimRight(ansi.Strip(lines[0]), " "); got != "  Searching for 1 pattern, reading 1 file…" {
		t.Errorf("rollup line = %q, want both calls counted as running", got)
	}
	if body := ansi.Strip(strings.Join(lines, "\n")); !strings.Contains(body, "Grep(new)") {
		t.Errorf("an open run held back its new call's block:\n%s", body)
	}
}

// With several calls of a run open, a decision goes under the call that asked, as a rebuilt transcript puts it: an
// approval inside the run, a denial ending the run there with the calls after it in a run of their own.
func TestDecisionsFileUnderTheCallThatAsked(t *testing.T) {
	batch := func() ([]transcriptItem, *toolItem) {
		a := &toolItem{name: "ReadFile", args: `{"path":"/data/a"}`}
		items := appendToolBlock(nil, a)
		items = appendToolBlock(items, &toolItem{name: "GrepSearch", args: `{"pattern":"b"}`})
		items = appendToolBlock(items, &toolItem{name: "GlobSearch", args: `{"pattern":"c"}`})
		return items, a
	}

	t.Run("an approval", func(t *testing.T) {
		items, a := batch()
		items = appendDecision(items, a, serverapi.ToolDecision{By: serverapi.DecisionByUser, Status: serverapi.DecisionApproved, Action: "read /data/a"}, false)
		if want := []string{"group++"}; !equalStrings(itemTypes(items), want) {
			t.Fatalf("items = %v, want %v", itemTypes(items), want)
		}
		g := items[0].(*toolGroupItem)
		if _, ok := g.members[1].(*noticeItem); !ok || len(g.tools) != 3 {
			t.Errorf("members = %v, want the approval right under the call that asked", memberTypes(g))
		}
	})

	t.Run("a denial", func(t *testing.T) {
		items, a := batch()
		items = appendDecision(items, a, serverapi.ToolDecision{By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionDenied, Action: "read /data/a"}, false)
		if want := []string{"group", "notice", "group+"}; !equalStrings(itemTypes(items), want) {
			t.Fatalf("items = %v, want %v", itemTypes(items), want)
		}
		if first, rest := items[0].(*toolGroupItem), items[2].(*toolGroupItem); len(first.tools) != 1 || first.tools[0] != a || len(rest.tools) != 2 {
			t.Errorf("runs hold %d and %d calls, want the asking call alone, then the other two", len(first.tools), len(rest.tools))
		}
	})
}

// The answer to a prompt in the window that gave it goes under the call that asked, not after the batch's last call.
func TestPromptAnswerFilesUnderTheCallThatAsked(t *testing.T) {
	for _, approved := range []bool{true, false} {
		m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
		m = sizedFS(t, m, 100, 24)
		m = runTools(t, m)
		s, _ := m.Update(agentToolStartMsg{Name: "ReadFile", Args: `{"path":"/data/a"}`, CallID: "a"})
		s, _ = s.(FSModel).Update(agentToolStartMsg{Name: "GrepSearch", Args: `{"pattern":"quick"}`, CallID: "b"})
		s, _ = s.(FSModel).Update(ConfirmRequestMsg{Tool: "ReadFile", Command: "ReadFile /data/a", Reason: "file is outside the workspace", CallID: "a", Result: make(chan ConfirmResult, 1)})
		s, _ = s.(FSModel).Update(confirmDecisionMsg{approved: approved, command: "ReadFile /data/a", callID: "a"})
		m = s.(FSModel)

		items := m.cur().items
		want := []string{"group", "notice", "group"}
		if approved {
			want = []string{"group"}
		}
		if !equalStrings(withoutPlus(itemTypes(items)), want) {
			t.Fatalf("approved=%v: items = %v, want %v", approved, itemTypes(items), want)
		}
		if g := items[0].(*toolGroupItem); g.tools[0].callID != "a" {
			t.Errorf("approved=%v: the first run starts with %q", approved, g.tools[0].callID)
		}
		if approved {
			if _, ok := items[0].(*toolGroupItem).members[1].(*noticeItem); !ok {
				t.Errorf("the approval is not under the call that asked: %v", memberTypes(items[0].(*toolGroupItem)))
			}
		}
	}
}

func memberTypes(g *toolGroupItem) []string {
	var out []string
	for _, m := range g.members {
		out = append(out, fmt.Sprintf("%T", m))
	}
	return out
}

func withoutPlus(types []string) []string {
	out := make([]string, len(types))
	for i, s := range types {
		out[i] = strings.TrimSuffix(s, "+")
	}
	return out
}

// A rebuilt transcript pairs each result with the call it names, so results that finished out of order land right.
func TestRebuiltResultsPairWithTheCallTheyName(t *testing.T) {
	items := buildTranscriptItems([]HistoryItem{
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"a.go"}`, CallId: "a"},
		{Kind: "tool_call", ToolName: "GrepSearch", ToolArgs: `{"pattern":"x"}`, CallId: "b"},
		{Kind: "tool_result", Text: "found x", CallId: "b"},
		{Kind: "tool_result", Text: "     1\tpackage a", CallId: "a"},
	}, 100, "", nil)
	g, ok := items[0].(*toolGroupItem)
	if !ok || len(g.tools) != 2 {
		t.Fatalf("items = %v", itemTypes(items))
	}
	if g.tools[0].result != "     1\tpackage a" || g.tools[1].result != "found x" {
		t.Errorf("results = %q, %q; want each under the call it names", g.tools[0].result, g.tools[1].result)
	}
}
