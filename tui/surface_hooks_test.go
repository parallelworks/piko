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

type stubHooks struct{ status HooksStatus }

func (s stubHooks) HookStatus() HooksStatus { return s.status }

// hooksAt opens the browser at the size the root gives it in a 100x40 terminal.
func hooksAt(status HooksStatus) (*hooksSurface, func() string) {
	s := newHooksSurface(stubHooks{status})
	var h surfaceHost
	view := func() string { return s.view(100, h.budget(40)) }
	view()
	return s, view
}

func pressHooks(s *hooksSurface, code rune) surfaceResult {
	res, _ := s.update(tea.KeyPressMsg{Code: code})
	return res
}

// Enter walks event → matchers → hooks → detail; esc unwinds one level at a
// time and closes from the top.
func TestHooksSurfaceDrilldown(t *testing.T) {
	s, view := hooksAt(hooksTestStatus())

	pressHooks(s, tea.KeyEnter) // PreToolUse → matcher list
	if s.depth != 1 {
		t.Fatalf("expected depth 1 after enter, got %d", s.depth)
	}
	if v := view(); !strings.Contains(v, "Matchers") || !strings.Contains(v, "tool_name") || !strings.Contains(v, "Bash") {
		t.Fatalf("matcher list missing content:\n%s", v)
	}

	pressHooks(s, tea.KeyEnter) // Bash → hook list
	if s.depth != 2 {
		t.Fatalf("expected depth 2, got %d", s.depth)
	}
	if v := view(); !strings.Contains(v, "[command] audit.sh") || !strings.Contains(v, "[http] https://example.com/hook") {
		t.Fatalf("hook list missing hooks:\n%s", v)
	}

	pressHooks(s, tea.KeyEnter) // audit.sh → detail
	if s.depth != 3 {
		t.Fatalf("expected depth 3, got %d", s.depth)
	}
	v := view()
	for _, want := range []string{"Type:", "command", "Timeout:", "5s", "Config location:", "Command:", "audit.sh"} {
		if !strings.Contains(v, want) {
			t.Errorf("hook detail missing %q:\n%s", want, v)
		}
	}

	for wantDepth := 2; wantDepth >= 0; wantDepth-- {
		if res := pressHooks(s, tea.KeyEscape); res.close || s.depth != wantDepth {
			t.Fatalf("esc: depth %d close %v, want depth %d still open", s.depth, res.close, wantDepth)
		}
	}
	if res := pressHooks(s, tea.KeyEscape); !res.close {
		t.Fatal("esc at the event list should close the browser")
	}
}

// A matcher-less event (Stop) skips the matcher level: enter goes straight to
// its hooks, and a second enter opens the detail.
func TestHooksSurfaceMatcherlessEvent(t *testing.T) {
	s, view := hooksAt(hooksTestStatus())

	pressHooks(s, tea.KeyDown) // → Stop
	pressHooks(s, tea.KeyEnter)
	if v := view(); !strings.Contains(v, "[prompt] Are the tests green?") {
		t.Fatalf("matcher-less event should show hooks at depth 1:\n%s", v)
	}
	pressHooks(s, tea.KeyEnter)
	if v := view(); !strings.Contains(v, "Prompt:") || s.depth != 2 {
		t.Fatalf("expected hook detail at depth 2, got depth %d:\n%s", s.depth, v)
	}
}

// An unconfigured event explains how to add a hook; a dormant one shows why it
// never fires.
func TestHooksSurfaceEmptyAndDormantEvents(t *testing.T) {
	s, view := hooksAt(hooksTestStatus())

	pressHooks(s, tea.KeyDown)
	pressHooks(s, tea.KeyDown) // → SessionEnd (empty)
	pressHooks(s, tea.KeyEnter)
	if v := view(); !strings.Contains(v, "No hooks configured") || !strings.Contains(v, "/hooks reload") {
		t.Fatalf("empty event view missing guidance:\n%s", v)
	}
	// Enter on the empty view is a no-op; it only unwinds.
	pressHooks(s, tea.KeyEnter)
	if s.depth != 1 {
		t.Fatalf("empty event must not drill deeper, got depth %d", s.depth)
	}

	pressHooks(s, tea.KeyEscape)
	pressHooks(s, tea.KeyDown) // → TaskCreated (dormant, empty)
	pressHooks(s, tea.KeyEnter)
	if v := view(); !strings.Contains(v, "Dormant: fires when pw code gains a task system") {
		t.Fatalf("dormant event view missing note:\n%s", v)
	}
}

// The untrusted marker follows a project hook through the list and detail.
func TestHooksSurfaceUntrustedMarkers(t *testing.T) {
	s, view := hooksAt(hooksTestStatus())

	pressHooks(s, tea.KeyEnter) // PreToolUse matchers
	pressHooks(s, tea.KeyDown)  // → "*" (untrusted guard.sh)
	pressHooks(s, tea.KeyEnter)
	if v := view(); !strings.Contains(v, "untrusted") {
		t.Fatalf("hook list missing untrusted marker:\n%s", v)
	}
	pressHooks(s, tea.KeyEnter)
	if v := view(); !strings.Contains(v, "not running until /hooks trust") {
		t.Fatalf("hook detail missing untrusted warning:\n%s", v)
	}
}

// Without a hook engine the browser still opens with a clear message.
func TestHooksSurfaceUnavailable(t *testing.T) {
	_, view := hooksAt(HooksStatus{})
	if v := view(); !strings.Contains(v, "Hooks are not initialized") {
		t.Fatalf("unavailable view missing message:\n%s", v)
	}
}

// The event list pages itself; past it, pgup and pgdn page the transcript behind.
func TestHooksSurfacePagesTheTranscriptPastTheEventList(t *testing.T) {
	s, _ := hooksAt(hooksTestStatus())
	if res := pressHooks(s, tea.KeyPgDown); res.page != "" {
		t.Errorf("pgdown on the event list gave page intent %q, want the list to page", res.page)
	}
	s.events.cursor = 0
	pressHooks(s, tea.KeyEnter)
	if res := pressHooks(s, tea.KeyPgDown); res.page != "pgdown" {
		t.Errorf("pgdown past the event list gave page intent %q, want pgdown", res.page)
	}
}

// /hooks trust and /hooks reload keep going through the slash handler rather
// than opening the browser.
func TestFSHooksSubcommandsBypassBrowser(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", hookStatus: hooksTestStatus()}})
	m = sizedFS(t, m, 80, 24)
	for _, cmd := range []string{"/hooks trust", "/hooks reload"} {
		mm, _ := m.submitMessage(cmd)
		if owner := mm.(FSModel).host.owner(); owner != nil {
			t.Fatalf("%s opened %T", cmd, owner)
		}
	}
}
