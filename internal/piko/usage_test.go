package piko

import (
	"encoding/json"
	"strings"
	"testing"

	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func TestUsageTracker(t *testing.T) {
	tracker := &UsageTracker{}
	tracker.SetPricing(map[string]ModelPricing{
		"sonnet": {InputPerToken: 0.000003, OutputPerToken: 0.000015},
	})

	tracker.AddUsage("sonnet", &parallelworks.Usage{
		PromptTokens:     1000,
		CompletionTokens: 500,
		TotalTokens:      1500,
	})

	if tracker.TotalInputTokens != 1000 {
		t.Errorf("TotalInputTokens = %d, want 1000", tracker.TotalInputTokens)
	}
	if tracker.TotalOutputTokens != 500 {
		t.Errorf("TotalOutputTokens = %d, want 500", tracker.TotalOutputTokens)
	}
	if tracker.Turns != 1 {
		t.Errorf("Turns = %d, want 1", tracker.Turns)
	}

	// Add another turn.
	tracker.AddUsage("sonnet", &parallelworks.Usage{
		PromptTokens:     2000,
		CompletionTokens: 1000,
		TotalTokens:      3000,
	})

	if tracker.TotalInputTokens != 3000 {
		t.Errorf("TotalInputTokens = %d, want 3000", tracker.TotalInputTokens)
	}
	if tracker.Turns != 2 {
		t.Errorf("Turns = %d, want 2", tracker.Turns)
	}

	cost := tracker.EstimateCost()
	if cost <= 0 {
		t.Errorf("EstimateCost = %f, want > 0", cost)
	}

	// Test nil usage.
	tracker.AddUsage("sonnet", nil)
	if tracker.Turns != 2 {
		t.Error("nil usage should not increment turns")
	}
}

// Cached prompt tokens are counted apart and priced at the model's cached rate,
// falling back to the input rate when the platform has none.
func TestUsageTrackerPricesCachedTokens(t *testing.T) {
	tracker := &UsageTracker{}
	tracker.SetPricing(map[string]ModelPricing{"sonnet": {InputPerToken: 1, OutputPerToken: 10}})
	tracker.AddUsage("sonnet", &parallelworks.Usage{
		PromptTokens:        1000,
		CompletionTokens:    100,
		PromptTokensDetails: &parallelworks.PromptTokensDetails{CachedTokens: 800},
	})
	if tracker.TotalCachedTokens != 800 {
		t.Fatalf("TotalCachedTokens = %d, want 800", tracker.TotalCachedTokens)
	}
	tracker.SetPricing(map[string]ModelPricing{"sonnet": {InputPerToken: 1, OutputPerToken: 10}})
	if got := tracker.EstimateCost(); got != 2000 {
		t.Errorf("cost without a cached rate = %v, want 2000 (all input at the input rate)", got)
	}
	tracker.SetPricing(map[string]ModelPricing{"sonnet": {InputPerToken: 1, OutputPerToken: 10, CachedInputPerToken: new(0.1)}})
	if got := tracker.EstimateCost(); got != 2000 {
		t.Errorf("historical cost after a rate change = %v, want 2000", got)
	}
	if line := tracker.TokensLine(); line != "1.0K in (800 cached) · 100 out" {
		t.Errorf("tokens line = %q", line)
	}
	if summary := tracker.Summary(); !strings.Contains(summary, "(800 served from the prompt cache)") {
		t.Errorf("summary does not show the cached share: %q", summary)
	}
	tracker.AddUsage("sonnet", &parallelworks.Usage{
		PromptTokens: 1000, CompletionTokens: 100,
		PromptTokensDetails: &parallelworks.PromptTokensDetails{CachedTokens: 800},
	})
	if got := tracker.EstimateCost(); got != 3280 {
		t.Errorf("cost after a request at the new cached rate = %v, want 3280", got)
	}
}

// Cost is priced per-model from platform rates: a model with no rate (custom or
// session provider) contributes no fabricated cost.
func TestUsageTrackerUnknownModelNoCost(t *testing.T) {
	u := &UsageTracker{}
	u.SetPricing(map[string]ModelPricing{
		"org:acme/sonnet": {InputPerToken: 0.000003, OutputPerToken: 0.000015},
	})

	// A model absent from the pricing map contributes nothing.
	u.AddUsage("user:bob/custom-model", &parallelworks.Usage{PromptTokens: 100000, CompletionTokens: 50000})
	if c := u.EstimateCost(); c != 0 {
		t.Errorf("unpriced model should contribute no cost, got $%.4f", c)
	}

	// A priced org model alongside it still contributes its own cost.
	u.AddUsage("org:acme/sonnet", &parallelworks.Usage{PromptTokens: 1000, CompletionTokens: 1000})
	if c := u.EstimateCost(); c <= 0 {
		t.Errorf("priced model tokens should still be charged, got $%.4f", c)
	}
}

// Compaction keys off the live context size, not the lifetime cumulative total,
// so it must not keep firing on every turn once the cumulative total crosses the
// threshold while the current context is small.
func TestShouldCompactUsesLiveContext(t *testing.T) {
	u := &UsageTracker{}
	u.AddUsage("sonnet", &parallelworks.Usage{PromptTokens: 120_000, CompletionTokens: 1000})
	if !shouldCompactWithPending(u, 100_000, 0) {
		t.Error("expected compaction when the live context exceeds the threshold")
	}
	// Post-compaction: a small context, but cumulative is now 125K.
	u.AddUsage("sonnet", &parallelworks.Usage{PromptTokens: 5_000, CompletionTokens: 500})
	if shouldCompactWithPending(u, 100_000, 0) {
		t.Error("must not compact when the live context is small, even though cumulative tokens exceed the threshold")
	}
}

func TestShouldCompactWithPendingIncludesNewToolOutput(t *testing.T) {
	tracker := &UsageTracker{}
	tracker.AddUsage("model", &parallelworks.Usage{PromptTokens: 90_000})
	if shouldCompactWithPending(tracker, 100_000, 9_000) {
		t.Error("pending context below the threshold should not compact")
	}
	if !shouldCompactWithPending(tracker, 100_000, 11_000) {
		t.Error("pending context above the threshold should compact before the next request")
	}
}

func TestShouldCompactIncludesLatestCompletion(t *testing.T) {
	tracker := &UsageTracker{}
	tracker.AddUsage("model", &parallelworks.Usage{
		PromptTokens:     95_000,
		CompletionTokens: 6_000,
	})
	if !shouldCompactWithPending(tracker, 100_000, 0) {
		t.Error("completion tokens that cross the threshold should trigger compaction")
	}
}

func TestAuxiliaryUsageDoesNotReplaceLiveContext(t *testing.T) {
	tracker := &UsageTracker{}
	tracker.AddUsage("model", &parallelworks.Usage{PromptTokens: 95_000, CompletionTokens: 1_000})
	tracker.AddAuxiliaryUsage("model", &parallelworks.Usage{PromptTokens: 20_000, CompletionTokens: 500})

	if got := tracker.LiveContextTokens(); got != 96_000 {
		t.Errorf("auxiliary call replaced live conversation context: got %d, want 96000", got)
	}
	if tracker.TotalInputTokens != 115_000 || tracker.TotalOutputTokens != 1_500 {
		t.Errorf("auxiliary usage missing from totals: got %d/%d, want 115000/1500",
			tracker.TotalInputTokens, tracker.TotalOutputTokens)
	}
}

func TestEstimatedUsageIsLabeledAndExactUsageRestoresLivePrecision(t *testing.T) {
	tracker := &UsageTracker{}
	tracker.AddEstimatedUsage("model", &parallelworks.Usage{PromptTokens: 5_000, CompletionTokens: 500})
	if line := tracker.StatusLine(); !strings.HasPrefix(line, "~5.5K ctx") {
		t.Errorf("estimated usage is not labeled in the status line: %q", line)
	}
	if line := tokensLine(tracker.Report()); !strings.HasPrefix(line, "~5.0K in · ~500 out") {
		t.Errorf("estimated usage is not labeled in the tokens line: %q", line)
	}
	if summary := usageSummary(tracker.Report()); !strings.Contains(summary, "Input:  ~5.0K") {
		t.Errorf("estimated usage is not labeled in the summary: %q", summary)
	}

	tracker.AddUsage("model", &parallelworks.Usage{PromptTokens: 6_000, CompletionTokens: 600})
	if line := tracker.StatusLine(); !strings.HasPrefix(line, "6.6K ctx") || strings.Contains(line, "total") {
		t.Errorf("exact follow-up should restore live precision and show no session total: %q", line)
	}
	if line := tokensLine(tracker.Report()); !strings.HasPrefix(line, "~11.0K in") {
		t.Errorf("mixed totals should stay labeled as estimated in the tokens line: %q", line)
	}
}

// The status bar leads with live context (shrinks after compaction), not just
// the cumulative total — so a user can see how full the context is.
func TestStatusLineShowsLiveContext(t *testing.T) {
	u := &UsageTracker{}
	u.AddUsage("sonnet", &parallelworks.Usage{PromptTokens: 120_000, CompletionTokens: 1000})
	// After compaction the live context drops while the cumulative keeps climbing.
	u.AddUsage("sonnet", &parallelworks.Usage{PromptTokens: 5_000, CompletionTokens: 500})

	line := u.StatusLine()
	if !strings.Contains(line, "5.5K ctx") {
		t.Errorf("status line should lead with live context 5.5K ctx, got %q", line)
	}
	if tokens := tokensLine(u.Report()); !strings.Contains(tokens, "125.0K in · 1.5K out") {
		t.Errorf("tokens line should carry the cumulative count, got %q", tokens)
	}
	if strings.Contains(line, "total") {
		t.Errorf("status line should show cumulative 126.5K total, got %q", line)
	}
}

func TestReduceLiveContextKeepsProviderBaseline(t *testing.T) {
	u := &UsageTracker{}
	u.AddUsage("sonnet", &parallelworks.Usage{PromptTokens: 95_000, CompletionTokens: 1_000})

	u.ReduceLiveContext(30_000)
	if got := u.LiveContextTokens(); got != 66_000 {
		t.Errorf("a 30K saving off a 96K baseline should leave 66K, got %d", got)
	}
	if line := u.StatusLine(); !strings.Contains(line, "~66.0K") {
		t.Errorf("a locally measured reduction should read as estimated, got %q", line)
	}

	u.ReduceLiveContext(1_000_000)
	if got := u.LiveContextTokens(); got != 0 {
		t.Errorf("the live figure should floor at zero, got %d", got)
	}
}

func TestStatusLineLabelsEstimatedContext(t *testing.T) {
	u := &UsageTracker{}
	u.SetContextLimit(defaultContextWindow, true)
	u.SetLiveContextEstimate(5_000)

	line := u.StatusLine()
	if !strings.Contains(line, "~5.0K/~128.0K ctx") {
		t.Errorf("estimated context should be explicit, got %q", line)
	}

	u.AddUsage("model", &parallelworks.Usage{PromptTokens: 6_000})
	line = u.StatusLine()
	if strings.Contains(line, "~6.0K") {
		t.Errorf("provider-reported live context should not remain estimated, got %q", line)
	}
	if !strings.Contains(line, "6.0K/~128.0K ctx") {
		t.Errorf("only the unknown limit should remain estimated, got %q", line)
	}

	u.SetContextLimit(200_000, false)
	if line = u.StatusLine(); strings.Contains(line, "~200.0K") {
		t.Errorf("platform-reported limit should not look estimated, got %q", line)
	}
}

func TestStatusLineShowsTheAutoCompactCap(t *testing.T) {
	u := &UsageTracker{}
	u.SetContextLimit(1_000_000, false)
	u.AddUsage("model", &parallelworks.Usage{PromptTokens: 480_000})

	u.SetContextCap(500_000)
	if line := u.StatusLine(); !strings.Contains(line, "480.0K/500.0K ctx") {
		t.Errorf("a cap below the model window is the window shown, got %q", line)
	}

	u.SetContextCap(2_000_000)
	if line := u.StatusLine(); !strings.Contains(line, "480.0K/1.0M ctx") {
		t.Errorf("a cap above the model window changes nothing, got %q", line)
	}

	u.SetContextLimit(defaultContextWindow, true)
	u.SetContextCap(100_000)
	if line := u.StatusLine(); !strings.Contains(line, "480.0K/100.0K ctx") {
		t.Errorf("a cap below an estimated window is exact, got %q", line)
	}

	u.SetContextCap(0)
	if line := u.StatusLine(); !strings.Contains(line, "480.0K/~128.0K ctx") {
		t.Errorf("clearing the cap restores the model window, got %q", line)
	}
}

func TestFormatTokens(t *testing.T) {
	tests := []struct {
		n    int64
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1.0K"},
		{1500, "1.5K"},
		{1000000, "1.0M"},
		{2500000, "2.5M"},
	}
	for _, tt := range tests {
		got := formatTokens(tt.n)
		if got != tt.want {
			t.Errorf("formatTokens(%d) = %q, want %q", tt.n, got, tt.want)
		}
	}
}

func TestUsageRollup(t *testing.T) {
	parent := &UsageTracker{}
	parent.SetPricing(map[string]ModelPricing{"gpt": {InputPerToken: 0.001, OutputPerToken: 0.002}})
	parent.AddUsage("gpt", &parallelworks.Usage{PromptTokens: 100, CompletionTokens: 10})

	child := &UsageTracker{}
	child.SetPricing(parent.PricingSnapshot())
	child.SetRollup(parent)
	child.AddUsage("gpt", &parallelworks.Usage{PromptTokens: 5000, CompletionTokens: 700})

	if parent.TotalInputTokens != 5100 || parent.TotalOutputTokens != 710 {
		t.Errorf("parent totals = %d/%d, want 5100/710", parent.TotalInputTokens, parent.TotalOutputTokens)
	}
	if parent.Turns != 1 {
		t.Errorf("parent turns = %d, want 1 (a rolled-up child turn is not a parent turn)", parent.Turns)
	}
	if got := parent.LiveContextTokens(); got != 110 {
		t.Errorf("parent live context = %d, want its own window of 110 (child must not overwrite it)", got)
	}
	if in, out := parent.ownSnapshot(); in != 100 || out != 10 {
		t.Errorf("parent own spend = %d/%d, want its own 100/10 excluding rolled-up child tokens", in, out)
	}
	if child.TotalInputTokens != 5000 || child.LiveContextTokens() != 5700 {
		t.Errorf("child totals/live = %d/%d, want 5000/5700", child.TotalInputTokens, child.LiveContextTokens())
	}

	parent.SetPricing(map[string]ModelPricing{"gpt": {InputPerToken: 0.001, OutputPerToken: 0.002}})
	// Exact, not just > 0: the parent's own 100/10 already costs 0.12, so only the
	// full 5100*0.001 + 710*0.002 proves the child's rolled-up tokens are priced.
	if cost := parent.EstimateCost(); cost < 6.51 || cost > 6.53 {
		t.Errorf("parent cost = %f, want 6.52 with rolled-up child tokens priced", cost)
	}
}

func TestUsageTrackerPricesThePromptCache(t *testing.T) {
	writes := int64(300)
	usage := &parallelworks.Usage{
		PromptTokens:        1000,
		CompletionTokens:    100,
		PromptTokensDetails: &parallelworks.PromptTokensDetails{CachedTokens: 600, CacheWriteTokens: &writes},
	}
	tests := []struct {
		name  string
		entry parallelworks.ModelEntry
		want  float64
	}{
		{"each part of the prompt at its own rate", parallelworks.ModelEntry{CachedInputRate: new(0.1), CacheWriteRate: new(1.25)}, 100*1 + 600*0.1 + 300*1.25 + 100*10},
		{"rates of 0 make cache reads and writes free", parallelworks.ModelEntry{CachedInputRate: new(0.0), CacheWriteRate: new(0.0)}, 100*1 + 100*10},
		{"a gateway that sends no cache rates prices both at the input rate", parallelworks.ModelEntry{}, 1000*1 + 100*10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := tt.entry
			entry.ID, entry.InputRate, entry.OutputRate = "org:acme/sonnet", new(1.0), new(10.0)
			a := NewAgent(AgentConfig{Model: entry.ID})
			a.SetModelCatalog([]parallelworks.ModelEntry{entry})
			a.usage.AddUsage(entry.ID, usage)
			if got := a.usage.EstimateCost(); got != tt.want {
				t.Errorf("cost = %v, want %v", got, tt.want)
			}
		})
	}
}

// Before a cached rate of 0 meant free reads, session records wrote 0 for the input rate.
func TestModelPricingReadsOlderSessionRecords(t *testing.T) {
	tests := []struct {
		record string
		want   *float64
	}{
		{`{"input_per_token":1,"output_per_token":2,"cached_input_per_token":0}`, nil},
		{`{"input_per_token":1,"output_per_token":2,"cached_input_per_token":0.1}`, new(0.1)},
		{`{"input_per_token":1,"output_per_token":2,"cached_read_per_token":0}`, new(0.0)},
	}
	for _, tt := range tests {
		var pricing ModelPricing
		if err := json.Unmarshal([]byte(tt.record), &pricing); err != nil {
			t.Fatal(err)
		}
		if pricing.InputPerToken != 1 || pricing.OutputPerToken != 2 {
			t.Errorf("%s lost its other rates: %+v", tt.record, pricing)
		}
		got, want := pricing.CachedInputPerToken, tt.want
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("%s: cached rate %v, want %v", tt.record, got, want)
		}
	}

	saved, err := json.Marshal(ModelPricing{InputPerToken: 1, CachedInputPerToken: new(0.0)})
	if err != nil {
		t.Fatal(err)
	}
	var reread ModelPricing
	if err := json.Unmarshal(saved, &reread); err != nil {
		t.Fatal(err)
	}
	if reread.CachedInputPerToken == nil || *reread.CachedInputPerToken != 0 {
		t.Errorf("a free cached rate saved as %s reads back as %v", saved, reread.CachedInputPerToken)
	}
}
