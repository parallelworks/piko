package piko

import (
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// UsageTracker accumulates token usage and cost; written from the agent goroutine and read from the TUI, all access under a mutex.
type UsageTracker struct {
	mu                sync.Mutex
	generation        uint64
	sessionID         string
	recordedCost      float64
	historyIncomplete bool
	TotalInputTokens  int64
	TotalOutputTokens int64
	// TotalCachedTokens is the share of TotalInputTokens the provider served
	// from its prompt cache, priced at the model's cached rate.
	TotalCachedTokens int64
	// LastInputTokens is the live context-window size (drops after compaction, unlike the cumulative total).
	LastInputTokens    int64
	lastInputEstimated bool
	// latestPrompt is the latest request's input, cached tokens included, without its reply.
	latestPrompt    int64
	totalsEstimated bool
	// ownInput/ownOutput count only this agent's own model calls — the rollup
	// never adds to them — so the per-turn token budget measures the turn's own
	// spend rather than aborting on tokens its background children burned.
	ownInput, ownOutput int64
	Turns               int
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

// ModelPricing holds a model's USD-per-token rates as configured on the platform.
type ModelPricing struct {
	InputPerToken  float64 `json:"input_per_token"`
	OutputPerToken float64 `json:"output_per_token"`
	// CachedInputPerToken prices cached prompt tokens; unset means the input rate.
	CachedInputPerToken *float64 `json:"cached_read_per_token,omitempty"`
	// CacheWritePerToken prices prompt tokens written to the cache; unset means the input rate.
	CacheWritePerToken *float64 `json:"cache_write_per_token,omitempty"`
}

// UnmarshalJSON also reads cached_input_per_token, which records kept before a cached
// rate of 0 meant free reads, writing 0 for the input rate.
func (p *ModelPricing) UnmarshalJSON(data []byte) error {
	type fields ModelPricing
	var record struct {
		fields
		LegacyCachedInputPerToken float64 `json:"cached_input_per_token"`
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return err
	}
	*p = ModelPricing(record.fields)
	if p.CachedInputPerToken == nil && record.LegacyCachedInputPerToken > 0 {
		p.CachedInputPerToken = &record.LegacyCachedInputPerToken
	}
	return nil
}

func cachedTokens(usage *parallelworks.Usage) int64 {
	if usage == nil || usage.PromptTokensDetails == nil {
		return 0
	}
	return min(max(usage.PromptTokensDetails.CachedTokens, 0), usage.PromptTokens)
}

func cacheWriteTokens(usage *parallelworks.Usage) int64 {
	if usage == nil || usage.PromptTokensDetails == nil || usage.PromptTokensDetails.CacheWriteTokens == nil {
		return 0
	}
	return min(max(*usage.PromptTokensDetails.CacheWriteTokens, 0), usage.PromptTokens)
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
	u.SetLiveContext(tokens, true)
}

func (u *UsageTracker) SetLiveContext(tokens int64, estimated bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.LastInputTokens = tokens
	u.lastInputEstimated = estimated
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
	u.resetLocked()
}

func (u *UsageTracker) resetForSession(id string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.resetLocked()
	u.sessionID = id
}

func (u *UsageTracker) resetLocked() {
	u.generation++
	u.recordedCost = 0
	u.historyIncomplete = false
	u.TotalInputTokens = 0
	u.TotalOutputTokens = 0
	u.TotalCachedTokens = 0
	u.LastInputTokens = 0
	u.lastInputEstimated = false
	u.latestPrompt = 0
	u.totalsEstimated = false
	u.ownInput, u.ownOutput = 0, 0
	u.Turns = 0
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
	record := SessionUsage{Model: model, Usage: *usage, Estimated: estimated}
	if pricing, ok := u.pricing[model]; ok {
		record.Pricing = &pricing
	}
	u.addRecord(record, true, updateLive)
	rollup := u.rollup
	u.mu.Unlock()
	rollup.rollupRecord(record)
}

func (u *UsageTracker) rollupRecord(record SessionUsage) {
	for u != nil {
		u.mu.Lock()
		u.addRecord(record, false, false)
		next := u.rollup
		u.mu.Unlock()
		u = next
	}
}

func (u *UsageTracker) addTokens(usage *parallelworks.Usage) {
	u.TotalInputTokens += usage.PromptTokens
	u.TotalOutputTokens += usage.CompletionTokens
	u.TotalCachedTokens += cachedTokens(usage)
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

func (u *UsageTracker) latestPromptTokens() int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.latestPrompt
}

func (u *UsageTracker) EstimateCost() float64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.recordedCost
}

// Report is the session's tokens, context and estimated cost.
func (u *UsageTracker) Report() serverapi.SessionUsage {
	u.mu.Lock()
	defer u.mu.Unlock()
	limit, limitEstimated := u.contextLimit, u.contextLimitEstimated
	if u.contextCap > 0 && u.contextCap < limit {
		limit, limitEstimated = u.contextCap, false // a typed cap is exact even when the window is a guess
	}
	return serverapi.SessionUsage{
		InputTokens:           u.TotalInputTokens,
		OutputTokens:          u.TotalOutputTokens,
		CachedTokens:          u.TotalCachedTokens,
		Turns:                 u.Turns,
		Estimated:             u.totalsEstimated,
		Incomplete:            u.historyIncomplete,
		Cost:                  u.recordedCost,
		ContextTokens:         u.LastInputTokens,
		ContextEstimated:      u.lastInputEstimated,
		ContextLimit:          limit,
		ContextLimitEstimated: limitEstimated,
	}
}

// Summary returns a human-readable usage summary.
func (u *UsageTracker) Summary() string {
	return usageSummary(u.Report())
}

// TokensLine returns the cumulative token counts shown by /status.
func (u *UsageTracker) TokensLine() string {
	return tokensLine(u.Report())
}

// usageSummary is /cost's answer.
func usageSummary(r serverapi.SessionUsage) string {
	prefix := ""
	if r.Estimated {
		prefix = "~"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Token Usage:\n")
	if r.Incomplete {
		b.WriteString("  Historical usage is unavailable for part of this session; totals cover recorded requests only.\n")
	}
	if r.CachedTokens > 0 {
		fmt.Fprintf(&b, "  Input:  %s%s tokens (%s served from the prompt cache)\n", prefix, formatTokens(r.InputTokens), formatTokens(r.CachedTokens))
	} else {
		fmt.Fprintf(&b, "  Input:  %s%s tokens\n", prefix, formatTokens(r.InputTokens))
	}
	fmt.Fprintf(&b, "  Output: %s%s tokens\n", prefix, formatTokens(r.OutputTokens))
	fmt.Fprintf(&b, "  Turns: %d\n", r.Turns)
	if r.Cost > 0 {
		fmt.Fprintf(&b, "  Estimated cost: $%.4f\n", r.Cost)
	}
	if r.Time != nil {
		writeTimeSummary(&b, *r.Time)
	}
	return b.String()
}

func writeTimeSummary(b *strings.Builder, t serverapi.SessionTime) {
	b.WriteString("Time:\n")
	if t.Incomplete {
		b.WriteString("  Part of this session was not timed; totals cover recorded time only.\n")
	}
	total := t.AiMs + t.ToolsMs + t.WaitingMs
	if total == 0 {
		return
	}
	for _, row := range []struct {
		label string
		ms    int64
	}{{"AI", t.AiMs}, {"Tools", t.ToolsMs}, {"Waiting for you", t.WaitingMs}} {
		fmt.Fprintf(b, "  %s: %s (%.0f%%)\n", row.label, textutil.FormatDuration(time.Duration(row.ms)*time.Millisecond), 100*float64(row.ms)/float64(total))
	}
	if len(t.SlowestTools) == 0 {
		return
	}
	b.WriteString("  Slowest tools:\n")
	for _, tool := range t.SlowestTools {
		calls := "calls"
		if tool.Calls == 1 {
			calls = "call"
		}
		fmt.Fprintf(b, "    %s: %s (%d %s)\n", tool.Name, textutil.FormatDuration(time.Duration(tool.DurationMs)*time.Millisecond), tool.Calls, calls)
	}
}

func (a *Agent) usageReport() serverapi.SessionUsage {
	report := a.usage.Report()
	if a.parentRoot == nil {
		report.Time = a.sessionClock.report()
	}
	return report
}

// tokensLine is the cumulative count for /status: input, its cached share,
// and output. It is kept off the status bar, where a session-long sum reads as
// a size and alarms for nothing.
func tokensLine(r serverapi.SessionUsage) string {
	prefix := ""
	if r.Estimated {
		prefix = "~"
	}
	line := fmt.Sprintf("%s%s in", prefix, formatTokens(r.InputTokens))
	if r.CachedTokens > 0 {
		line += fmt.Sprintf(" (%s cached)", formatTokens(r.CachedTokens))
	}
	line += fmt.Sprintf(" · %s%s out", prefix, formatTokens(r.OutputTokens))
	if r.Incomplete {
		line += " (recorded usage only)"
	}
	return line
}

// StatusLine returns a compact one-line summary: live context size (what compaction shrinks) and estimated cost.
func (u *UsageTracker) StatusLine() string {
	return contextLine(u.Report())
}

func contextLine(r serverapi.SessionUsage) string {
	liveText := formatTokens(r.ContextTokens)
	if r.ContextEstimated {
		liveText = "~" + liveText
	}
	ctx := liveText + " ctx"
	if r.ContextLimit > 0 {
		limitText := formatTokens(r.ContextLimit)
		if r.ContextLimitEstimated {
			limitText = "~" + limitText
		}
		ctx = fmt.Sprintf("%s/%s ctx", liveText, limitText)
	}

	if r.Cost > 0.001 {
		return fmt.Sprintf("%s · ~$%.4f", ctx, r.Cost)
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
