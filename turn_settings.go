package code

import (
	"sync"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func takeHeldClaudeAccount(mu *sync.Mutex, held **serverapi.SessionSettingsPatch) (serverapi.SessionSettingsPatch, func()) {
	for {
		mu.Lock()
		p := *held
		if p == nil || p.ClaudeAccount == nil {
			mu.Unlock()
			return serverapi.SessionSettingsPatch{}, func() {}
		}
		mu.Unlock()
		release := claimHeld(p)
		mu.Lock()
		if *held != p {
			mu.Unlock()
			release()
			continue
		}
		account := serverapi.SessionSettingsPatch{ClaudeAccount: p.ClaudeAccount, PersistClaudeAccount: p.PersistClaudeAccount}
		rest := *p
		rest.ClaudeAccount, rest.PersistClaudeAccount = nil, false
		*held = &rest
		if rest.Model == nil && rest.Effort == nil && rest.Allocation == nil {
			*held = nil
		}
		mu.Unlock()
		return account, release
	}
}

// Existing exchanges pin their account config and restart at a tool boundary if it changes.
func (a *Agent) applyHeldClaudeAccount() {
	if a.parentRoot != nil {
		a.parentRoot.applyHeldClaudeAccount()
		return
	}
	a.claudeAccountSwitchMu.Lock()
	defer a.claudeAccountSwitchMu.Unlock()
	p, release := takeHeldClaudeAccount(&a.turnMu, &a.held)
	defer release()
	if p.ClaudeAccount != nil {
		a.applyTurnSettings(p)
	}
	if hold, ok := a.turnHold.(interface{ applyHeldClaudeAccount() }); ok {
		hold.applyHeldClaudeAccount()
	}
}

func (ls *liveSession) applyHeldClaudeAccount() {
	p, release := takeHeldClaudeAccount(&ls.mu, &ls.held)
	defer release()
	if p.ClaudeAccount == nil {
		return
	}
	ls.agent.applyTurnSettings(p)
	ls.maybeEmitState()
	ls.loadModelMetadata()
}
