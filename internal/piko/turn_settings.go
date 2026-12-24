package piko

import (
	"sync"

	"github.com/parallelworks/piko/serverapi"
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
		if !holdable(rest) {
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

// takeHeldSettings takes the whole held patch, claiming its accounts before it leaves the hold.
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
// turn waiting out a usage limit or an outage has no request in flight. A subagent's model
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
	if p.Model != nil || p.ClaudeAccount != nil || p.AntigravityAccount != nil {
		ls.loadModelMetadata()
	}
}

func (ls *liveSession) waitingAtUsageLimit() bool {
	waiting, _ := ls.usageLimitWait()
	return waiting
}

// waitingToRetry reports the running turn waits out a usage limit or an outage, which applies what is held at once.
func (a *Agent) waitingToRetry() bool {
	if a.outageWaiting.Load() {
		return true
	}
	hold, ok := a.turnHold.(interface{ waitingAtUsageLimit() bool })
	return ok && hold.waitingAtUsageLimit()
}

// heldSettingTiming says when a setting held for the running turn takes effect:
// at once while that turn waits at a usage limit or out an outage, since the wait applies what is held.
func (a *Agent) heldSettingTiming() string {
	if a.waitingToRetry() {
		return " (applies now)"
	}
	return " (applies after this turn)"
}

// turnSettingNotice says when a pick made mid-turn takes effect, in the words the pickers use; a pick of what the running turn already uses waits for nothing.
func (a *Agent) turnSettingNotice(msg string, held bool, picked, running string) string {
	switch {
	case !held, picked == running:
		return msg
	case a.waitingToRetry():
		return msg + " (applies now)"
	}
	return msg + " (applies to the next turn)"
}

// settingPicks is which of a settings patch's settings it picks.
type settingPicks struct {
	claudeAccount, antigravityAccount, model, effort, allocation, subagentModel bool
}

// pickedSettings reads, before p applies, which settings p changes for the next turn; a re-pick of the same value says nothing.
func (a *Agent) pickedSettings(p serverapi.SessionSettingsPatch) settingPicks {
	changes := func(value *string, next string) bool { return value != nil && *value != next }
	return settingPicks{
		claudeAccount:      changes(p.ClaudeAccount, a.nextClaudeAccount()),
		antigravityAccount: changes(p.AntigravityAccount, a.nextAntigravityAccount()),
		model:              changes(p.Model, a.nextModel()),
		effort:             changes(p.Effort, a.nextEffort()),
		allocation:         changes(p.Allocation, a.nextAllocation()),
		subagentModel:      changes(p.SubagentModel, a.SubagentModel()),
	}
}

// launchPicks words the picks of a launch's announce patch that the session runs on.
func (a *Agent) launchPicks(p serverapi.SessionSettingsPatch) []string {
	runsOn := func(value *string, current string) bool { return value != nil && *value == current }
	return a.settingNotices(p, settingPicks{
		claudeAccount:      runsOn(p.ClaudeAccount, a.ClaudeAccount()),
		antigravityAccount: runsOn(p.AntigravityAccount, a.AntigravityAccount()),
		model:              runsOn(p.Model, a.Model()),
		allocation:         runsOn(p.Allocation, a.Allocation()),
	}, false)
}

// settingNotices words what a settings patch picked as the pickers do.
func (a *Agent) settingNotices(p serverapi.SessionSettingsPatch, picked settingPicks, held bool) []string {
	var notices []string
	if picked.claudeAccount {
		notice := "Claude Code account: " + *p.ClaudeAccount
		if *p.ClaudeAccount != a.ClaudeAccount() {
			notice += a.heldSettingTiming()
		}
		notices = append(notices, notice)
	}
	if picked.antigravityAccount {
		notices = append(notices, a.turnSettingNotice("Antigravity account: "+*p.AntigravityAccount, held, *p.AntigravityAccount, a.AntigravityAccount()))
	}
	if picked.model {
		notices = append(notices, a.turnSettingNotice("Model: "+a.modelName(*p.Model), held, *p.Model, a.Model()))
	}
	if picked.effort {
		// Said for the model the change lands on, which the same patch may have picked.
		notices = append(notices, a.turnSettingNotice("Effort: "+*p.Effort+serverapi.EffortRunsAs(*p.Effort, a.effortsFor(a.nextModel())), held, *p.Effort, a.Effort()))
	}
	if picked.allocation && *p.Allocation != "" {
		notices = append(notices, a.turnSettingNotice("Allocation: "+*p.Allocation, held, *p.Allocation, a.Allocation()))
	}
	if picked.subagentModel && *p.SubagentModel != "" {
		notices = append(notices, "Subagent model: "+a.modelName(*p.SubagentModel))
	}
	return notices
}
