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

// claudeContextLookupTimeout leaves out the sign-in check ahead of the query, which claudeSignInWait bounds: cut as short, a slow check couldn't say that the account is signed out.
var claudeContextLookupTimeout = 10 * time.Second

// claudeSignInWait is how long a lookup waits for the sign-in check, which goes on without it for the turn to join. Keep it just under subscriptionStatusTimeout in internal/claudecode, when a check gives up: past that, a turn waits for a second check after a stalled one, and well under it, a turn whose check is slow runs without the window.
const claudeSignInWait = 14 * time.Second

// errClaudeSignInUnanswered ends a lookup whose sign-in check hasn't said whether the account is signed in.
var errClaudeSignInUnanswered = errors.New("Claude Code has not answered the sign-in check")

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

// claudeContextLookups tracks the agent's window lookups, which run one at a time.
type claudeContextLookups struct {
	running    chan struct{} // closed when the running lookup ends, so a turn can wait for it
	started    int
	refused    claudeContextLookup // the last that found its account without a Claude subscription
	unanswered claudeContextLookup // the last that ended before the sign-in check answered
}

// claudeContextLookup names a lookup by its account and its place among those started.
type claudeContextLookup struct {
	account string
	number  int
}

// resolveClaudeContextWindow asks Claude Code for a window it never reported, once per model, so the status and the first turn's compaction use it. A lookup that ends because the account isn't signed in with a subscription, the sign-in check doesn't answer or its caller is gone says nothing of the model, so the next request asks again.
func (a *Agent) resolveClaudeContextWindow(ctx context.Context) {
	a.modelMetadataMu.Lock()
	earlier := a.claudeContextLookup.started
	a.modelMetadataMu.Unlock()
	var account, model string
	waited := 0 // the first lookup this request waited on
	for {
		a.seedClaudeContextWindow()
		account = a.ClaudeAccount()
		a.modelMetadataMu.Lock()
		model = a.Model()
		pending := a.claudeContextLookup.running
		// Requests that waited together share the one lookup started after them; an earlier one may have checked the account before it signed in.
		refused := a.claudeContextLookup.refused.account == account && a.claudeContextLookup.refused.number > earlier
		// Another lookup would wait as long again for a stalled check, so this request goes on without the window.
		unanswered := waited > 0 && a.claudeContextLookup.unanswered.account == account && a.claudeContextLookup.unanswered.number >= waited
		if !serverapi.IsClaudeModel(model) || a.apiContextWindow > 0 || refused || unanswered || pending == nil && a.contextRefreshModel == model && a.contextRefreshTried {
			a.modelMetadataMu.Unlock()
			return
		}
		if pending == nil {
			break
		}
		if waited == 0 {
			waited = a.claudeContextLookup.started
		}
		a.modelMetadataMu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-pending:
		}
	}
	done := make(chan struct{})
	a.claudeContextLookup.running, a.contextRefreshModel, a.contextRefreshTried = done, model, true
	a.claudeContextLookup.started++
	a.modelMetadataMu.Unlock()
	var window int64
	var err error
	defer func() {
		refused, unanswered := errors.Is(err, claudecode.ErrNotSubscribed), errors.Is(err, errClaudeSignInUnanswered)
		a.modelMetadataMu.Lock()
		if refused {
			a.claudeContextLookup.refused = claudeContextLookup{account, a.claudeContextLookup.started}
		}
		if unanswered {
			a.claudeContextLookup.unanswered = claudeContextLookup{account, a.claudeContextLookup.started}
		}
		// The platform's catalog tracks its own tries here once the session leaves the model.
		if (refused || unanswered || err != nil && ctx.Err() != nil) && a.contextRefreshModel == model {
			a.contextRefreshTried = false
		}
		a.claudeContextLookup.running = nil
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
	check, stop := context.WithTimeout(ctx, claudeSignInWait)
	defer stop()
	err = claudecode.CheckSubscription(check, cfg)
	if err == nil {
		// A check that gave up passes an account last seen signed in, though only once: this waits for another then, and costs nothing after a real pass.
		err = claudecode.CheckSubscription(check, cfg)
	}
	if err != nil {
		if ctx.Err() == nil && (check.Err() != nil || errors.Is(err, claudecode.ErrTimedOut)) {
			return 0, errClaudeSignInUnanswered
		}
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, claudeContextLookupTimeout)
	defer cancel()
	window, err := claudecode.ContextWindow(ctx, cfg)
	if err != nil {
		return 0, err
	}
	_ = claudecode.RecordContextWindow(account, cfg.Model, window)
	return window, nil
}
