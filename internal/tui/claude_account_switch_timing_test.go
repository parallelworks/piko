package tui

import "testing"

// heldAccountModel runs a turn on an agent that holds account switches for the turn's end, waiting out a usage limit when waiting is set.
func heldAccountModel(t *testing.T, waiting bool) (FSModel, *accountTestAgent) {
	t.Helper()
	agent := accountFixture()
	agent.held = true
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Banner: Banner{Note: "piko"}}), 100, 24)
	m.claudeUsageCache().now = claudeUsageTestNow
	m = beginTurn(t, m, "refactor the parser")
	if waiting {
		next, _ := m.Update(agentUsageLimitWaitMsg{Session: rootSessionID, Waiting: true})
		m = next.(FSModel)
	}
	return m, agent
}

// The panel, left open after signing in, says when the switch applies: at once while the turn waits out a usage limit.
func TestClaudeAccountPanelSignInMidTurnSaysWhenItApplies(t *testing.T) {
	for name, tc := range map[string]struct {
		waiting bool
		note    string
	}{
		"mid-turn":         {false, "Will use work after the current turn"},
		"at a usage limit": {true, "Using work"},
	} {
		t.Run(name, func(t *testing.T) {
			m, agent := heldAccountModel(t, tc.waiting)
			panel := newClaudeAccountsSurface(t.Context(), agent, m.claudeUsageCache())
			m.host.open(panel)
			tab := panel.tabs[0].(*claudeAccountsTab)
			next, cmd := m.Update(claudeLoginDoneMsg{from: tab, name: "work"})
			m = landAccountCommands(t, next.(FSModel), cmd)
			if m.host.owner() != panel || tab.note != tc.note {
				t.Fatalf("panel open = %v, note = %q; want the panel open saying %q", m.host.owner() == panel, tab.note, tc.note)
			}
		})
	}
}
