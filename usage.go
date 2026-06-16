package code

import (
	"fmt"
	"strings"
	"sync"

	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// UsageTracker accumulates token usage and cost across conversation turns. Its
// counters are written from the agent turn goroutine and read from the TUI
// render loop, so all access goes through the mutex.
type UsageTracker struct {
	mu                sync.Mutex
	TotalInputTokens  int64
	TotalOutputTokens int64
	// LastInputTokens is the prompt-token count of the most recent API call —
	// i.e. the current live context-window size, which (unlike the cumulative
	// total) drops after a compaction. Compaction decisions read this.
	LastInputTokens int64
	Turns           int
	// byModel keeps per-model token tallies so cost is priced against the model
	// that actually produced each turn, not whichever model is current.
	byModel map[string]*modelTokens
	// pricing maps a fully-qualified model id to its platform-configured rate.
	// Populated from the model-list API: org-provider models carry rates, custom
	// and session providers don't, so a model absent here contributes no cost.
	pricing map[string]ModelPricing
}

type modelTokens struct{ in, out int64 }

// ModelPricing holds a model's USD-per-token rates as configured on the platform.
type ModelPricing struct {
	InputPerToken  float64
	OutputPerToken float64
}

// SetPricing installs the per-model rates resolved from the platform.
func (u *UsageTracker) SetPricing(pricing map[string]ModelPricing) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.pricing = pricing
}

// AddUsage records a single turn's usage against the model that produced it.
func (u *UsageTracker) AddUsage(model string, usage *parallelworks.Usage) {
	if usage == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.Turns++
	u.TotalInputTokens += usage.PromptTokens
	u.TotalOutputTokens += usage.CompletionTokens
	if usage.PromptTokens > 0 {
		u.LastInputTokens = usage.PromptTokens
	}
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
}

// snapshot returns a consistent copy of the counters under the lock.
func (u *UsageTracker) snapshot() (in, out int64, turns int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.TotalInputTokens, u.TotalOutputTokens, u.Turns
}

// LiveContextTokens returns the size of the most recent context window — the
// basis for compaction decisions, since it shrinks after a compaction.
func (u *UsageTracker) LiveContextTokens() int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.LastInputTokens
}

// EstimateCost returns the estimated session cost in USD, pricing each model's
// tokens against its platform rate. Tokens from a model with no known rate
// (custom and session providers) contribute nothing rather than being charged a
// fabricated rate.
func (u *UsageTracker) EstimateCost() float64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	var cost float64
	for model, mt := range u.byModel {
		pricing, ok := u.pricing[model]
		if !ok {
			continue
		}
		cost += float64(mt.in) * pricing.InputPerToken
		cost += float64(mt.out) * pricing.OutputPerToken
	}
	return cost
}

// Summary returns a human-readable usage summary.
func (u *UsageTracker) Summary() string {
	in, out, turns := u.snapshot()
	var b strings.Builder
	fmt.Fprintf(&b, "Token Usage:\n")
	fmt.Fprintf(&b, "  Input:  %s tokens\n", formatTokens(in))
	fmt.Fprintf(&b, "  Output: %s tokens\n", formatTokens(out))
	fmt.Fprintf(&b, "  Turns: %d\n", turns)

	cost := u.EstimateCost()
	if cost > 0 {
		fmt.Fprintf(&b, "  Estimated cost: $%.4f\n", cost)
	}
	return b.String()
}

// StatusLine returns a compact one-line summary for the status bar. It leads
// with the live context size — what compaction shrinks and auto-compaction keys
// off — followed by the cumulative session total and estimated cost.
func (u *UsageTracker) StatusLine() string {
	in, out, _ := u.snapshot()
	total := in + out
	live := u.LiveContextTokens()
	cost := u.EstimateCost()
	if cost > 0.001 {
		return fmt.Sprintf("%s ctx · %s total (~$%.4f)", formatTokens(live), formatTokens(total), cost)
	}
	return fmt.Sprintf("%s ctx · %s total", formatTokens(live), formatTokens(total))
}

func formatTokens(n int64) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000.0)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%.1fK", float64(n)/1_000.0)
	}
	return fmt.Sprintf("%d", n)
}
