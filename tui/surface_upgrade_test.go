package tui

import (
	"context"
	"errors"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// upgradingAgent is a runner whose /upgrade returns what the test sets.
type upgradingAgent struct {
	*stubAgent
	result PwUpgradeResult
	err    error
	ctx    context.Context
}

func (a *upgradingAgent) UpgradePw(ctx context.Context) (PwUpgradeResult, error) {
	a.ctx = ctx
	return a.result, a.err
}

func upgradeFS(t *testing.T, agent AgentRunner) FSModel {
	t.Helper()
	return sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Banner: Banner{Note: "piko"}}), 80, 24)
}

// typeUpgrade submits /upgrade and returns the window with the surface that follows it.
func typeUpgrade(t *testing.T, m FSModel) (FSModel, *upgradeSurface) {
	t.Helper()
	m.composer.textarea.SetValue("/upgrade")
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	s, ok := m.host.owner().(*upgradeSurface)
	if !ok {
		t.Fatalf("/upgrade opened %T, want the upgrade surface", m.host.owner())
	}
	return m, s
}

func lastNotice(m FSModel) *noticeItem {
	for _, item := range slices.Backward(m.cur().items) {
		if n, ok := item.(*noticeItem); ok {
			return n
		}
	}
	return nil
}

func TestUpgradeSurfaceShowsTheInstallsProgress(t *testing.T) {
	_, s := typeUpgrade(t, upgradeFS(t, &upgradingAgent{stubAgent: &stubAgent{}}))
	s.update(PwUpgradeProgressMsg{Version: "v7.64.0", Percent: 42})
	if got := s.fetch.label; got != "Installing pw v7.64.0... 42%" {
		t.Fatalf("label = %q", got)
	}
}

func TestLeavingTheUpgradeSurfaceLeavesTheInstallRunning(t *testing.T) {
	_, s := typeUpgrade(t, upgradeFS(t, &upgradingAgent{stubAgent: &stubAgent{}}))
	canceled := false
	s.cancel = func() { canceled = true }
	res, _ := s.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	notice, ok := res.intent.(noticeMsg)
	if !res.close || !canceled || !ok || notice.text != "pw goes on installing in the background. Type /upgrade again to reopen this window on it once it's done." {
		t.Fatalf("esc: close=%v canceled=%v intent=%#v", res.close, canceled, res.intent)
	}
}

func TestUpgradeReopensTheWindowOnTheNewPw(t *testing.T) {
	agent := &upgradingAgent{stubAgent: &stubAgent{}, result: PwUpgradeResult{Reopen: "v7.64.0"}}
	m, s := typeUpgrade(t, upgradeFS(t, agent))
	next, cmd := m.Update(pwUpgradeDoneMsg{from: s, result: agent.result})
	m = next.(FSModel)
	if m.ExitReopen() != "v7.64.0" || !m.quitting || cmd == nil {
		t.Fatalf("ExitReopen() = %q, quitting = %v, cmd = %v; want it to quit to reopen on v7.64.0", m.ExitReopen(), m.quitting, cmd)
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("the window didn't quit")
	}
}

func TestUpgradeShowsWhatTheDaemonAnswered(t *testing.T) {
	stub := &stubAgent{}
	agent := &upgradingAgent{stubAgent: stub, result: PwUpgradeResult{Answer: "pw v7.62.0 is the newest; there's nothing to install."}}
	m, s := typeUpgrade(t, upgradeFS(t, agent))
	next, _ := m.Update(pwUpgradeDoneMsg{from: s, result: agent.result})
	m = next.(FSModel)
	if m.host.owner() != nil || m.ExitReopen() != "" || m.quitting {
		t.Fatalf("owner = %T, reopen = %q, quitting = %v; want the surface closed and the window kept", m.host.owner(), m.ExitReopen(), m.quitting)
	}
	if n := lastNotice(m); n == nil || n.text != agent.result.Answer {
		t.Fatalf("last notice = %+v, want the daemon's answer", n)
	}
	if len(stub.recordedCommands) != 0 {
		t.Fatalf("recorded %q into the session", stub.recordedCommands)
	}
}

func TestUpgradeShowsItsError(t *testing.T) {
	agent := &upgradingAgent{stubAgent: &stubAgent{}, err: errors.New("platform serves no CLI manifest")}
	m, s := typeUpgrade(t, upgradeFS(t, agent))
	next, _ := m.Update(pwUpgradeDoneMsg{from: s, err: agent.err})
	if n := lastNotice(next.(FSModel)); n == nil || n.text != "Error: platform serves no CLI manifest" {
		t.Fatalf("last notice = %+v", n)
	}
}

// A result for a surface already left, with esc, changes nothing.
func TestALateUpgradeResultIsDropped(t *testing.T) {
	agent := &upgradingAgent{stubAgent: &stubAgent{}}
	m, s := typeUpgrade(t, upgradeFS(t, agent))
	m.host.close(s)
	next, _ := m.Update(pwUpgradeDoneMsg{from: s, result: PwUpgradeResult{Reopen: "v7.64.0"}})
	if next.(FSModel).ExitReopen() != "" {
		t.Fatal("a result after esc reopened the window")
	}
}
