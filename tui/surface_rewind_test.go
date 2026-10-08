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

func TestRewindResultRestoresComposerFocus(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "earlier prompt"}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 80, 24)
	m.textarea.Blur()

	next, _ := m.Update(rewindResultMsg{
		result: RewindResult{Prompt: "earlier prompt", Mode: RewindConversation},
	})
	m = next.(FSModel)
	if !m.textarea.Focused() {
		t.Fatal("rewind completion did not return focus to the composer")
	}
	if m.textarea.Value() != "earlier prompt" {
		t.Fatalf("composer = %q", m.textarea.Value())
	}
}

func TestCodeOnlyRewindReportsCodeRestored(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)

	next, _ := m.Update(rewindResultMsg{result: RewindResult{FilesRestored: 1, Mode: RewindCode}})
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
