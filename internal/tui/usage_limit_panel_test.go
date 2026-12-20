package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestFSUsageLimitWaitAccountPanelClosesWithoutInterrupting(t *testing.T) {
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEscape}, {Code: 'c', Mod: tea.ModCtrl}} {
		t.Run(key.String(), func(t *testing.T) {
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 100, 24)
			ch := make(chan any)
			cancelled := false
			next, _ := m.Update(TurnStartedMsg{Events: ch, Cancel: func() { cancelled = true }, WaitingForUsageLimit: true})
			m = next.(FSModel)
			m.host.open(newClaudeAccountsSurface(t.Context(), nil, nil))
			if line := ansi.Strip(m.activityView()); strings.Contains(line, "to interrupt") {
				t.Fatalf("account panel offered a turn shortcut it consumes: %q", line)
			}
			next, _ = m.Update(key)
			m = next.(FSModel)
			if m.host.owner() != nil || cancelled || m.cur().events != ch || !m.cur().waitingForUsageLimit {
				t.Fatal("closing the account panel interrupted or lost the waiting turn")
			}
			if line := ansi.Strip(m.activityView()); !strings.Contains(line, "esc to interrupt") {
				t.Fatalf("closing the panel did not restore the Esc hint: %q", line)
			}
		})
	}
}
