package code

import (
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"

	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// UsageTracker accumulates token usage and cost; written from the agent goroutine and read from the TUI, all access under a mutex.
type UsageTracker struct {
	mu                sync.Mutex
	TotalInputTokens  int64
	TotalOutputTokens int64
	// TotalCachedTokens is the share of TotalInputTokens the provider served
	// from its prompt cache, priced at the model's cached rate.
	TotalCachedTokens int64
	// LastInputTokens is the live context-window size (drops after compaction, unlike the cumulative total).
	LastInputTokens    int64
	lastInputEstimated bool
	totalsEstimated    bool
	// ownInput/ownOutput count only this agent's own model calls — the rollup
	// never adds to them — so the per-turn token budget measures the turn's own
	// spend rather than aborting on tokens its background children burned.
	ownInput, ownOutput int64
	Turns               int
	// byModel tallies tokens per model so cost is priced against the model that produced each turn.
	byModel map[string]*modelTokens
	// pricing maps model id to platform-configured rate; absent models (custom/session providers) contribute no cost.
	pricing map[string]ModelPricing
	// contextLimit is the active model's context window, shown in the status line; 0 means not yet resolved.
	contextLimit          int64
	contextLimitEstimated bool
	// contextCap is the user's autoCompactWindow; when below contextLimit it is the window shown.
	contextCap int64
	// rollup receives a copy of every AddUsage, so a subagent's spend counts
	// toward the parent session's totals as it happens.
	rollup *UsageTracker
}

type modelTokens struct{ in, out, cached int64 }

// ModelPricing holds a model's USD-per-token rates as configured on the platform.
type ModelPricing struct {
	InputPerToken  float64
	OutputPerToken float64
	// CachedInputPerToken prices cached prompt tokens; 0 means the input rate.
	CachedInputPerToken float64
}

func cachedTokens(usage *parallelworks.Usage) int64 {
	if usage == nil || usage.PromptTokensDetails == nil {
		return 0
	}
	return min(max(usage.PromptTokensDetails.CachedTokens, 0), usage.PromptTokens)
}

// SetPricing installs the per-model rates resolved from the platform.
func (u *UsageTracker) SetPricing(pricing map[string]ModelPricing) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.pricing = pricing
}

// SetContextLimit records the active model's context window for the status line.
func (u *UsageTracker) SetContextLimit(limit int64, estimated bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.contextLimit = limit
	u.contextLimitEstimated = estimated
}

// SetContextCap records the user's auto-compaction window cap; 0 clears it.
func (u *UsageTracker) SetContextCap(tokens int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.contextCap = tokens
}

// ReduceLiveContext subtracts a locally measured saving from the
// provider-reported window size, keeping the provider's figure as the baseline
// for the part of the conversation that did not change.
func (u *UsageTracker) ReduceLiveContext(tokens int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.LastInputTokens = max(0, u.LastInputTokens-tokens)
	u.lastInputEstimated = true
}

func (u *UsageTracker) SetLiveContextEstimate(tokens int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.LastInputTokens = tokens
	u.lastInputEstimated = true
}

// PricingSnapshot returns a copy of the installed rates, for seeding a subagent's tracker.
func (u *UsageTracker) PricingSnapshot() map[string]ModelPricing {
	u.mu.Lock()
	defer u.mu.Unlock()
	return maps.Clone(u.pricing)
}

// Reset zeroes the counters in place, keeping the installed pricing (nothing
// re-fetches it) and the tracker identity, so live children keep rolling up
// into this tracker instead of a discarded one. The context limit survives
// too: clearing the conversation doesn't change the active model.
func (u *UsageTracker) Reset() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.TotalInputTokens = 0
	u.TotalOutputTokens = 0
	u.TotalCachedTokens = 0
	u.LastInputTokens = 0
	u.lastInputEstimated = false
	u.totalsEstimated = false
	u.ownInput, u.ownOutput = 0, 0
	u.Turns = 0
	u.byModel = nil
}

// AddUsage records a single turn's usage against the model that produced it.
func (u *UsageTracker) AddUsage(model string, usage *parallelworks.Usage) {
	u.addUsage(model, usage, true, false)
}

// AddAuxiliaryUsage records a model call without replacing the live conversation size.
func (u *UsageTracker) AddAuxiliaryUsage(model string, usage *parallelworks.Usage) {
	u.addUsage(model, usage, false, false)
}

// AddEstimatedUsage records locally estimated usage when the provider omits it.
func (u *UsageTracker) AddEstimatedUsage(model string, usage *parallelworks.Usage) {
	u.addUsage(model, usage, true, true)
}

func (u *UsageTracker) addUsage(model string, usage *parallelworks.Usage, updateLive, estimated bool) {
	if usage == nil {
		return
	}
	u.mu.Lock()
	u.add(model, usage)
	u.Turns++
	u.ownInput += usage.PromptTokens
	u.ownOutput += usage.CompletionTokens
	if updateLive && usage.PromptTokens > 0 {
		u.LastInputTokens = usage.PromptTokens + usage.CompletionTokens
		u.lastInputEstimated = estimated
	}
	if estimated {
		u.totalsEstimated = true
	}
	rollup := u.rollup
	u.mu.Unlock()
	// Walk the whole ancestor chain so a grandchild's spend reaches the root
	// totals too; locks are taken one level at a time, child toward root.
	for rollup != nil {
		rollup.mu.Lock()
		rollup.add(model, usage)
		if estimated {
			rollup.totalsEstimated = true
		}
		next := rollup.rollup
		rollup.mu.Unlock()
		rollup = next
	}
}

// add tallies one turn's tokens; the caller holds u.mu. The live context size
// and the turn count are deliberately not touched here: a rolled-up child turn
// must not overwrite the parent's most-recent window nor count as a session turn.
func (u *UsageTracker) add(model string, usage *parallelworks.Usage) {
	cached := cachedTokens(usage)
	u.TotalInputTokens += usage.PromptTokens
	u.TotalOutputTokens += usage.CompletionTokens
	u.TotalCachedTokens += cached
	if u.byModel == nil {
		u.byModel = map[string]*modelTokens{}
	}
	mt := u.byModel[model]
	if mt == nil {
		mt = &modelTokens{}
		u.byModel[model] = mt
	}
	mt.in += usage.PromptTokens
	mt.out += usage.CompletionTokens
	mt.cached += cached
}

// SetRollup mirrors every future AddUsage into parent, so a subagent's spend —
// including turns the user prompts on it after its task — counts toward the
// session's totals as it happens.
func (u *UsageTracker) SetRollup(parent *UsageTracker) {
	u.mu.Lock()
	u.rollup = parent
	u.mu.Unlock()
}

// snapshot returns a consistent copy of the counters under the lock.
func (u *UsageTracker) snapshot() (in, out int64, turns int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.TotalInputTokens, u.TotalOutputTokens, u.Turns
}

// ownSnapshot returns the counters excluding rolled-up child usage.
func (u *UsageTracker) ownSnapshot() (in, out int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.ownInput, u.ownOutput
}

// LiveContextTokens returns the size of the most recent context window — the
// basis for compaction decisions, since it shrinks after a compaction.
func (u *UsageTracker) LiveContextTokens() int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.LastInputTokens
}

func (u *UsageTracker) EstimateCost() float64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	var cost float64
	for model, mt := range u.byModel {
		pricing, ok := u.pricing[model]
		if !ok {
			continue
		}
		cachedRate := pricing.InputPerToken
		if pricing.CachedInputPerToken > 0 {
			cachedRate = pricing.CachedInputPerToken
		}
		cost += float64(mt.in-mt.cached) * pricing.InputPerToken
		cost += float64(mt.cached) * cachedRate
		cost += float64(mt.out) * pricing.OutputPerToken
	}
	return cost
}

// Summary returns a human-readable usage summary.
func (u *UsageTracker) Summary() string {
	in, out, turns := u.snapshot()
	u.mu.Lock()
	estimated := u.totalsEstimated
	u.mu.Unlock()
	prefix := ""
	if estimated {
		prefix = "~"
	}
	u.mu.Lock()
	cached := u.TotalCachedTokens
	u.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "Token Usage:\n")
	if cached > 0 {
		fmt.Fprintf(&b, "  Input:  %s%s tokens (%s served from the prompt cache)\n", prefix, formatTokens(in), formatTokens(cached))
	} else {
		fmt.Fprintf(&b, "  Input:  %s%s tokens\n", prefix, formatTokens(in))
	}
	fmt.Fprintf(&b, "  Output: %s%s tokens\n", prefix, formatTokens(out))
	fmt.Fprintf(&b, "  Turns: %d\n", turns)

	cost := u.EstimateCost()
	if cost > 0 {
		fmt.Fprintf(&b, "  Estimated cost: $%.4f\n", cost)
	}
	return b.String()
}

// TokensLine is the cumulative count for /status: input, its cached share,
// and output. It is kept off the status bar, where a session-long sum reads as
// a size and alarms for nothing.
func (u *UsageTracker) TokensLine() string {
	in, out, _ := u.snapshot()
	u.mu.Lock()
	cached := u.TotalCachedTokens
	estimated := u.totalsEstimated
	u.mu.Unlock()
	prefix := ""
	if estimated {
		prefix = "~"
	}
	line := fmt.Sprintf("%s%s in", prefix, formatTokens(in))
	if cached > 0 {
		line += fmt.Sprintf(" (%s cached)", formatTokens(cached))
	}
	return line + fmt.Sprintf(" · %s%s out", prefix, formatTokens(out))
}

// StatusLine returns a compact one-line summary: live context size (what compaction shrinks) and estimated cost.
func (u *UsageTracker) StatusLine() string {
	live := u.LiveContextTokens()
	cost := u.EstimateCost()

	u.mu.Lock()
	limit := u.contextLimit
	limitEstimated := u.contextLimitEstimated
	if u.contextCap > 0 && u.contextCap < limit {
		limit, limitEstimated = u.contextCap, false // a typed cap is exact even when the window is a guess
	}
	liveEstimated := u.lastInputEstimated
	u.mu.Unlock()
	liveText := formatTokens(live)
	if liveEstimated {
		liveText = "~" + liveText
	}
	ctx := liveText + " ctx"
	if limit > 0 {
		limitText := formatTokens(limit)
		if limitEstimated {
			limitText = "~" + limitText
		}
		ctx = fmt.Sprintf("%s/%s ctx", liveText, limitText)
	}

	if cost > 0.001 {
		return fmt.Sprintf("%s · ~$%.4f", ctx, cost)
	}
	return ctx
}

func formatTokens(n int64) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000.0)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%.1fK", float64(n)/1_000.0)
	}
	return strconv.FormatInt(n, 10)
}
