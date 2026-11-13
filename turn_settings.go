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

// waitingAtUsageLimit reports the running turn waits out a usage limit, which applies what is held at once.
func (a *Agent) waitingAtUsageLimit() bool {
	hold, ok := a.turnHold.(interface{ waitingAtUsageLimit() bool })
	return ok && hold.waitingAtUsageLimit()
}

// heldSettingTiming says when a setting held for the running turn takes effect:
// at once while that turn waits at a usage limit, since the wait applies what is held.
func (a *Agent) heldSettingTiming() string {
	if a.waitingAtUsageLimit() {
		return " (applies now)"
	}
	return " (applies after this turn)"
}

// turnSettingNotice says when a change made mid-turn takes effect, in the words the pickers use.
func (a *Agent) turnSettingNotice(msg string, held bool) string {
	switch {
	case !held:
		return msg
	case a.waitingAtUsageLimit():
		return msg + " (applies now)"
	}
	return msg + " (applies to the next turn)"
}

// settingPicks is which of a settings patch's settings it picks.
type settingPicks struct{ claudeAccount, model, effort, allocation, subagentModel bool }

// pickedSettings reads, before p applies, what p picks: a setting it changes, or one it names alone without saving it, as a picker re-picking does.
func (a *Agent) pickedSettings(p serverapi.SessionSettingsPatch) settingPicks {
	held := a.heldTurnSettings()
	named := 0
	for _, v := range []*string{p.ClaudeAccount, p.Model, p.Effort, p.Allocation, p.SubagentModel} {
		if v != nil {
			named++
		}
	}
	picks := func(value *string, next string, persist bool) bool {
		return value != nil && (*value != next || named == 1 && !persist)
	}
	account := a.ClaudeAccount()
	if held.ClaudeAccount != nil {
		account = *held.ClaudeAccount
	}
	return settingPicks{
		// The route persists every local account pick itself, so the flag is no save following a pick.
		claudeAccount: picks(p.ClaudeAccount, account, false),
		model:         picks(p.Model, a.nextModel(), p.PersistModel),
		effort:        picks(p.Effort, a.nextEffort(), p.PersistEffort),
		allocation:    picks(p.Allocation, a.nextAllocation(), p.PersistAllocation),
		subagentModel: picks(p.SubagentModel, a.SubagentModel(), false),
	}
}

// launchPicks words the picks of a launch's announce patch that the session runs on.
func (a *Agent) launchPicks(p serverapi.SessionSettingsPatch) []string {
	runsOn := func(value *string, current string) bool { return value != nil && *value == current }
	return a.settingNotices(p, settingPicks{
		claudeAccount: runsOn(p.ClaudeAccount, a.ClaudeAccount()),
		model:         runsOn(p.Model, a.Model()),
		allocation:    runsOn(p.Allocation, a.Allocation()),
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
	if picked.model {
		notices = append(notices, a.turnSettingNotice("Model: "+a.modelName(*p.Model), held))
	}
	if picked.effort {
		// Said for the model the change lands on, which the same patch may have picked.
		notices = append(notices, a.turnSettingNotice("Effort: "+*p.Effort+serverapi.EffortRunsAs(*p.Effort, a.effortsFor(a.nextModel())), held))
	}
	if picked.allocation && *p.Allocation != "" {
		notices = append(notices, a.turnSettingNotice("Allocation: "+*p.Allocation, held))
	}
	if picked.subagentModel && *p.SubagentModel != "" {
		notices = append(notices, "Subagent model: "+a.modelName(*p.SubagentModel))
	}
	return notices
}
