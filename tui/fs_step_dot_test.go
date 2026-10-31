package tui

import (
	"strings"
	"testing"

	"charm.land/bubbles/v2/spinner"
)

func tickSpinner(t *testing.T, m FSModel, n int) FSModel {
	t.Helper()
	for range n {
		next, _ := m.Update(spinner.TickMsg{})
		m = next.(FSModel)
	}
	return m
}

func transcriptRow(t *testing.T, m FSModel, text string) string {
	t.Helper()
	return m.transcript.plainFull[contentRow(t, m, text)]
}

func TestRunningCallDotBlinksUntilTheCallEnds(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	next, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"go test ./..."}`})
	m = next.(FSModel)

	if got := transcriptRow(t, m, "Bash(go test"); !strings.HasPrefix(got, "● Bash(") {
		t.Fatalf("a call just started = %q, want its dot lit", got)
	}
	m = tickSpinner(t, m, dotBlinkTicks)
	if got := transcriptRow(t, m, "Bash(go test"); !strings.HasPrefix(got, "  Bash(") {
		t.Errorf("a running call's dot did not go dark: %q", got)
	}
	m = tickSpinner(t, m, dotBlinkTicks)
	if got := transcriptRow(t, m, "Bash(go test"); !strings.HasPrefix(got, "● Bash(") {
		t.Errorf("a running call's dot did not light again: %q", got)
	}

	m = tickSpinner(t, m, dotBlinkTicks)
	next, _ = m.Update(agentToolEndMsg{Name: "Bash", Result: "ok\n"})
	m = next.(FSModel)
	openRun(m, 0)
	m.rebuild()
	if got := transcriptRow(t, m, "Bash(go test"); !strings.HasPrefix(got, "● Bash(") {
		t.Errorf("a call that ended in the dark phase = %q, want its dot solid", got)
	}
}

func TestStreamingReplyDotBlinksUntilTheTurnEnds(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	next, _ := m.Update(agentStreamChunkMsg{Content: "Looking at the loader"})
	m = next.(FSModel)

	m = tickSpinner(t, m, dotBlinkTicks)
	if got := transcriptRow(t, m, "Looking at the loader"); got != "  Looking at the loader" {
		t.Errorf("a streaming reply's dot did not go dark: %q", got)
	}

	next, _ = m.Update(agentTurnDoneMsg{})
	m = next.(FSModel)
	if got := transcriptRow(t, m, "Looking at the loader"); got != "● Looking at the loader" {
		t.Errorf("a finished reply = %q, want its dot solid", got)
	}
}

func TestReduceMotionHoldsTheRunningDotLit(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	m.reduceMotion = true
	next, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"go test ./..."}`})
	m = next.(FSModel)

	m = tickSpinner(t, m, dotBlinkTicks)
	if got := transcriptRow(t, m, "Bash(go test"); !strings.HasPrefix(got, "● Bash(") {
		t.Errorf("reduce motion blinked the dot: %q", got)
	}
}
