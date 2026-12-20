package tui

import (
	"strings"
	"testing"
	"time"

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

// A closed run's line draws its running calls, so it blinks their dot, and rests without one once they end.
func TestRunningCallDotBlinksUntilTheCallEnds(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	next, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"go test ./..."}`})
	m = stepOut(next.(FSModel))

	if got := transcriptRow(t, m, "Running 1 shell command"); !strings.HasPrefix(got, "● Running") {
		t.Fatalf("a call just started = %q, want its run's dot lit", got)
	}
	m = tickSpinner(t, m, dotBlinkTicks)
	if got := transcriptRow(t, m, "Running 1 shell command"); !strings.HasPrefix(got, "  Running") {
		t.Errorf("a running call's dot did not go dark: %q", got)
	}
	m = tickSpinner(t, m, dotBlinkTicks)
	if got := transcriptRow(t, m, "Running 1 shell command"); !strings.HasPrefix(got, "● Running") {
		t.Errorf("a running call's dot did not light again: %q", got)
	}

	m = tickSpinner(t, m, dotBlinkTicks)
	next, _ = m.Update(agentToolEndMsg{Name: "Bash", Result: "ok\n"})
	m = next.(FSModel)
	if got := transcriptRow(t, m, "Ran 1 shell command"); got != "  Ran 1 shell command" {
		t.Errorf("a finished run's line = %q, want it without a dot", got)
	}
	openRun(m, 0)
	m.rebuild()
	if got := transcriptRow(t, m, "Bash(go test"); !strings.HasPrefix(got, "● Bash(") {
		t.Errorf("a call that ended in the dark phase = %q, want its dot solid", got)
	}
}

// A batch's calls run together, so each blinks, not just the one started last.
func TestEveryRunningCallDotBlinks(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	for _, c := range []string{"one", "two"} {
		next, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"echo ` + c + `"}`, CallID: c})
		m = next.(FSModel)
	}
	openRun(m, 0)
	m = stepOut(m)

	m = tickSpinner(t, m, dotBlinkTicks)
	for _, c := range []string{"one", "two"} {
		if got := transcriptRow(t, m, "Bash(echo "+c); !strings.HasPrefix(got, "  Bash(") {
			t.Errorf("call %s did not go dark with the batch: %q", c, got)
		}
	}
}

// The blink's repaint is what brings a call out once its hold passes, with no event of its own.
func TestHeldCallStepsOutOnTheBlink(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	next, _ := m.Update(agentToolStartMsg{Name: "Bash", Args: `{"command":"go test ./..."}`})
	m = next.(FSModel)
	if strings.Contains(strings.Join(m.transcript.plainFull, "\n"), "$ go test") {
		t.Fatal("a call just started shows under its run's line")
	}
	m.cur().running[0].arrived = time.Now().Add(-holdRunningCall)
	m = tickSpinner(t, m, dotBlinkTicks)
	if got := transcriptRow(t, m, "$ go test"); got != "  ⎿ $ go test ./..." {
		t.Errorf("a call past its hold = %q, want its command under the line", got)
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
	m = stepOut(next.(FSModel))

	m = tickSpinner(t, m, dotBlinkTicks)
	if got := transcriptRow(t, m, "Running 1 shell command"); !strings.HasPrefix(got, "● Running") {
		t.Errorf("reduce motion blinked the dot: %q", got)
	}
}
