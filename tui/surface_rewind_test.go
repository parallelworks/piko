package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestRewindSurfaceSelectsRestoreMode(t *testing.T) {
	s := newRewindSurface([]RewindCheckpoint{{ID: "one", Prompt: "first prompt", HasChanges: true}})
	res, _ := s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if res.close || s.selected == nil {
		t.Fatal("first enter should open the action list")
	}
	res, _ = s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	intent, ok := res.intent.(rewindIntentMsg)
	if !res.close || !ok {
		t.Fatalf("second enter = %+v, want rewind intent", res)
	}
	if intent.checkpoint.ID != "one" || intent.mode != RewindCodeAndConversation {
		t.Fatalf("intent = %+v", intent)
	}
}

func TestRewindToACompactedTurnOffersOnlyItsCode(t *testing.T) {
	s := newRewindSurface([]RewindCheckpoint{{ID: "one", Prompt: "first prompt", HasChanges: true, Summarized: true}})
	s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if view := s.view(80, 20); !strings.Contains(view, "only its code can be restored") || strings.Contains(view, "conversation\n") {
		t.Fatalf("view = %q", view)
	}
	res, _ := s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if intent, ok := res.intent.(rewindIntentMsg); !ok || intent.mode != RewindCode {
		t.Fatalf("intent = %+v, want a code-only rewind", res.intent)
	}
}

// Input waits for the rewind to land: a turn sent meanwhile would race the conversation's truncation.
func TestFSRewindHoldsTheFooterUntilItLands(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", rewindCheckpoints: []RewindCheckpoint{{ID: "one", Prompt: "first", HasChanges: true}}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyEscape}, {Code: tea.KeyEscape}, {Code: tea.KeyEnter}, {Code: tea.KeyEnter}} {
		m = fsKey(t, m, k)
	}
	s := requireSurface[*spinnerSurface](t, m)
	if m.composer.textarea.Focused() {
		t.Fatal("the composer is focused under the rewind's spinner")
	}
	for _, k := range []tea.KeyPressMsg{{Code: 'h', Text: "h"}, {Code: 'i', Text: "i"}, {Code: tea.KeyEnter}} {
		m = fsKey(t, m, k)
	}
	if got := m.composer.textarea.Value(); got != "" || len(agent.turnPrompts) != 0 {
		t.Fatalf("input %q, turns %v; want keys held while the rewind runs", got, agent.turnPrompts)
	}

	next, _ := m.Update(rewindResultMsg{from: s, result: RewindResult{Prompt: "first", Mode: RewindCodeAndConversation}})
	m = next.(FSModel)
	if m.host.owner() != nil || !m.composer.textarea.Focused() {
		t.Fatalf("owner %T, composer focused %v; want the spinner closed and the composer back", m.host.owner(), m.composer.textarea.Focused())
	}
	if got := m.composer.textarea.Value(); got != "first" {
		t.Errorf("input = %q, want the rewound prompt", got)
	}
}

// What queued behind /rewind runs once the rewind lands.
func TestFSQueueBehindARewindRunsOnceItLands(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", rewindCheckpoints: []RewindCheckpoint{{ID: "one", Prompt: "first", HasChanges: true}}}
	m := submitFS(t, submitFS(t, workingFS(t, agent), "/rewind"), "run the tests")
	next, _ := m.Update(agentTurnDoneMsg{Session: rootSessionID, Content: "done", Iterations: 1})
	m = next.(FSModel)
	requireSurface[*rewindSurface](t, m)
	m = fsKey(t, fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}), tea.KeyPressMsg{Code: tea.KeyEnter})

	next, _ = m.Update(rewindResultMsg{from: requireSurface[*spinnerSurface](t, m), result: RewindResult{Prompt: "first", Mode: RewindConversation}})
	m = next.(FSModel)
	if q := m.cur().queued; len(q) != 0 {
		t.Fatalf("queued = %q, want it run once the rewind landed", q)
	}
	requirePhase(t, m, phaseTurn)
}

func TestCodeOnlyRewindReportsCodeRestored(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	next, _ := m.Update(rewindIntentMsg{checkpoint: RewindCheckpoint{ID: "one"}, mode: RewindCode})
	m = next.(FSModel)

	next, _ = m.Update(rewindResultMsg{from: requireSurface[*spinnerSurface](t, m), result: RewindResult{FilesRestored: 1, Mode: RewindCode}})
	m = next.(FSModel)
	view := m.View().Content
	if !strings.Contains(view, "Restored code (1 file(s))") {
		t.Fatalf("code-only notice missing:\n%s", view)
	}
	if strings.Contains(view, "Conversation restored") {
		t.Fatalf("code-only rewind claimed conversation restore:\n%s", view)
	}
}

func TestDoubleEscapeOpensRewind(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", rewindCheckpoints: []RewindCheckpoint{{ID: "one", Prompt: "first"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)

	first, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = first.(FSModel)
	if !m.rewindArmed || m.host.owner() != nil {
		t.Fatal("first escape should arm rewind")
	}
	second, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = second.(FSModel)
	if _, ok := m.host.owner().(*rewindSurface); !ok {
		t.Fatalf("second escape opened %T, want rewind surface", m.host.owner())
	}
}

// /rewind typed mid-turn waits for the turn, since it replaces the conversation the turn is writing.
func TestFSRewindWaitsForTheTurn(t *testing.T) {
	m := submitFS(t, workingFS(t, &stubAgent{mode: "accept-edits"}), "/rewind")
	if owner := m.host.owner(); owner != nil {
		t.Fatalf("owner = %T mid-turn, want /rewind queued", owner)
	}
	next, _ := m.Update(agentTurnDoneMsg{Session: rootSessionID, Content: "done", Iterations: 1})
	requireSurface[*rewindSurface](t, next.(FSModel))
}
