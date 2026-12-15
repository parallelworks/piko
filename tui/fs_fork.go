package tui

import (
	"slices"

	tea "charm.land/bubbletea/v2"
)

type forkedMsg struct {
	from   *spinnerSurface
	prompt string
	branch bool
	res    ForkResult
	err    error
}

func (m FSModel) fork(name, prompt string) (tea.Model, tea.Cmd) {
	root := m.sessions[0]
	branch := name == "branch"
	if branch && prompt != "" {
		return m.update(noticeMsg{text: "Usage: /branch. Use /fork <prompt> to start a background session.", style: errorStyle})
	}
	if !m.hasConversation() {
		m.addNotice("Nothing to "+name+" yet. Send a message first.", dimStyle)
		m.rebuild()
		return m, nil
	}
	label := "Forking this conversation..."
	if branch {
		// A mid-turn fork cuts off at the previous reply. A branch needs the whole conversation.
		if root.working() {
			return m.update(noticeMsg{text: stillWorking(root), style: dimStyle})
		}
		label = "Copying this conversation..."
	}
	pastes := m.composer.pasteRefs(prompt)
	s := newSpinnerSurface(label)
	m.openSurface(s)
	return m, s.start(func() tea.Msg {
		msg := forkedMsg{from: s, prompt: prompt, branch: branch}
		if branch {
			msg.res, msg.err = root.agent.BranchSession()
		} else {
			msg.res, msg.err = root.agent.ForkSession(prompt, pastes)
		}
		return msg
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
