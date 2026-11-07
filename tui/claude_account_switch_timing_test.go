package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// heldAccountModel runs a turn on an agent that holds account switches for the turn's end, waiting out a usage limit when waiting is set.
func heldAccountModel(t *testing.T, waiting bool) (FSModel, *accountTestAgent) {
	t.Helper()
	agent := accountFixture()
	agent.held = true
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Banner: "pw code"}), 100, 24)
	m.claudeUsageCache().now = claudeUsageTestNow
	m = beginTurn(t, m, "refactor the parser")
	if waiting {
		next, _ := m.Update(agentUsageLimitWaitMsg{Session: rootSessionID, Waiting: true})
		m = next.(FSModel)
	}
	return m, agent
}

// A switch the running turn holds says when it applies: at once while the turn waits out a usage limit.
func TestClaudeCodeUseMidTurnSaysWhenItApplies(t *testing.T) {
	for name, tc := range map[string]struct {
		waiting bool
		want    string
	}{
		"mid-turn":         {false, "Claude Code account: work (applies after this turn)"},
		"at a usage limit": {true, "Claude Code account: work (applies now)"},
	} {
		t.Run(name, func(t *testing.T) {
			m, agent := heldAccountModel(t, tc.waiting)
			m.composer.textarea.SetValue("/claude-code use work")
			next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			m = landAccountCommands(t, next.(FSModel), cmd)
			if len(agent.selections) != 1 || agent.account != "default" {
				t.Fatalf("selections = %v, account = %q; want one held switch", agent.selections, agent.account)
			}
			if !strings.Contains(ansi.Strip(m.View().Content), tc.want) {
				t.Fatalf("no %q notice:\n%s", tc.want, ansi.Strip(m.View().Content))
			}
		})
	}
}

// The panel, left open after signing in, says the same.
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
