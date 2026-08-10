package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func hooksTestStatus() HooksStatus {
	return HooksStatus{
		Available:    true,
		HasUntrusted: true,
		Events: []HookEventInfo{
			{Name: "PreToolUse", Description: "Before tool execution", MatcherField: "tool_name", Matchers: []HookMatcherInfo{
				{Matcher: "Bash", Hooks: []HookInfo{
					{Display: "audit.sh", Type: "command", Timeout: 5, Source: "~/.config/pw/code.json"},
					{Display: "https://example.com/hook", Type: "http", Source: ".agents/settings.json"},
				}},
				{Matcher: "*", Hooks: []HookInfo{
					{Display: "guard.sh", Type: "command", Source: ".agents/settings.json", Untrusted: true},
				}},
			}},
			{Name: "Stop", Description: "Right before the agent concludes its response", Matchers: []HookMatcherInfo{
				{Matcher: "*", Hooks: []HookInfo{{Display: "Are the tests green?", Type: "prompt", Source: "~/.config/pw/code.json"}}},
			}},
			{Name: "SessionEnd", Description: "When the session ends", MatcherField: "reason"},
			{Name: "TaskCreated", Description: "When a task is created", Dormant: true, DormantNote: "fires when pw code gains a task system"},
		},
		Activity: []string{"12:00:01 PreToolUse: ran 1 hook"},
	}
}

func pressHooks(t *testing.T, m FSModel, key tea.KeyPressMsg) FSModel {
	t.Helper()
	mm, _ := m.handleKey(key)
	return mm.(FSModel)
}

// /hooks opens the interactive browser instead of the plain-text handler, and
// the event list carries descriptions, counts, warnings, and activity.
func TestFSHooksBrowserOpens(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits", hookStatus: hooksTestStatus()}})
	m = sizedFS(t, m, 100, 40)

	mm, _ := m.submitMessage("/hooks")
	m = mm.(FSModel)
	if m.state != stateHooksSelect {
		t.Fatalf("expected stateHooksSelect after /hooks, got %v", m.state)
	}
	m.relayout()
	v := m.View().Content
	for _, want := range []string{
		"PreToolUse", "Before tool execution", "3 hooks", "(1 untrusted)",
		"Stop", "1 hook",
		"TaskCreated", "dormant",
		"Untrusted project hooks",
		"Recent activity", "ran 1 hook",
	} {
		if !strings.Contains(v, want) {
			t.Errorf("event list missing %q:\n%s", want, v)
		}
	}
}

// Enter walks event → matchers → hooks → detail; esc unwinds one level at a
// time and closes from the top.
func TestFSHooksBrowserDrilldown(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits", hookStatus: hooksTestStatus()}})
	m = sizedFS(t, m, 100, 40)
	mm, _ := m.submitMessage("/hooks")
	m = mm.(FSModel)

	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	esc := tea.KeyPressMsg{Code: tea.KeyEsc}

	m = pressHooks(t, m, enter) // PreToolUse → matcher list
	if m.hooksMenu.depth != 1 {
		t.Fatalf("expected depth 1 after enter, got %d", m.hooksMenu.depth)
	}
	m.relayout()
	v := m.View().Content
	if !strings.Contains(v, "Matchers") || !strings.Contains(v, "tool_name") || !strings.Contains(v, "Bash") {
		t.Fatalf("matcher list missing content:\n%s", v)
	}

	m = pressHooks(t, m, enter) // Bash → hook list
	if m.hooksMenu.depth != 2 {
		t.Fatalf("expected depth 2, got %d", m.hooksMenu.depth)
	}
	m.relayout()
	v = m.View().Content
	if !strings.Contains(v, "[command] audit.sh") || !strings.Contains(v, "[http] https://example.com/hook") {
		t.Fatalf("hook list missing hooks:\n%s", v)
	}

	m = pressHooks(t, m, enter) // audit.sh → detail
	if m.hooksMenu.depth != 3 {
		t.Fatalf("expected depth 3, got %d", m.hooksMenu.depth)
	}
	m.relayout()
	v = m.View().Content
	for _, want := range []string{"Type:", "command", "Timeout:", "5s", "Config location:", "Command:", "audit.sh"} {
		if !strings.Contains(v, want) {
			t.Errorf("hook detail missing %q:\n%s", want, v)
		}
	}

	for wantDepth := 2; wantDepth >= 0; wantDepth-- {
		m = pressHooks(t, m, esc)
		if m.hooksMenu.depth != wantDepth || m.state != stateHooksSelect {
			t.Fatalf("expected depth %d still browsing, got depth %d state %v", wantDepth, m.hooksMenu.depth, m.state)
		}
	}
	m = pressHooks(t, m, esc)
	if m.state != stateReady {
		t.Fatalf("expected stateReady after final esc, got %v", m.state)
	}
}

// A matcher-less event (Stop) skips the matcher level: enter goes straight to
// its hooks, and a second enter opens the detail.
func TestFSHooksBrowserMatcherlessEvent(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits", hookStatus: hooksTestStatus()}})
	m = sizedFS(t, m, 100, 40)
	mm, _ := m.submitMessage("/hooks")
	m = mm.(FSModel)

	down := tea.KeyPressMsg{Code: tea.KeyDown}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}

	m = pressHooks(t, m, down) // → Stop
	m = pressHooks(t, m, enter)
	m.relayout()
	v := m.View().Content
	if !strings.Contains(v, "[prompt] Are the tests green?") {
		t.Fatalf("matcher-less event should show hooks at depth 1:\n%s", v)
	}
	m = pressHooks(t, m, enter)
	m.relayout()
	v = m.View().Content
	if !strings.Contains(v, "Prompt:") || m.hooksMenu.depth != 2 {
		t.Fatalf("expected hook detail at depth 2, got depth %d:\n%s", m.hooksMenu.depth, v)
	}
}

// An unconfigured event explains how to add a hook; a dormant one shows why it
// never fires.
func TestFSHooksBrowserEmptyAndDormantEvents(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits", hookStatus: hooksTestStatus()}})
	m = sizedFS(t, m, 100, 40)
	mm, _ := m.submitMessage("/hooks")
	m = mm.(FSModel)

	down := tea.KeyPressMsg{Code: tea.KeyDown}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	esc := tea.KeyPressMsg{Code: tea.KeyEsc}

	m = pressHooks(t, m, down)
	m = pressHooks(t, m, down) // → SessionEnd (empty)
	m = pressHooks(t, m, enter)
	m.relayout()
	if v := m.View().Content; !strings.Contains(v, "No hooks configured") || !strings.Contains(v, "/hooks reload") {
		t.Fatalf("empty event view missing guidance:\n%s", v)
	}
	// Enter on the empty view is a no-op; it only unwinds.
	m = pressHooks(t, m, enter)
	if m.hooksMenu.depth != 1 {
		t.Fatalf("empty event must not drill deeper, got depth %d", m.hooksMenu.depth)
	}

	m = pressHooks(t, m, esc)
	m = pressHooks(t, m, down) // → TaskCreated (dormant, empty)
	m = pressHooks(t, m, enter)
	m.relayout()
	if v := m.View().Content; !strings.Contains(v, "Dormant: fires when pw code gains a task system") {
		t.Fatalf("dormant event view missing note:\n%s", v)
	}
}

// The untrusted marker follows a project hook through the list and detail.
func TestFSHooksBrowserUntrustedMarkers(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits", hookStatus: hooksTestStatus()}})
	m = sizedFS(t, m, 100, 40)
	mm, _ := m.submitMessage("/hooks")
	m = mm.(FSModel)

	down := tea.KeyPressMsg{Code: tea.KeyDown}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}

	m = pressHooks(t, m, enter) // PreToolUse matchers
	m = pressHooks(t, m, down)  // → "*" (untrusted guard.sh)
	m = pressHooks(t, m, enter)
	m.relayout()
	if v := m.View().Content; !strings.Contains(v, "untrusted") {
		t.Fatalf("hook list missing untrusted marker:\n%s", v)
	}
	m = pressHooks(t, m, enter)
	m.relayout()
	if v := m.View().Content; !strings.Contains(v, "not running until /hooks trust") {
		t.Fatalf("hook detail missing untrusted warning:\n%s", v)
	}
}

// Without a hook engine the browser still opens with a clear message.
func TestFSHooksBrowserUnavailable(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	mm, _ := m.submitMessage("/hooks")
	m = mm.(FSModel)
	m.relayout()
	if v := m.View().Content; !strings.Contains(v, "Hooks are not initialized") {
		t.Fatalf("unavailable view missing message:\n%s", v)
	}
}

// /hooks trust and /hooks reload keep going through the slash handler rather
// than opening the browser.
func TestFSHooksSubcommandsBypassBrowser(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits", hookStatus: hooksTestStatus()}})
	m = sizedFS(t, m, 80, 24)
	for _, cmd := range []string{"/hooks trust", "/hooks reload"} {
		mm, _ := m.submitMessage(cmd)
		m = mm.(FSModel)
		if m.state != stateHooksSelect {
			continue
		}
		t.Fatalf("%s must not open the browser", cmd)
	}
}
