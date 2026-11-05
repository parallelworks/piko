package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// pillFS is a window whose main session runs one background command, with a child in the agent list when withChild.
func pillFS(t *testing.T, withChild bool) (FSModel, *stubAgent) {
	t.Helper()
	stub := &stubAgent{mode: "accept-edits", shells: []serverapi.Shell{{ID: "bash-1", Command: "npm run dev", Started: shellsEpoch}}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)
	if withChild {
		child := &agentSession{id: "task-1", name: "child", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
		m.sessions = append(m.sessions, child)
		m.sessionByID["task-1"] = child
	}
	return m, stub
}

func pressKeys(t *testing.T, m FSModel, keys ...tea.KeyPressMsg) FSModel {
	t.Helper()
	for _, k := range keys {
		m = fsKey(t, m, k)
	}
	return m
}

var (
	downKey  = tea.KeyPressMsg{Code: tea.KeyDown}
	upKey    = tea.KeyPressMsg{Code: tea.KeyUp}
	enterKey = tea.KeyPressMsg{Code: tea.KeyEnter}
	escKey   = tea.KeyPressMsg{Code: tea.KeyEscape}
)

// Too narrow for the key hint on the right, the mode row drops it but keeps the count and the way to it whole.
func TestANarrowStatusLineKeepsTheShellsCount(t *testing.T) {
	m, _ := pillFS(t, false)
	m = sizedFS(t, m, 52, 24)
	if footer := footerText(m); !strings.Contains(footer, "1 shell · ↓ to manage") || strings.Contains(footer, shortcutHint) {
		t.Errorf("status line at 52 columns:\n%s", footer)
	}
}

// With no agent list, ↓ from the input lands on the count, and enter opens the panel.
func TestDownReachesTheShellsCount(t *testing.T) {
	m, _ := pillFS(t, false)
	m = pressKeys(t, m, downKey)
	if !m.switcher.onShells() || m.composer.textarea.Focused() {
		t.Fatalf("after ↓: on the count=%v composer focused=%v", m.switcher.onShells(), m.composer.textarea.Focused())
	}
	m = pressKeys(t, m, enterKey)
	requireSurface[*shellsSurface](t, m)
	if m.switcher.focused {
		t.Error("the panel opened with the caret still in the footer")
	}
}

// The count sits above the agent list, so it is ↓'s first stop: the rows come after it, and ↑ goes back up through it.
func TestTheShellsCountLeadsTheAgentList(t *testing.T) {
	m, _ := pillFS(t, true)
	m = pressKeys(t, m, downKey)
	if !m.switcher.onShells() {
		t.Fatal("↓ from the input did not reach the count first")
	}
	if footer := footerText(m); strings.Contains(footer, "❯") {
		t.Errorf("an agent row has the caret while the count does:\n%s", footer)
	}
	m = pressKeys(t, m, downKey, downKey)
	if !m.switcher.browsing() || m.switcher.cursor != 1 {
		t.Fatalf("want the caret on the child's row, got browsing=%v cursor=%d", m.switcher.browsing(), m.switcher.cursor)
	}
	m = pressKeys(t, m, upKey, upKey)
	if !m.switcher.onShells() {
		t.Fatal("↑ off the top row did not go back to the count")
	}
	m = pressKeys(t, m, enterKey)
	requireSurface[*shellsSurface](t, m)
}

func TestLeavingTheShellsCount(t *testing.T) {
	m, _ := pillFS(t, false)
	if m = pressKeys(t, m, downKey, escKey); m.switcher.focused {
		t.Error("esc stayed on the count")
	}
	if m = pressKeys(t, m, downKey, upKey); m.switcher.focused {
		t.Error("↑ with no agent list stayed on the count")
	}
	m = pressKeys(t, m, downKey, tea.KeyPressMsg{Code: 'l', Text: "l"})
	if m.switcher.focused || m.composer.textarea.Value() != "l" {
		t.Errorf("typing on the count: in list=%v input=%q, want the key in the input", m.switcher.focused, m.composer.textarea.Value())
	}
}

// The last command ending takes the count away, and the caret with it.
func TestTheShellsCountGoesWithTheLastCommand(t *testing.T) {
	for _, tc := range []struct {
		name      string
		withChild bool
	}{
		{"onto the viewed agent's row", true},
		{"back to the input with no list", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, stub := pillFS(t, tc.withChild)
			m = pressKeys(t, m, downKey)
			stub.shells = nil
			next, _ := m.Update(StateRefreshMsg{})
			m = next.(FSModel)
			switch {
			case tc.withChild && (!m.switcher.browsing() || m.switcher.cursor != 0):
				t.Errorf("after the count went: browsing=%v cursor=%d, want main's row", m.switcher.browsing(), m.switcher.cursor)
			case !tc.withChild && m.switcher.focused:
				t.Error("the caret stayed in the footer with nothing left to stop on")
			}
		})
	}
}

// screenCell finds text on screen, as someone about to click it does.
func screenCell(t *testing.T, m FSModel, text string) (x, y int) {
	t.Helper()
	for y, line := range strings.Split(ansi.Strip(m.View().Content), "\n") {
		if before, _, found := strings.Cut(line, text); found {
			return ansi.StringWidth(before), y
		}
	}
	t.Fatalf("%q is not on screen", text)
	return 0, 0
}

// With clicks on, clicking the count opens /tasks, as enter on it does; the ↓ hint beside it serves the agent list too.
func TestClickingTheShellsCount(t *testing.T) {
	for _, tc := range []struct {
		name   string
		clicks bool
		target string
		opens  bool
	}{
		{"on the count", true, "1 shell", true},
		{"on the hint beside it", true, "↓ to manage", false},
		{"beside it", true, "accept edits", false},
		{"with clicks off", false, "1 shell", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := pillFS(t, false)
			m.mouseClicks = tc.clicks
			x, y := screenCell(t, m, tc.target)
			next, _ := m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
			if _, opened := next.(FSModel).host.owner().(*shellsSurface); opened != tc.opens {
				t.Errorf("panel opened = %v, want %v", opened, tc.opens)
			}
		})
	}
}

// In `!` mode the caret in the footer still gets the mode row, so its hint shows in place of shell mode's.
func TestShellModeShowsTheFooterCaretsHint(t *testing.T) {
	m, _ := pillFS(t, true)
	m = pressKeys(t, typeFS(t, m, "!"), downKey)
	if footer := footerText(m); !strings.Contains(footer, "1 shell · enter to view tasks") || strings.Contains(footer, "shell mode") {
		t.Errorf("on the count in shell mode:\n%s", footer)
	}
	m = pressKeys(t, m, downKey)
	if footer := footerText(m); !strings.Contains(footer, "esc input") || strings.Contains(footer, "shell mode") {
		t.Errorf("on a row in shell mode:\n%s", footer)
	}
}
