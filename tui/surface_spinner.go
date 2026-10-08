package tui

import (
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
)

// spinnerSurface holds the footer while work runs off the loop; the work's result names it, and the root closes it.
type spinnerSurface struct{ fetch listFetch }

func newSpinnerSurface(label string) *spinnerSurface {
	return &spinnerSurface{fetch: newListFetch(label)}
}

func (s *spinnerSurface) start(work tea.Cmd) tea.Cmd { return s.fetch.start(work) }

func (*spinnerSurface) bindings() []key.Binding { return nil }

func (s *spinnerSurface) loading() bool { return s.fetch.loading() }

func (s *spinnerSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	if tick, ok := msg.(spinner.TickMsg); ok {
		return surfaceResult{}, s.fetch.tick(tick)
	}
	return surfaceResult{}, nil
}

func (s *spinnerSurface) view(int, int) string { return s.fetch.view() }

// mcpPromptSpinner waits on an MCP prompt render; esc or ctrl+c drops it, and its late result with it.
type mcpPromptSpinner struct{ spinnerSurface }

func newMCPPromptSpinner() *mcpPromptSpinner {
	return &mcpPromptSpinner{spinnerSurface{fetch: newListFetch("Running MCP prompt...")}}
}

func (s *mcpPromptSpinner) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	if k, ok := msg.(tea.KeyPressMsg); ok && key.Matches(k, globalKeys.escape) {
		return s.interrupt()
	}
	return s.spinnerSurface.update(msg)
}

func (*mcpPromptSpinner) interrupt() (surfaceResult, tea.Cmd) {
	return surfaceResult{close: true, intent: noticeMsg{text: "  (mcp prompt cancelled)", style: dimStyle}}, nil
}

// switchSpinner waits out /clear or a resume, which move the session's lease off the loop.
type switchSpinner struct{ spinnerSurface }

func newSwitchSpinner() *switchSpinner {
	return &switchSpinner{spinnerSurface{fetch: newListFetch("Switching session...")}}
}

func (*switchSpinner) holdsSession() {}
