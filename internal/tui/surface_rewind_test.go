package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

func TestRewindSavedTimelines(t *testing.T) {
	for _, tc := range []struct {
		files bool
		mode  RewindMode
	}{
		{false, RewindConversation},
		{true, RewindCodeAndConversation},
	} {
		s := newRewindSurface([]RewindCheckpoint{
			{ID: "1", Prompt: "earlier"}, {ID: "2", Prompt: "another"},
			{ID: "saved", Timeline: true, HasChanges: tc.files, CreatedAt: time.Date(2026, 9, 12, 16, 35, 0, 0, time.Local), Prompt: "final\nrequest"},
			{ID: "empty", Timeline: true},
		})
		if view := s.view(80, 20); !strings.Contains(view, "tab to saved timelines") || !strings.Contains(view, "Saved · Sep 12 16:35 · final request") || !strings.Contains(view, "Saved · Empty conversation") {
			t.Fatalf("saved timeline labels missing: %s", view)
		}
		s.update(tea.KeyPressMsg{Code: tea.KeyTab})
		if view := s.view(80, 5); !strings.Contains(view, "final request") || !strings.Contains(view, "tab to earlier prompts") {
			t.Fatalf("tab did not jump to newest saved timeline: %s", view)
		}
		s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if got := s.actions(); len(got) != 1 || got[0].mode != tc.mode {
			t.Fatalf("timeline actions = %+v, want only %s", got, tc.mode)
		}
		res, _ := s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if intent, ok := res.intent.(rewindIntentMsg); !ok || intent.checkpoint.ID != "saved" || intent.mode != tc.mode {
			t.Fatalf("timeline intent = %+v", res.intent)
		}
	}
}

func landRewind(t *testing.T, m FSModel, cmd tea.Cmd) FSModel {
	t.Helper()
	requireSurface[*spinnerSurface](t, m)
	for _, msg := range collectCmdMsgs(cmd) {
		if result, ok := msg.(rewindResultMsg); ok {
			next, _ := m.Update(result)
			return next.(FSModel)
		}
	}
	t.Fatal("rewind never ran")
	return m
}

func TestRewindUndoUsesSavedTimelineAndKeepsDraft(t *testing.T) {
	for _, tc := range []struct {
		files int
		mode  RewindMode
	}{
		{0, RewindConversation},
		{2, RewindCodeAndConversation},
	} {
		agent := &stubAgent{mode: "accept-edits", rewindCheckpoints: []RewindCheckpoint{{ID: "one", Prompt: "first", HasChanges: true}},
			rewindResult: RewindResult{UndoID: "original", Mode: RewindCodeAndConversation, Prompt: "first", FilesRestored: tc.files}}
		m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24), "/rewind")
		m, cmd := pressFS(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeyEnter})
		m = landRewind(t, m, cmd)
		if !strings.Contains(footerText(m), "alt+u undo rewind") || m.composer.value() != "first" {
			t.Fatalf("missing undo hint or restored prompt: %s", footerText(m))
		}
		m.composer.setValue("keep this edit")
		agent.rewindResult = RewindResult{Mode: tc.mode}
		m, cmd = pressFS(t, m, tea.KeyPressMsg{Code: 'u', Mod: tea.ModAlt})
		m = landRewind(t, m, cmd)
		if agent.rewindID != "original" || agent.rewindMode != tc.mode || m.composer.value() != "keep this edit" || m.canUndoRewind() {
			t.Fatalf("undo = %q, %s, draft %q, enabled %v", agent.rewindID, agent.rewindMode, m.composer.value(), m.canUndoRewind())
		}
	}
}

func TestRewindUndoInvalidation(t *testing.T) {
	for _, event := range []tea.Msg{HistoryChangedMsg{Session: rootSessionID}, SessionClearedMsg{}, ForeignMessageMsg{Session: rootSessionID, Text: "other"}, tea.KeyPressMsg{Code: tea.KeyEnter}} {
		agent := &stubAgent{mode: "accept-edits"}
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
		next, _ := m.Update(rewindIntentMsg{checkpoint: RewindCheckpoint{ID: "one"}, mode: RewindConversation})
		m = next.(FSModel)
		next, _ = m.Update(rewindResultMsg{from: requireSurface[*spinnerSurface](t, m), result: RewindResult{Mode: RewindConversation, Prompt: "first", UndoID: "old"}})
		m = next.(FSModel)
		if !m.canUndoRewind() {
			t.Fatal("undo unavailable after rewind")
		}
		next, _ = m.Update(event)
		if next.(FSModel).rewindUndo != nil {
			t.Fatalf("undo survived %T", event)
		}
	}
}

func TestPeerRewindReplacesPinnedPlan(t *testing.T) {
	plan := HistoryItem{Kind: "tool_call", ToolName: "TodoWrite", ToolArgs: threeTodos}
	agent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{plan}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, ResumeHistory: true}), 80, 24)

	agent.convHistory = []HistoryItem{{Kind: "compaction", Text: "summary"}}
	next, _ := m.Update(HistoryChangedMsg{Session: rootSessionID})
	m = next.(FSModel)
	if len(m.cur().todos) != 3 {
		t.Fatal("compaction dropped the live plan")
	}

	m.cur().collapse.set(blockRef{ordinal: 0}, false)
	agent.convHistory = []HistoryItem{{Kind: "user", Text: "other timeline"}}
	next, _ = m.Update(HistoryChangedMsg{Session: rootSessionID, Rewind: true})
	m = next.(FSModel)
	if len(m.cur().todos) != 0 || len(m.cur().collapse.calls) != 0 {
		t.Fatal("peer rewind kept the previous timeline's plan or collapse choices")
	}

	agent.convHistory = []HistoryItem{plan}
	next, _ = m.Update(HistoryChangedMsg{Session: rootSessionID, Rewind: true})
	m = next.(FSModel)
	if len(m.cur().todos) != 3 {
		t.Fatal("switching back did not restore the plan")
	}
}

func TestRewindLegacyHistoryEchoKeepsPrompt(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", rewindResult: RewindResult{Mode: RewindConversation, Prompt: "edit this"}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
	next, cmd := m.Update(rewindIntentMsg{checkpoint: RewindCheckpoint{ID: "one"}, mode: RewindConversation})
	next, _ = next.(FSModel).Update(HistoryChangedMsg{Session: rootSessionID, UntaggedRewind: true})
	m = landRewind(t, next.(FSModel), cmd)
	if m.composer.value() != "edit this" || m.rewindUndo != nil {
		t.Fatalf("legacy rewind: draft %q, undo %+v", m.composer.value(), m.rewindUndo)
	}
}

func TestRewindResultArrivingAfterPeerChangeDoesNotRearmUndo(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", rewindResult: RewindResult{Mode: RewindConversation, Prompt: "old", UndoID: "stale"}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
	m.composer.setValue("my draft")
	m.cur().items = append(m.cur().items, &userItem{text: "discarded prompt"})
	m.cur().todos = firstTodos(threeTodos)
	next, cmd := m.Update(rewindIntentMsg{checkpoint: RewindCheckpoint{ID: "one"}, mode: RewindConversation})
	next, _ = next.(FSModel).Update(ForeignMessageMsg{Session: rootSessionID, Text: "peer's new prompt"})
	next, _ = next.(FSModel).Update(TurnStartedMsg{Session: rootSessionID, Events: make(chan any)})
	m = landRewind(t, next.(FSModel), cmd)
	if m.host.owner() != nil || m.rewindUndo != nil || m.composer.value() != "my draft" || !transcriptHas(m.cur().items, "peer's new prompt") {
		t.Fatalf("stale rewind displaced a peer's turn or the draft, or rearmed Undo: %s", m.View().Content)
	}
	agent.convHistory = []HistoryItem{{Kind: "user", Text: "peer's new prompt"}, {Kind: "assistant", Text: "new answer"}}
	next, _ = m.Update(agentTurnDoneMsg{Session: rootSessionID, Content: "new answer", Iterations: 1})
	m = next.(FSModel)
	if len(m.cur().todos) != 0 {
		t.Fatal("deferred rewind kept the discarded plan")
	}
	if transcriptHas(m.cur().items, "discarded prompt") || !transcriptHas(m.cur().items, "peer's new prompt") {
		t.Fatalf("wrong history after peer turn: %s", m.View().Content)
	}
}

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
