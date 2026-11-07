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

// takeHeldSettings takes the whole held patch, claiming its Claude account before it leaves the hold.
func takeHeldSettings(mu *sync.Mutex, held **serverapi.SessionSettingsPatch) (*serverapi.SessionSettingsPatch, func()) {
	for {
		mu.Lock()
		p := *held
		mu.Unlock()
		if p == nil {
			return nil, func() {}
		}
		release := claimHeld(p)
		mu.Lock()
		if *held != p {
			mu.Unlock()
			release()
			continue
		}
		*held = nil
		mu.Unlock()
		return p, release
	}
}

// applyHeldAtUsageLimit applies everything held for the turn's end, since a
// turn waiting out a usage limit has no request in flight. A subagent's model
// is its own, so it takes only the Claude account it shares with its root.
func (a *Agent) applyHeldAtUsageLimit() {
	if a.parentRoot != nil {
		a.parentRoot.applyHeldClaudeAccount()
		return
	}
	a.claudeAccountSwitchMu.Lock()
	defer a.claudeAccountSwitchMu.Unlock()
	if p, release := takeHeldSettings(&a.turnMu, &a.held); p != nil {
		a.applyTurnSettings(*p)
		release()
	}
	if hold, ok := a.turnHold.(interface{ applyHeldAtUsageLimit() }); ok {
		hold.applyHeldAtUsageLimit()
	}
}

func (ls *liveSession) applyHeldAtUsageLimit() {
	p, release := takeHeldSettings(&ls.mu, &ls.held)
	if p == nil {
		return
	}
	ls.agent.applyTurnSettings(*p)
	release()
	ls.maybeEmitState()
	if p.Model != nil || p.ClaudeAccount != nil {
		ls.loadModelMetadata()
	}
}

func (ls *liveSession) waitingAtUsageLimit() bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.turnActive && ls.waitingForUsageLimit
}

// heldSettingTiming says when a setting held for the running turn takes effect:
// at once while that turn waits at a usage limit, since the wait applies what is held.
func (a *Agent) heldSettingTiming() string {
	if hold, ok := a.turnHold.(interface{ waitingAtUsageLimit() bool }); ok && hold.waitingAtUsageLimit() {
		return " (applies now)"
	}
	return " (applies after this turn)"
}
