package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const usagePanelFixture = `Provider usage

5-hour limit
  [░░░░░░░░░░░░░░░░░░░░] 0.0% used
  Resets Oct 28, 2026 at 9:00 PM CDT

Weekly limit
  [████████████████████] 99.0% used
  Resets Oct 30, 2026 at 12:00 PM CDT

Weekly scoped limit (Fable)
  [░░░░░░░░░░░░░░░░░░░░] 0.0% used
  Resets Oct 30, 2026 at 12:00 PM CDT`

func landUsage(t *testing.T, m FSModel, cmd tea.Cmd) FSModel {
	t.Helper()
	for _, msg := range collectCmdMsgs(cmd) {
		if _, ok := msg.(usageLoadedMsg); ok {
			next, _ := m.Update(msg)
			m = next.(FSModel)
		}
	}
	return m
}

func openUsage(t *testing.T, m FSModel) (FSModel, tea.Cmd) {
	t.Helper()
	m.composer.textarea.SetValue("/usage")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	requireSurface[*usageSurface](t, m)
	return m, cmd
}

func TestFSUsagePanelPreservesTheConversation(t *testing.T) {
	for name, phase := range map[string]turnPhase{"idle": phaseIdle, "turn": phaseTurn, "shell": phaseShell} {
		t.Run(name, func(t *testing.T) {
			stub := &stubAgent{mode: "accept-edits", slashResult: usagePanelFixture, goalState: "active", goalCondition: "tests pass"}
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 30)
			switch phase {
			case phaseTurn:
				m.cur().beginTurn(func() {})
				next, _ := m.Update(agentStartedMsg{events: make(chan any)})
				m = next.(FSModel)
				next, _ = m.Update(agentStreamChunkMsg{Content: "Before the panel. ", Session: rootSessionID})
				m = next.(FSModel)
			case phaseShell:
				m.cur().beginShell("make", func() {})
			}
			before := len(m.cur().items)
			m, cmd := openUsage(t, m)
			s := requireSurface[*usageSurface](t, m)
			if !s.loading() || len(stub.slashCalls) != 0 || len(m.cur().queued) != 0 || m.cur().phase() != phase {
				t.Fatalf("loading=%v calls=%v queue=%v phase=%v", s.loading(), stub.slashCalls, m.cur().queued, m.cur().phase())
			}
			m = landUsage(t, m, cmd)
			if len(stub.slashCalls) != 1 || stub.slashCalls[0] != "usage " || len(m.cur().items) != before {
				t.Fatalf("calls=%v transcript items=%d, want %d", stub.slashCalls, len(m.cur().items), before)
			}
			if s.loading() || !strings.Contains(ansi.Strip(m.View().Content), "99.0% used") {
				t.Fatalf("usage did not land in the panel:\n%s", ansi.Strip(m.View().Content))
			}
			if phase == phaseTurn {
				next, _ := m.Update(agentStreamChunkMsg{Content: "The reply continues.", Session: rootSessionID})
				m = next.(FSModel)
				m.refreshStreaming()
			}
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
			if m.host.owner() != nil || !m.composer.textarea.Focused() || m.cur().phase() != phase || len(stub.goalCommands) != 0 {
				t.Fatalf("closing affected the session: owner=%T phase=%v goal commands=%v", m.host.owner(), m.cur().phase(), stub.goalCommands)
			}
			text := rootTranscriptText(m)
			if strings.Contains(text, "/usage") || strings.Contains(text, "Provider usage") || phase == phaseTurn && !strings.Contains(text, "Before the panel. The reply continues.") {
				t.Fatalf("unexpected transcript:\n%s", text)
			}
		})
	}
}

func TestFSUsagePanelCancelsAndIgnoresAClosedPanelsResult(t *testing.T) {
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEscape}, ctrlC} {
		t.Run(key.String(), func(t *testing.T) {
			release, started := make(chan struct{}), make(chan struct{}, 1)
			stub := &stubAgent{mode: "accept-edits", slashResult: usagePanelFixture, slashWait: release, slashStarted: started}
			m, cmd := openUsage(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24))
			old := requireSurface[*usageSurface](t, m)
			done := make(chan []tea.Msg, 1)
			go func() { done <- collectCmdMsgs(cmd) }()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("usage request did not start")
			}
			m = fsKey(t, m, key)
			if m.host.owner() != nil || m.quitting {
				t.Fatalf("closing left owner %T, quitting=%v", m.host.owner(), m.quitting)
			}
			var late usageLoadedMsg
			select {
			case msgs := <-done:
				for _, msg := range msgs {
					if usage, ok := msg.(usageLoadedMsg); ok {
						late = usage
					}
				}
			case <-time.After(5 * time.Second):
				t.Fatal("closing the panel did not cancel the usage request")
			}
			if late.from != old || !errors.Is(late.err, context.Canceled) {
				t.Fatalf("request was not canceled: %+v", late)
			}
			m, cmd = openUsage(t, m)
			fresh := requireSurface[*usageSurface](t, m)
			next, _ := m.Update(late)
			m = next.(FSModel)
			if !fresh.loading() || fresh.err != nil {
				t.Fatal("a closed panel's result replaced the new panel")
			}
			close(release)
			m = landUsage(t, m, cmd)
			if requireSurface[*usageSurface](t, m).loading() {
				t.Fatal("the fresh request did not complete")
			}
		})
	}
}

type usageTestAgent struct {
	stubAgent
	err error
}

func (a *usageTestAgent) HandleSlashCommand(ctx context.Context, name, args string) (string, error) {
	text, err := a.stubAgent.HandleSlashCommand(ctx, name, args)
	if err != nil {
		return "", err
	}
	return text, a.err
}

func TestFSUsagePanelCanRefreshAfterAnError(t *testing.T) {
	agent := &usageTestAgent{mode: "accept-edits", slashResult: usagePanelFixture, err: errors.New("Claude Code did not report subscription usage limits")}
	m, cmd := openUsage(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24))
	m = landUsage(t, m, cmd)
	if !strings.Contains(ansi.Strip(m.View().Content), "Error: Claude Code did not report") {
		t.Fatal("usage error did not stay in the panel")
	}
	agent.err = nil
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = next.(FSModel)
	if !requireSurface[*usageSurface](t, m).loading() {
		t.Fatal("Ctrl+R did not start a fresh request")
	}
	if _, duplicate := m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl}); duplicate != nil {
		t.Fatal("refresh started a duplicate request while one was pending")
	}
	m = landUsage(t, m, cmd)
	if requireSurface[*usageSurface](t, m).err != nil || len(agent.slashCalls) != 2 || len(m.cur().items) != 0 {
		t.Fatalf("error=%v calls=%v transcript items=%d", requireSurface[*usageSurface](t, m).err, agent.slashCalls, len(m.cur().items))
	}
}

func TestUsagePanelScrollsAndFitsNarrowTerminals(t *testing.T) {
	for _, width := range []int{20, 40, 80} {
		s := newUsageSurface(t.Context(), &stubAgent{slashResult: usagePanelFixture})
		for _, msg := range collectCmdMsgs(s.refresh()) {
			s.update(msg)
		}
		view := s.view(width, 13)
		for line := range strings.SplitSeq(view, "\n") {
			if lipgloss.Width(line) > width {
				t.Fatalf("line is too wide for %d columns: %q", width, line)
			}
		}
		if lipgloss.Height(view) > 13 {
			t.Fatalf("panel overflows 13 rows at width %d:\n%s", width, ansi.Strip(view))
		}
		s.update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		if s.scroll.offset == 0 {
			t.Fatal("Page Down did not scroll the panel")
		}
		s.update(tea.KeyPressMsg{Code: tea.KeyPgUp})
		s.mouse(tea.MouseWheelMsg{Button: tea.MouseWheelDown}, 4)
		if s.scroll.offset == 0 {
			t.Fatal("the mouse wheel did not scroll the panel")
		}
		for s.scroll.offset < s.scroll.limit {
			s.update(tea.KeyPressMsg{Code: tea.KeyDown})
		}
		if !strings.Contains(ansi.Strip(s.view(width, 13)), "Oct 30") {
			t.Fatal("the reset time at the bottom is unreachable")
		}
		if !strings.Contains(ansi.Strip(s.view(80, 40)), "5-hour limit") || s.scroll.offset != 0 {
			t.Fatal("expanding the terminal did not restore the complete usage view")
		}
	}
}

func TestGoldenUsagePanel(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).slashResult = usagePanelFixture
	m, cmd := openUsage(t, m)
	snapshot(t, landUsage(t, m, cmd))
}

func TestGoldenUsagePanelNarrow(t *testing.T) {
	m := sizedFS(t, goldenFS(t), 40, 24)
	m.agent.(*stubAgent).slashResult = usagePanelFixture
	m, cmd := openUsage(t, m)
	snapshot(t, landUsage(t, m, cmd))
}
