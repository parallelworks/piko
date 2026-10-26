package tui

import (
	"slices"

	tea "charm.land/bubbletea/v2"
)

type forkedMsg struct {
	from   *spinnerSurface
	prompt string
	res    ForkResult
	err    error
}

// fork copies main's conversation into a new session while this window keeps working.
func (m FSModel) fork(prompt string) (tea.Model, tea.Cmd) {
	// The copy is taken from the saved transcripts, main's and its children's,
	// which a running turn or task is still writing.
	if i := slices.IndexFunc(m.sessions, (*agentSession).turnInFlight); i >= 0 {
		m.addNotice(stillWorking(m.sessions[i]), dimStyle)
		m.rebuild()
		return m, nil
	}
	if !m.hasConversation() {
		m.addNotice("Nothing to fork yet. Send a message first.", dimStyle)
		m.rebuild()
		return m, nil
	}
	root, pastes := m.sessions[0], m.composer.pasteRefs(prompt)
	s := newSpinnerSurface("Forking this conversation...")
	m.openSurface(s)
	return m, s.start(func() tea.Msg {
		res, err := root.agent.ForkSession(prompt, pastes)
		return forkedMsg{from: s, prompt: prompt, res: res, err: err}
	})
}

func (m FSModel) hasConversation() bool {
	return slices.ContainsFunc(m.sessions[0].items, func(it transcriptItem) bool {
		switch it.(type) {
		case *userItem, *shellEchoItem, *assistantItem:
			return true
		}
		return false
	})
}
