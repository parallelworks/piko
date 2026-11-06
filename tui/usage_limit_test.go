package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestFSUsageLimitWaitIsStaticAndResumes(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", inTok: 2300}}), 100, 24)
	ch := make(chan any, 2)
	m.cur().cancelTurn = func() {}
	next, _ := m.Update(agentStartedMsg{events: ch})
	m = next.(FSModel)
	m.cur().turnWord = "Crunching"
	panel := &fakeSurface{name: "generic panel"}
	m.host.open(panel)

	for _, waiting := range []bool{true, false} {
		content := ""
		if waiting {
			content = "Waiting for usage limit reset"
		}
		ch <- testStreamEvent{typ: serverapi.EventUsageLimitWait, content: content}
		next, cmd := m.Update(readNextAgentEvent(ch, rootSessionID)())
		m = next.(FSModel)
		if cmd == nil {
			t.Fatal("wait transition did not rearm the event pump")
		}
		if m.cur().waitingForUsageLimit != waiting {
			t.Fatalf("waiting = %v, want %v", m.cur().waitingForUsageLimit, waiting)
		}
		if m.cur().events != ch || m.cur().phase() != phaseTurn {
			t.Fatal("wait transition ended the turn")
		}
		line := ansi.Strip(m.activityView())
		if !strings.Contains(line, "ctrl+c to interrupt") {
			t.Fatalf("wait lost the interrupt hint: %q", line)
		}
		if waiting {
			if !strings.Contains(line, "⏸ Waiting for usage limit reset") || strings.Contains(line, "Crunching") || strings.Contains(line, "tokens") {
				t.Fatalf("wait still appears active: %q", line)
			}
			next, _ = m.Update(m.spinner.Tick())
			m = next.(FSModel)
			if got := ansi.Strip(m.activityView()); got != line {
				t.Fatalf("waiting activity animated: %q -> %q", line, got)
			}
		} else if !strings.Contains(line, "Crunching") {
			t.Fatalf("working indicator did not resume: %q", line)
		}
	}
	for _, msg := range panel.got {
		if _, ok := msg.(agentUsageLimitWaitMsg); ok {
			t.Fatal("model-owned usage wait reached the open surface")
		}
	}
}

func TestFSUsageLimitWaitSnapshotAndTurnLifecycle(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 100, 24)
	old := make(chan any)
	next, _ := m.Update(TurnStartedMsg{Events: old, Cancel: func() {}, WaitingForUsageLimit: true})
	m = next.(FSModel)
	line := ansi.Strip(m.activityView())
	if !strings.Contains(line, "Waiting for usage limit reset") || !strings.Contains(line, "esc to interrupt") {
		t.Fatalf("adopted turn lost its waiting state or Esc shortcut: %q", line)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(FSModel)
	if line := ansi.Strip(m.activityView()); !strings.Contains(line, "Stopping") || strings.Contains(line, "Waiting") {
		t.Fatalf("waiting label hid cancellation: %q", line)
	}
	m.cur().endTurn()
	if m.cur().waitingForUsageLimit {
		t.Fatal("ended turn retained waiting state")
	}

	fresh := make(chan any)
	next, _ = m.Update(TurnStartedMsg{Events: fresh, Cancel: func() {}})
	m = next.(FSModel)
	if m.cur().waitingForUsageLimit {
		t.Fatal("new turn inherited waiting state")
	}
	next, _ = m.Update(agentUsageLimitWaitMsg{Session: rootSessionID, Waiting: true})
	m = next.(FSModel)
	next, _ = m.Update(streamEventMsg{events: old, session: rootSessionID, msg: agentUsageLimitWaitMsg{Session: rootSessionID}})
	m = next.(FSModel)
	if !m.cur().waitingForUsageLimit {
		t.Fatal("late clear from the old stream erased the new wait")
	}
}
