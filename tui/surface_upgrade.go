package tui

import (
	"context"
	"fmt"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// PwUpgrader runs /upgrade for a window: the daemon installs the platform's
// newer pw, and the window follows the install and learns whether to reopen.
type PwUpgrader interface {
	UpgradePw(ctx context.Context) (PwUpgradeResult, error)
}

// PwUpgradeResult is what /upgrade came to for the window that ran it.
type PwUpgradeResult struct {
	// Answer says what /upgrade came to when the window doesn't reopen.
	Answer string
	// Reopen names the pw the window reopens on, when the pw it runs from on disk is newer than it.
	Reopen string
}

// PwUpgradeProgressMsg is the daemon's install as the window following /upgrade sees it.
type PwUpgradeProgressMsg struct {
	Version string
	Percent int
}

type pwUpgradeDoneMsg struct {
	from   *upgradeSurface
	result PwUpgradeResult
	err    error
}

// upgradeSurface follows /upgrade's install. Leaving it stops only the following: the daemon goes on installing.
type upgradeSurface struct {
	spinnerSurface
	cancel context.CancelFunc
}

func newUpgradeSurface(cancel context.CancelFunc) *upgradeSurface {
	return &upgradeSurface{spinnerSurface{fetch: newListFetch("Looking for a newer pw...")}, cancel}
}

func (s *upgradeSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if key.Matches(msg, globalKeys.escape) {
			return s.interrupt()
		}
	case PwUpgradeProgressMsg:
		s.fetch.label = fmt.Sprintf("Installing pw %s... %d%%", msg.Version, msg.Percent)
		return surfaceResult{}, nil
	}
	return s.spinnerSurface.update(msg)
}

func (s *upgradeSurface) interrupt() (surfaceResult, tea.Cmd) {
	s.cancel()
	return surfaceResult{close: true, intent: noticeMsg{text: "pw goes on installing in the background. Type /upgrade again to reopen this window on it once it's done.", style: dimStyle}}, nil
}

// runUpgrade is /upgrade: it opens the surface that follows the install, or runs it as any command where the runner can't follow one.
func (m FSModel) runUpgrade() (tea.Model, tea.Cmd, bool) {
	upgrader, ok := m.agent.(PwUpgrader)
	if !ok {
		return m, nil, false
	}
	ctx, cancel := context.WithCancel(m.ctx)
	s := newUpgradeSurface(cancel)
	m.openSurface(s)
	return m, s.start(func() tea.Msg {
		result, err := upgrader.UpgradePw(ctx)
		return pwUpgradeDoneMsg{from: s, result: result, err: err}
	}), true
}

// landUpgrade closes the surface and either reopens the window on the new pw or shows what /upgrade answered.
func (m FSModel) landUpgrade(msg pwUpgradeDoneMsg) (tea.Model, tea.Cmd) {
	if !m.host.close(msg.from) {
		return m, nil
	}
	msg.from.cancel()
	switch {
	case msg.err != nil:
		m.addNotice("Error: "+msg.err.Error(), errorStyle)
	case msg.result.Reopen != "":
		// Leaving only detaches, so the session and anything running in it carry on into the reopened window.
		m.reopenOn = msg.result.Reopen
		m.quitting = true
		return m, tea.Quit
	case msg.result.Answer != "":
		// Not recorded: it's about this computer, and the window may have no session yet.
		m.addNotice(msg.result.Answer, dimStyle)
	}
	m.rebuild()
	model, cmd := m.drainQueue(nil)
	return model, tea.Batch(clearStrayWrites(), cmd)
}
