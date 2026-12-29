package piko

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
)

// claudeContextLookupTimeout leaves out the sign-in check ahead of the query, which has its own limit: cut short, it couldn't say that the account is signed out.
var claudeContextLookupTimeout = 10 * time.Second

// setClaudeContextWindow applies the window Claude Code reported for account's model.
func (a *Agent) setClaudeContextWindow(account, model string, window int64) {
	a.modelMetadataMu.Lock()
	defer a.modelMetadataMu.Unlock()
	// A child can see the root's selection before replacing its cached profile.
	if account != a.ClaudeAccount() || account != a.ownClaudeAccount() {
		return
	}
	a.recordContextWindowLocked(model, window)
}

// setAntigravityContextWindow records the window agy reports for model.
func (a *Agent) setAntigravityContextWindow(model string, window int64) {
	if window <= 0 {
		return
	}
	a.modelMetadataMu.Lock()
	defer a.modelMetadataMu.Unlock()
	a.recordContextWindowLocked(model, window)
}

// seedAntigravityContextWindow fills an unknown Antigravity model's window from what agy reported before, so a long conversation isn't compacted to fit the default one.
func (a *Agent) seedAntigravityContextWindow() {
	model := a.Model()
	if !runsOnAntigravity(model) || a.platformContextWindow() > 0 {
		return
	}
	a.setAntigravityContextWindow(model, antigravity.CachedContextWindow(antigravityModelID(model)))
}

// recordContextWindowLocked records the window an external agent reports for model.
func (a *Agent) recordContextWindowLocked(model string, window int64) {
	if learned := a.learnedWindows[model]; learned > 0 {
		window = min(window, learned)
	}
	active := model == a.Model()
	if active {
		a.apiContextWindow = window
		a.modelMetadataLoaded = true
	}
	if a.contextWindows == nil {
		a.contextWindows = map[string]int64{}
	}
	a.contextWindows[model] = window
	if active {
		a.usage.SetContextLimit(window, false)
	}
}

// seedClaudeContextWindow fills an unknown Claude model's window from what Claude Code reported before.
func (a *Agent) seedClaudeContextWindow() {
	model, account := a.Model(), a.ClaudeAccount()
	if !serverapi.IsClaudeModel(model) || a.platformContextWindow() > 0 {
		return
	}
	if window := claudecode.CachedContextWindow(account, strings.TrimPrefix(model, serverapi.ClaudeModelPrefix)); window > 0 {
		a.setClaudeContextWindow(account, model, window)
	}
}

// resolveClaudeContextWindow asks Claude Code for a window it never reported, once per model, so the status and the first turn's compaction use it. Each request waits on the sign-in check itself before it takes the one try or waits on the lookup that did, so an account that isn't signed in with a subscription or a check that isn't answered leaves the try to the next.
func (a *Agent) resolveClaudeContextWindow(ctx context.Context) {
	var account, model, confirmed string
	for {
		a.seedClaudeContextWindow()
		a.modelMetadataMu.Lock()
		account, model = a.ClaudeAccount(), a.Model()
		pending := a.claudeContextLookup
		if !serverapi.IsClaudeModel(model) || a.apiContextWindow > 0 || pending == nil && a.contextRefreshModel == model && a.contextRefreshTried {
			a.modelMetadataMu.Unlock()
			return
		}
		if pending == nil && confirmed == account {
			break
		}
		a.modelMetadataMu.Unlock()
		if confirmed != account {
			cfg, err := claudeAccountConfig(a.currentClient(), account)
			if err != nil || claudecode.ConfirmSubscription(ctx, cfg) != nil {
				return
			}
			confirmed = account
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-pending:
			// Another request may have failed since, which has the account checked again.
			confirmed = ""
		}
	}
	done := make(chan struct{})
	a.claudeContextLookup, a.contextRefreshModel, a.contextRefreshTried = done, model, true
	a.modelMetadataMu.Unlock()
	var window int64
	var err error
	defer func() {
		a.modelMetadataMu.Lock()
		// A caller that is gone, or an account signed out since the check, says nothing of the model. The platform's catalog tracks its own tries here once the session leaves the model.
		if (err != nil && ctx.Err() != nil || errors.Is(err, claudecode.ErrNotSubscribed)) && a.contextRefreshModel == model {
			a.contextRefreshTried = false
		}
		a.claudeContextLookup = nil
		a.modelMetadataMu.Unlock()
		close(done)
	}()
	if window, err = a.lookUpClaudeContextWindow(ctx, account, model); err == nil {
		a.setClaudeContextWindow(account, model, window)
	}
}

func (a *Agent) lookUpClaudeContextWindow(ctx context.Context, account, model string) (int64, error) {
	cfg, err := claudeAccountConfig(a.currentClient(), account)
	if err != nil {
		return 0, err
	}
	cfg.Model = strings.TrimPrefix(model, serverapi.ClaudeModelPrefix)
	ctx, cancel := context.WithTimeout(ctx, claudeContextLookupTimeout)
	defer cancel()
	window, err := claudecode.ContextWindow(ctx, cfg)
	if err != nil {
		return 0, err
	}
	_ = claudecode.RecordContextWindow(account, cfg.Model, window)
	return window, nil
}
