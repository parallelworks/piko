package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// A closed run times its newest call once it has run long, offering ctrl+b for a command only; a new call starts the clock over.
func TestRunLineTimesItsNewestLongCall(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	next, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"go test ./..."}`, CallID: "a"})
	m = stepOut(next.(FSModel))
	if got := transcriptRow(t, m, "Running 1 shell command"); got != "● Running 1 shell command…" {
		t.Errorf("a call that just started is timed: %q", got)
	}

	m.cur().running[0].started = time.Now().Add(-3 * time.Second)
	m = tickSpinner(t, m, 1)
	if got := transcriptRow(t, m, "Running 1 shell command"); got != "● Running 1 shell command… · 3s" {
		t.Errorf("line = %q, want the long command's time after it", got)
	}
	if line := rollupIn(t, m).render(m.contentWidth())[0]; !strings.HasSuffix(line, " Running 1 shell command…"+dimStyle.Render(" · 3s")) {
		t.Errorf("the working line is not plain with only its time dim: %q", line)
	}
	if got := transcriptRow(t, m, "ctrl+b"); got != "    (ctrl+b to run in background)" {
		t.Errorf("a long command does not offer ctrl+b under it: %q", got)
	}

	s, _ := m.Update(agentToolStartMsg{Name: "GrepSearch", Args: `{"pattern":"slow"}`, CallID: "b"})
	m = s.(FSModel)
	if got := transcriptRow(t, m, "Searching for 1 pattern"); got != "● Searching for 1 pattern, running 1 shell command…" {
		t.Errorf("a new call kept the last one's time: %q", got)
	}
	e, _ := m.Update(agentToolEndMsg{Name: "Bash", CallID: "a", Result: "ok\n"})
	m = tickSpinner(t, stepOut(e.(FSModel)), 1)

	m.cur().running[0].started = time.Now().Add(-3 * time.Second)
	m = tickSpinner(t, m, 1)
	if got := transcriptRow(t, m, "Searching for 1 pattern"); got != "● Searching for 1 pattern, running 1 shell command… · 3s" {
		t.Errorf("line = %q, want the long search's time after it", got)
	}
	if body := strings.Join(m.transcript.plainFull, "\n"); strings.Contains(body, "ctrl+b") {
		t.Errorf("a search offered ctrl+b:\n%s", body)
	}
}

// The gutter says a hook rewrote the running call, as its block's header does.
func TestGutterSaysAHookRewroteTheCall(t *testing.T) {
	g := &toolGroupItem{collapsed: true}
	g.add(&toolItem{name: "Bash", args: `{"command":"trash build"}`, hookModified: true})
	if got := ansi.Strip(strings.Join(g.render(80), "\n")); got != "● Running 1 shell command…\n  ⎿ $ trash build\n    (args rewritten by hook)" {
		t.Errorf("gutter:\n%s", got)
	}
}

// The auto-reviewer's approval hangs under its call, live and resumed, rather than drawing a block of its own.
func TestReviewerApprovalHangsUnderItsCall(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "auto"}})
	m = sizedFS(t, m, 80, 24)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"})
	approved := serverapi.ToolDecision{CallId: "c1", By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionApproved, Action: "git push"}
	for _, msg := range []tea.Msg{
		agentToolStartMsg{Name: "Bash", Args: `{"command":"git push"}`, CallID: "c1"},
		agentDecisionMsg{Session: m.cur().id, Decision: approved},
	} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	m = stepOut(m)

	if want := []string{"group+"}; !equalStrings(itemTypes(m.cur().items), want) {
		t.Errorf("items = %v, want %v", itemTypes(m.cur().items), want)
	}
	g := rollupIn(t, m)
	if got := ansi.Strip(strings.Join(g.render(m.contentWidth()), "\n")); got != "● Reading 1 file, running 1 shell command…\n  ⎿ $ git push\n  ⎿ Auto-reviewer approved" {
		t.Errorf("running run:\n%s", got)
	}

	next, _ := m.Update(agentToolEndMsg{Name: "Bash", CallID: "c1", Result: "ok"})
	m = next.(FSModel)
	openRun(m, 0)
	m.rebuild()
	if n := strings.Count(strings.Join(m.transcript.plainLines, "\n"), "Auto-reviewer approved"); n != 1 {
		t.Errorf("an opened run shows the approval %d times, want once:\n%s", n, strings.Join(m.transcript.plainLines, "\n"))
	}

	replayed := buildTranscriptItems([]HistoryItem{
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"a.go"}`},
		{Kind: "tool_result", Text: "     1\tx\n"},
		{Kind: "tool_call", ToolName: "Bash", ToolArgs: `{"command":"git push"}`, Decision: &approved},
		{Kind: "tool_result", Text: "ok"},
	}, m.contentWidth(), "", nil)
	m.cur().collapse.applyTo(replayed, true)
	if got, want := replayed[0].(*toolGroupItem).render(m.contentWidth()), g.render(m.contentWidth()); len(replayed) != 1 || !slices.Equal(got, want) {
		t.Errorf("resumed (%v):\n%s\nwant:\n%s", itemTypes(replayed), ansi.Strip(strings.Join(got, "\n")), ansi.Strip(strings.Join(want, "\n")))
	}
}

// Only a plain approval hangs under its call: a denial stays in view on its own.
func TestReviewerDenialKeepsItsOwnLine(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "auto"}})
	m = sizedFS(t, m, 80, 24)
	m = runTools(t, m, [3]string{"ReadFile", `{"path":"a.go"}`, "     1\tx\n"})
	for _, msg := range []tea.Msg{
		agentToolStartMsg{Name: "Bash", Args: `{"command":"git push"}`, CallID: "c1"},
		agentDecisionMsg{Session: m.cur().id, Decision: serverapi.ToolDecision{CallId: "c1", By: serverapi.DecisionByAutoReviewer, Status: serverapi.DecisionDenied, Action: "git push"}},
	} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	if want := []string{"group+", "notice"}; !equalStrings(itemTypes(m.cur().items), want) {
		t.Errorf("items = %v, want %v", itemTypes(m.cur().items), want)
	}
}

// The pointer lifts a running command out of its dim and leaves the ctrl+b offer under it dim.
func TestHoverLiftsTheRunningCommand(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	m.mouseClicks = true
	next, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"go test ./..."}`})
	m = stepOut(next.(FSModel))
	m.cur().running[0].started = time.Now().Add(-3 * time.Second)
	m = tickSpinner(t, m, 1)
	row, hint := contentRow(t, m, "$ go test"), contentRow(t, m, "ctrl+b")
	command, offer := dimStyle.Render("$ go test ./..."), dimStyle.Render("(ctrl+b to run in background)")
	move := func(row int) {
		next, _ := m.Update(tea.MouseMotionMsg{X: 6, Y: row - m.transcript.vp.YOffset()})
		m = next.(FSModel)
	}

	if !strings.Contains(m.transcript.baseLines[row], command) {
		t.Fatalf("the running command is not dim before the pointer reaches it: %q", m.transcript.baseLines[row])
	}
	move(row)
	if strings.Contains(m.transcript.baseLines[row], command) {
		t.Errorf("the pointer did not lift the command: %q", m.transcript.baseLines[row])
	}
	if !strings.Contains(m.transcript.baseLines[hint], offer) {
		t.Errorf("the pointer lifted the ctrl+b offer too: %q", m.transcript.baseLines[hint])
	}
	move(contentRow(t, m, "audit the config loader"))
	if !strings.Contains(m.transcript.baseLines[row], command) {
		t.Errorf("the command stayed lifted after the pointer left: %q", m.transcript.baseLines[row])
	}
}

// The gutter is part of its run's line, so a click on a running command opens the run.
func TestClickRunningCommandOpensItsRun(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	next, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"go test ./..."}`})
	m = stepOut(next.(FSModel))
	g := rollupIn(t, m)

	m = clickRow(t, m, contentRow(t, m, "$ go test"))
	if g.collapsed {
		t.Error("clicking the running command did not open its run")
	}
	if body := strings.Join(m.transcript.plainLines, "\n"); !strings.Contains(body, "Bash(go test ./...)") {
		t.Errorf("the opened run does not show the running call's block:\n%s", body)
	}
}
