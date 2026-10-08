package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// Keys wait for the work's result: only it closes the spinner, which names the work until then.
func TestSpinnerSurfaceWaitsForItsResult(t *testing.T) {
	s := newSpinnerSurface("Updating skills...")
	s.start(nil)
	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: tea.KeyEscape}, {Code: 'q', Text: "q"}} {
		if res, cmd := s.update(k); res != (surfaceResult{}) || cmd != nil {
			t.Errorf("%s: result %+v, want the key dropped", k, res)
		}
	}
	if !s.loading() {
		t.Error("the spinner is not loading")
	}
	if got := s.view(80, 10); !strings.HasSuffix(got, " Updating skills...") {
		t.Errorf("view = %q, want the spinner line", got)
	}
}

// One ctrl+c during a load arms exit: quitting mid-switch would orphan the half-claimed session lease.
func TestCtrlCDuringALoadArmsExit(t *testing.T) {
	for _, command := range []string{"/skills reload", "/clear"} {
		m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24), command)
		m = fsKey(t, m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		if m.quitting {
			t.Fatalf("%s: one ctrl+c quit", command)
		}
		if row := statusRow(m); !strings.HasPrefix(row, exitArmedHint) {
			t.Errorf("%s: status line = %q, want %q", command, row, exitArmedHint)
		}
		if m.host.owner() == nil {
			t.Errorf("%s: ctrl+c closed the load's spinner", command)
		}
	}
}

// The switch moves the root to another conversation off the loop; a reseed meanwhile would draw the one it leaves.
func TestHistoryChangedWaitsOutASessionSwitch(t *testing.T) {
	rootAgent := &stubAgent{mode: "accept-edits"}
	m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: rootAgent}), 80, 24), "/clear")
	requireSurface[*switchSpinner](t, m)

	rootAgent.convHistory = []HistoryItem{{Kind: "user", Text: "the conversation being left"}}
	next, _ := m.Update(HistoryChangedMsg{Session: RootSessionID})
	m = next.(FSModel)
	if got := itemTexts(m, m.sessions[0]); strings.Contains(got, "the conversation being left") {
		t.Errorf("history reseeded under the session switch:\n%s", got)
	}
}

// esc and ctrl+c both drop an MCP prompt render, and the render's late result with it.
func TestCancelledMCPPromptDropsItsLateResult(t *testing.T) {
	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyEscape}, {Code: 'c', Mod: tea.ModCtrl}} {
		m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24), "/mcp__github__pr_review 456")
		spinner := requireSurface[*mcpPromptSpinner](t, m)

		m = fsKey(t, m, k)
		if m.host.owner() != nil {
			t.Fatalf("%s: the spinner is still open", k)
		}
		if !transcriptHas(m.cur().items, "(mcp prompt cancelled)") {
			t.Errorf("%s: no cancel notice", k)
		}
		requireIdle(t, m)

		next, _ := m.Update(mcpPromptResultMsg{from: spinner, echo: "/mcp__github__pr_review 456", prompt: "Review PR 456"})
		m = next.(FSModel)
		requirePhase(t, m, phaseIdle)
		if transcriptHas(m.cur().items, "/mcp__github__pr_review 456") {
			t.Errorf("%s: the cancelled render's late result started a turn", k)
		}
	}
}

// A failed render hands input back, so what queued behind the prompt runs now rather than after some later turn.
func TestFailedMCPPromptRunsWhatQueuedBehindIt(t *testing.T) {
	m := beginTurn(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", slashResult: "Model set to o:p/next"}}), 80, 24), "review the parser")
	m = submitFS(t, m, "/mcp__github__pr_review 456")
	m = submitFS(t, m, "/model o:p/next")
	next, _ := m.Update(agentTurnDoneMsg{Session: rootSessionID, Content: "done", Iterations: 1})
	m = next.(FSModel)

	next, _ = m.Update(mcpPromptResultMsg{from: requireSurface[*mcpPromptSpinner](t, m), err: errors.New("boom")})
	m = next.(FSModel)
	if !transcriptHas(m.cur().items, "Model set to o:p/next") {
		t.Error("the command queued behind the prompt did not run")
	}
	if !transcriptHas(m.cur().items, "Error: boom") {
		t.Error("the render's error was not shown")
	}
}

// A surface's spinner ticks reach it through the host; the root's animations step on its own spinner's only.
func TestSpinnerSurfaceTicksLeaveTheRootsAnimations(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	compacting := &compactItem{start: time.Now()}
	m.cur().compaction = compacting
	s := newSpinnerSurface("Updating skills...")
	s.start(nil)
	m.openSurface(s)

	next, _ := m.Update(s.fetch.spinner.Tick())
	m = next.(FSModel)
	if compacting.phase != 0 {
		t.Fatalf("the surface's tick stepped the root's animation to phase %d", compacting.phase)
	}
	next, _ = m.Update(m.spinner.Tick())
	m = next.(FSModel)
	if compacting.phase != 1 {
		t.Errorf("the root's own tick left the animation at phase %d, want 1", compacting.phase)
	}
}
