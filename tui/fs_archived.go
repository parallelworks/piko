package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

const archivedPlaceholder = "Send a message to restore this session"

// sessionRestoreResultMsg ends a restore; send means the composer's input waits on it.
type sessionRestoreResultMsg struct {
	err  error
	send bool
}

func restoreSessionCmd(agent AgentRunner, send bool) tea.Cmd {
	return func() tea.Msg { return sessionRestoreResultMsg{err: agent.RestoreSession(), send: send} }
}

// archiveOrigin calls a local change another terminal's, as this window's own archive first moves it off the session.
func archiveOrigin(remote bool) string {
	if remote {
		return "from the web"
	}
	return "from another terminal"
}

// leavesArchived: /agents, /resume and /archive move the window off an archived session without restoring it.
func (m FSModel) leavesArchived(text string) bool {
	name, _, ok := serverapi.SplitSlashInvocation(text)
	if !ok {
		return false
	}
	switch m.composer.canonicalCommand(name) {
	case "agents", "resume", "archive":
		return true
	}
	return false
}

func (m FSModel) applyArchived(msg SessionArchivedMsg) (tea.Model, tea.Cmd) {
	if m.archived || msg.Session != m.sessions[0].agent.SessionId() {
		return m, nil
	}
	m.archived = true
	m.switchSession(0)
	origin := archiveOrigin(msg.Remote)
	if msg.Agent {
		origin = "by the agent"
	}
	text := "⏹ Archived " + origin + " at " + doneAt(msg.At, time.Now())
	if m.endArchivedWork() {
		text += ", which stopped what was running"
	}
	m.addNotice(text+". Nothing runs in this session until it's restored.", warnStyle)
	m.transcript.setFollow(true)
	m.rebuild()
	return m, nil
}

// endArchivedWork ends every run the closed feed will never end, handing back what waited on them, and reports whether one ran.
func (m *FSModel) endArchivedWork() bool {
	m.dropPrompts(func(prompt) bool { return true })
	root := m.sessions[0]
	ran := false
	var texts []string
	for _, s := range m.sessions {
		ran = ran || s.working()
		s.abortCompaction()
		if s.events != nil {
			// Closed as the session records a stopped turn's calls.
			s.interruptCalls()
			s.stopped = true
		}
		m.finalizeStreamingFor(s)
		s.endTurn()
		s.endShell()
		for _, n := range s.steered {
			texts = append(texts, n.text)
			m.composer.restoreImages(n.images)
		}
		texts = append(texts, s.queued...)
		s.steered, s.queued = nil, nil
		if s != root && strings.TrimSpace(s.draft) != "" {
			texts = append(texts, s.draft)
			s.draft = ""
		}
	}
	m.markSubagentsInterrupted(true)
	m.returnToDraft(root, texts)
	return ran
}

// applyRestored hosts the session again for this window, as a restore elsewhere only unarchives it.
func (m FSModel) applyRestored(msg SessionRestoredMsg) (tea.Model, tea.Cmd) {
	// While restoring, the restore is most likely this window's own, which its result settles.
	if !m.archived || m.restoring || msg.Session != m.sessions[0].agent.SessionId() {
		return m, nil
	}
	m.archived = false
	m.addNoticeTo(m.sessions[0], "Restored "+archiveOrigin(msg.Remote)+".", dimStyle)
	m.rebuild()
	return m, restoreSessionCmd(m.sessions[0].agent, false)
}

// restoreThenSend restores the archived session ahead of what is typed, which stays in the composer until the restore lands.
func (m FSModel) restoreThenSend() (tea.Model, tea.Cmd) {
	if m.restoring {
		return m, nil
	}
	m.restoring = true
	return m, restoreSessionCmd(m.sessions[0].agent, true)
}

func (m FSModel) applyRestoreResult(msg sessionRestoreResultMsg) (tea.Model, tea.Cmd) {
	if !msg.send {
		if msg.err != nil {
			m.addNoticeTo(m.sessions[0], "Could not reopen this session: "+msg.err.Error(), errorStyle)
			m.rebuild()
		}
		return m, nil
	}
	// A resume since moved the window off the session.
	if !m.restoring {
		return m, nil
	}
	m.restoring = false
	if msg.err != nil {
		m.addNoticeTo(m.sessions[0], "Could not restore this session: "+msg.err.Error(), errorStyle)
		m.rebuild()
		return m, nil
	}
	m.archived = false
	return m.submitComposer()
}
