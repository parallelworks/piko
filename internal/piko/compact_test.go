package piko

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/skilldef"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContextWindowFor(t *testing.T) {
	if got := ContextWindowFor(250_000); got != 250_000 {
		t.Errorf("ContextWindowFor(250000) = %d, want 250000 (platform value)", got)
	}
	if got := ContextWindowFor(0); got != defaultContextWindow {
		t.Errorf("ContextWindowFor(0) = %d, want %d (default for unknown window)", got, defaultContextWindow)
	}
}

func TestCompactThreshold(t *testing.T) {
	cases := []struct {
		name             string
		compactAt        int64
		apiContextWindow int64
		want             int64
	}{
		{"explicit compactAt below the window wins", 42_000, 1_000_000, 42_000},
		{"explicit historical 100K value is honored", 100_000, 1_000_000, 100_000},
		{"over-window compactAt clamps to the sized threshold", 500_000, 200_000, 160_000},
		{"over-window compactAt is trusted when the window is unknown", 500_000, 0, 500_000},
		{"platform window reserves 20%", 0, 200_000, 160_000},
		{"reserve cap boundary at 500K", 0, 500_000, 400_000},
		{"reserve capped at 100K on large windows", 0, 1_000_000, 900_000},
		{"unknown window uses default threshold", 0, 0, DefaultCompactThreshold},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompactThreshold(tc.compactAt, tc.apiContextWindow); got != tc.want {
				t.Errorf("CompactThreshold(%d, %d) = %d, want %d",
					tc.compactAt, tc.apiContextWindow, got, tc.want)
			}
		})
	}
}

func TestEffectiveContextWindow(t *testing.T) {
	cases := []struct {
		name                         string
		autoCompactWindow, api, want int64
	}{
		{"no cap keeps the platform window", 0, 1_000_000, 1_000_000},
		{"no cap keeps an unknown window unknown", 0, 0, 0},
		{"cap below the platform window wins", 200_000, 1_000_000, 200_000},
		{"cap above the platform window is ignored", 2_000_000, 1_000_000, 1_000_000},
		{"cap below the default wins over an unknown window", 100_000, 0, 100_000},
		{"cap above the default leaves an unknown window unknown", 200_000, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := effectiveContextWindow(tc.autoCompactWindow, tc.api); got != tc.want {
				t.Errorf("effectiveContextWindow(%d, %d) = %d, want %d", tc.autoCompactWindow, tc.api, got, tc.want)
			}
		})
	}

	if got := CompactThreshold(500_000, effectiveContextWindow(100_000, 0)); got != 80_000 {
		t.Errorf("a cap makes an unknown window known, so compactAt clamps to the capped threshold, got %d", got)
	}
}

func TestClampAutoCompactWindow(t *testing.T) {
	cases := map[int64]int64{0: 0, -1: 0, 10_000: minLearnableWindow, minLearnableWindow: minLearnableWindow, 200_000: 200_000}
	for in, want := range cases {
		if got := clampAutoCompactWindow(in); got != want {
			t.Errorf("clampAutoCompactWindow(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestParseAutoCompactWindow(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"auto", 0, true},
		{"RESET", 0, true},
		{"unset", 0, true},
		{"default", 0, true},
		{"500k", 500_000, true},
		{"1M", 1_000_000, true},
		{"200000", 200_000, true},
		{"200", 200_000, true},
		{"1000", 1_000_000, true},
		{"50", 50, true},
		{"abc", 0, false},
		{"", 0, false},
		{"0", 0, false},
		{"-5k", 0, false},
		{"1.5m", 0, false},
		{"9223372036900m", 0, false},
	}
	for _, tc := range cases {
		got, ok := parseAutoCompactWindow(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseAutoCompactWindow(%q) = %d, %v; want %d, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

// The unknown-model default threshold must preserve the historical ~100K behavior.
func TestDefaultCompactThresholdPreservesLegacyBehavior(t *testing.T) {
	if DefaultCompactThreshold != 102_400 {
		t.Errorf("DefaultCompactThreshold = %d, want 102400 (~legacy 100K)", DefaultCompactThreshold)
	}
}

func compactTestMessages(padding string, old int) []parallelworks.ChatMessage {
	messages := []parallelworks.ChatMessage{{Role: "system", Content: "sys"}}
	for i := range old + DefaultPreserveMessages {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		messages = append(messages, parallelworks.ChatMessage{Role: role, Content: padding})
	}
	return messages
}

func sseHandler(respond func(body string) (status int, payload string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		status, payload := respond(string(body))
		if status != http.StatusOK {
			w.WriteHeader(status)
			fmt.Fprint(w, payload)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, payload)
	}
}

func TestCompactMessagesRejectsEmptySummary(t *testing.T) {
	srv := httptest.NewServer(sseHandler(func(string) (int, string) {
		return http.StatusOK, "data: [DONE]\n\n"
	}))
	defer srv.Close()

	messages := compactTestMessages(strings.Repeat("x", 400), 6)
	_, _, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, CompactOptions{})
	if err == nil || !strings.Contains(err.Error(), "empty summary") {
		t.Fatalf("want empty-summary error, got %v", err)
	}
}

// A summarization request the provider fails keeps the failure under its message, so a caller can tell an outage,
// which passes, from a request that can never succeed.
func TestCompactMessagesKeepsWhyTheProviderFailed(t *testing.T) {
	for _, tt := range []struct {
		status int
		outage bool
	}{
		{status: http.StatusServiceUnavailable, outage: true},
		{status: http.StatusTooManyRequests, outage: true},
		{status: http.StatusBadRequest},
	} {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			srv := httptest.NewServer(sseHandler(func(string) (int, string) {
				return tt.status, `{"error":{"message":"summary refused"}}`
			}))
			defer srv.Close()

			_, _, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", compactTestMessages(strings.Repeat("x", 400), 6), CompactOptions{})
			require.EqualError(t, err, "compaction failed: summary refused")
			require.Equal(t, tt.outage, outageFailure(err))
		})
	}
}

func TestCompactMessagesRejectsInflatedSummary(t *testing.T) {
	huge, _ := json.Marshal(strings.Repeat("y", 40_000))
	srv := httptest.NewServer(sseHandler(func(string) (int, string) {
		return http.StatusOK, fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\ndata: [DONE]\n\n", huge)
	}))
	defer srv.Close()

	// ~10 old messages x ~1000 tokens clears the small-history exemption.
	messages := compactTestMessages(strings.Repeat("z", 4_000), 10)
	_, _, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, CompactOptions{})
	if err == nil || !strings.Contains(err.Error(), "did not reduce") {
		t.Fatalf("want inflation-guard error, got %v", err)
	}
}

// A summarization request that itself overflows the window retries over a
// smaller, most-recent slice instead of failing the compaction.
func TestCompactMessagesShrinksOversizedSummaryRequest(t *testing.T) {
	var requests int
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		requests++
		if len(body) > 8_000 {
			return http.StatusBadRequest, `{"message":"context_length_exceeded: the request is too large"}`
		}
		return http.StatusOK, "data: {\"choices\":[{\"delta\":{\"content\":\"a fine summary\"}}]}\n\ndata: [DONE]\n\n"
	}))
	defer srv.Close()

	messages := compactTestMessages(strings.Repeat("w", 1_500), 10)
	compacted, summary, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, CompactOptions{})
	if err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	if requests < 2 {
		t.Fatalf("expected at least one shrink retry, got %d requests", requests)
	}
	if !strings.Contains(summary, "earliest messages did not fit") {
		t.Errorf("summary should note the dropped messages:\n%s", summary)
	}
	if len(compacted) >= len(messages) {
		t.Errorf("history did not shrink: %d -> %d", len(messages), len(compacted))
	}
}

const summarySSEResponse = "data: {\"choices\":[{\"delta\":{\"content\":\"a fine summary\"}}]}\n\ndata: [DONE]\n\n"

// captureSummaryRequests answers every summarization request with a usable
// summary and records the request bodies for budget assertions.
func captureSummaryRequests(bodies *[]string) http.HandlerFunc {
	return sseHandler(func(body string) (int, string) {
		*bodies = append(*bodies, body)
		return http.StatusOK, summarySSEResponse
	})
}

func summaryPromptFrom(t *testing.T, body string) string {
	t.Helper()
	var req struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("decode summarization request: %v", err)
	}
	if len(req.Messages) != 1 {
		t.Fatalf("summarization request should carry one message, got %d", len(req.Messages))
	}
	return req.Messages[0].Content
}

func assertMessagesUnchanged(t *testing.T, before, after []parallelworks.ChatMessage) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("message count changed: %d -> %d", len(before), len(after))
	}
	for i := range after {
		if chatcontent.Text(after[i].Content) != chatcontent.Text(before[i].Content) {
			t.Fatalf("message %d was rewritten", i)
		}
	}
}

// promptWithinBudget asserts compaction issued exactly one summarization
// request that fit the window's budget, and returns its prompt.
func promptWithinBudget(t *testing.T, bodies []string, window int64) string {
	t.Helper()
	if len(bodies) != 1 {
		t.Fatalf("want a single in-budget request, got %d", len(bodies))
	}
	prompt := summaryPromptFrom(t, bodies[0])
	if got, budget := estimateTextTokens(prompt), compactInputBudget(window); got > budget {
		t.Errorf("summary request is %d tokens, over the %d-token budget", got, budget)
	}
	return prompt
}

func compactToolTestMessages(output string, calls int) []parallelworks.ChatMessage {
	messages := []parallelworks.ChatMessage{{Role: "system", Content: "sys"}}
	for i := range calls {
		id := fmt.Sprintf("call-%d", i)
		messages = append(messages,
			parallelworks.ChatMessage{Role: "user", Content: fmt.Sprintf("run step %d", i)},
			parallelworks.ChatMessage{
				Role:      "assistant",
				ToolCalls: []parallelworks.ToolCall{{ID: &id, Function: parallelworks.FunctionCall{Name: "Bash", Arguments: `{"command":"ls"}`}}},
			},
			parallelworks.ChatMessage{Role: "tool", ToolCallID: &id, Content: fmt.Sprintf("%s %s", id, output)},
		)
	}
	for range DefaultPreserveMessages {
		messages = append(messages, parallelworks.ChatMessage{Role: "user", Content: "keep going"})
	}
	return messages
}

func TestCompactInputBudget(t *testing.T) {
	cases := []struct {
		window int64
		want   int64
	}{
		{0, 108_000}, // 128K default, less the 8K response reserve, less 10% slack
		{200_000, 172_800},
		{8_000, 5_400}, // small windows reserve a quarter, not a flat 8K
		{1_000_000, 892_800},
	}
	for _, tc := range cases {
		if got := compactInputBudget(tc.window); got != tc.want {
			t.Errorf("compactInputBudget(%d) = %d, want %d", tc.window, got, tc.want)
		}
	}
}

// Hundreds of thousands of tokens spread over many small messages must still
// produce one in-budget request instead of overflowing the window.
func TestCompactMessagesBoundsManySmallMessages(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(captureSummaryRequests(&bodies))
	defer srv.Close()

	const intent = "REMEMBER: the deploy target is the ingress chart"
	messages := compactTestMessages(strings.Repeat("s", 200), 6_000)
	window := int64(128_000)
	recentStart := compactRecentStart(messages, 1, compactTailBudget(window, messages[1:]))
	messages[recentStart-1].Content = intent

	_, summary, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, CompactOptions{ContextWindow: window})
	if err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	prompt := promptWithinBudget(t, bodies, window)
	if !strings.Contains(prompt, intent) {
		t.Error("the newest summarized message did not reach the summarizer")
	}
	if !strings.Contains(prompt, "earliest messages omitted") {
		t.Error("prompt should note the messages that did not fit")
	}
	if !strings.Contains(summary, "earliest messages did not fit") {
		t.Errorf("summary should note the dropped messages:\n%s", summary)
	}
}

// When the provider rejects an in-budget request, dropping the oldest half of a
// budget-filling history rebuilds the same prompt, so the budget must shrink too.
func TestCompactMessagesShrinksBudgetOnProviderRejection(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		bodies = append(bodies, body)
		if len(body) > 300_000 {
			return http.StatusBadRequest, `{"message":"context_length_exceeded: the request is too large"}`
		}
		return http.StatusOK, summarySSEResponse
	}))
	defer srv.Close()

	messages := compactTestMessages(strings.Repeat("p", 200), 6_000)
	if _, _, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, CompactOptions{ContextWindow: 128_000}); err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("want one rejection and one accepted retry, got %d requests", len(bodies))
	}
	if len(bodies[1]) > len(bodies[0])*3/5 {
		t.Errorf("retry did not shrink meaningfully: %d -> %d bytes", len(bodies[0]), len(bodies[1]))
	}
}

func TestCompactMessagesPrunesToolHeavyHistory(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(captureSummaryRequests(&bodies))
	defer srv.Close()

	messages := compactToolTestMessages(strings.Repeat("o", 4_000), 500)
	window := int64(200_000)
	compacted, _, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, CompactOptions{ContextWindow: window})
	if err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	prompt := promptWithinBudget(t, bodies, window)
	if !strings.Contains(prompt, "tool output pruned") {
		t.Error("older tool output should be pruned from the summary input")
	}
	if len(repairToolCallPairing(compacted)) != len(compacted) {
		t.Error("compaction left an unpaired tool call or orphaned tool result")
	}
}

func TestCompactMessagesBoundsMultibyteHistory(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(captureSummaryRequests(&bodies))
	defer srv.Close()

	messages := compactTestMessages(strings.Repeat("漢字テスト", 40), 3_000)
	window := int64(128_000)
	if _, _, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, CompactOptions{ContextWindow: window}); err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	// The request travels as JSON, which rewrites invalid bytes to U+FFFD rather
	// than carrying them through, so the replacement rune is the signal here.
	if strings.ContainsRune(promptWithinBudget(t, bodies, window), utf8.RuneError) {
		t.Error("truncation split a multibyte rune")
	}
}

func TestFitSummaryTextKeepsRunesWhole(t *testing.T) {
	text := strings.Repeat("漢", 100)
	for remaining := int64(16); remaining <= 40; remaining++ {
		got := fitSummaryText(text, remaining)
		if !utf8.ValidString(got) {
			t.Fatalf("fitSummaryText(remaining=%d) split a rune: %q", remaining, got)
		}
		if int64(len(got)) > remaining {
			t.Fatalf("fitSummaryText(remaining=%d) returned %d bytes", remaining, len(got))
		}
	}
}

func TestCompactMessagesFitsWindowSmallerThanTheDefault(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(captureSummaryRequests(&bodies))
	defer srv.Close()

	messages := compactTestMessages(strings.Repeat("m", 1_000), 200)
	window := int64(8_000)
	if _, _, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, CompactOptions{ContextWindow: window}); err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	promptWithinBudget(t, bodies, window)
}

func TestCompactMessagesRejectsUnusablySmallWindow(t *testing.T) {
	srv := httptest.NewServer(sseHandler(func(string) (int, string) {
		t.Error("no summarization request should be sent")
		return http.StatusOK, summarySSEResponse
	}))
	defer srv.Close()

	messages := compactTestMessages("hello", 6)
	kept, _, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, CompactOptions{ContextWindow: 500})
	if err == nil || !strings.Contains(err.Error(), "too small") {
		t.Fatalf("want a too-small-window error, got %v", err)
	}
	if len(kept) != len(messages) {
		t.Errorf("history should be returned untouched, got %d of %d messages", len(kept), len(messages))
	}
}

// The preserved tail can itself be oversized tool output, which would overflow
// the next turn even though compaction succeeded.
func TestCompactMessagesPrunesOversizedRecentToolOutput(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(captureSummaryRequests(&bodies))
	defer srv.Close()

	first, second := "first-call "+strings.Repeat("a", 120_000), "second-call "+strings.Repeat("b", 120_000)
	firstID, secondID := "tc-1", "tc-2"
	messages := compactTestMessages("older turn", 6)
	messages = append(messages,
		parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: &firstID, Function: parallelworks.FunctionCall{Name: "Bash"}}}},
		parallelworks.ChatMessage{Role: "tool", ToolCallID: &firstID, Content: first},
		parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: &secondID, Function: parallelworks.FunctionCall{Name: "Bash"}}}},
		parallelworks.ChatMessage{Role: "tool", ToolCallID: &secondID, Content: second},
	)

	compacted, _, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, CompactOptions{ContextWindow: 128_000})
	if err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	prunedTail := chatcontent.Text(compacted[len(compacted)-3].Content)
	if !strings.Contains(prunedTail, "tool output pruned") {
		t.Error("the older preserved tool result should be pruned")
	}
	if !strings.HasPrefix(prunedTail, "first-call") {
		t.Error("pruning should keep the head of the tool result")
	}
	// The tail survives into the model's context, so it gets the generous
	// preview rather than the summarization input's 200-byte edges.
	if len(prunedTail) <= 4_000 {
		t.Errorf("a preserved result should keep both 2KB edges, got %d bytes", len(prunedTail))
	}
	if got := chatcontent.Text(compacted[len(compacted)-1].Content); got != second {
		t.Error("the newest tool result should be preserved verbatim")
	}
	if len(repairToolCallPairing(compacted)) != len(compacted) {
		t.Error("pruning broke tool call pairing")
	}
}

func TestCompactMessagesKeepsATokenBudgetedTail(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(captureSummaryRequests(&bodies))
	defer srv.Close()

	messages := compactTestMessages(strings.Repeat("t", 400), 400) // ~40K tokens
	window := int64(128_000)
	compacted, _, _, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages, CompactOptions{ContextWindow: window})
	if err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	promptWithinBudget(t, bodies, window)

	tail := compacted[2:] // system + summary precede the preserved tail
	if len(tail) <= DefaultPreserveMessages {
		t.Errorf("the tail should hold more than the message floor, got %d", len(tail))
	}
	// This history holds no tool blocks, so nothing can push the tail past its
	// budget; TestCompactRecentStartKeepsAWholeToolBlockOverBudget covers that.
	budget := compactTailBudget(window, messages[1:])
	if got := estimateMessagesTokens(tail); got > budget {
		t.Errorf("preserved tail is %d tokens, over the %d-token budget", got, budget)
	}
	if len(repairToolCallPairing(compacted)) != len(compacted) {
		t.Error("compaction left an unpaired tool call or orphaned tool result")
	}
}

func TestPrunedToolOutputKeepsTheConfiguredEdges(t *testing.T) {
	text := "head" + strings.Repeat("m", 100_000) + "tail"

	live := prunedToolOutput(text, livePruneEdgeBytes(128_000))
	if !strings.HasPrefix(live, "head") || !strings.HasSuffix(live, "tail") {
		t.Error("pruning should keep both edges of the result")
	}
	if len(live) <= 4_000 {
		t.Errorf("the live preview should carry both 2KB edges, got %d bytes", len(live))
	}
	if summary := prunedToolOutput(text, summaryPrunedEdgeBytes); len(summary) >= len(live) {
		t.Errorf("the summarization preview should stay smaller: %d vs %d bytes", len(summary), len(live))
	}
}

func TestPruneLiveToolOutputFreesOldOutput(t *testing.T) {
	messages := compactToolTestMessages(strings.Repeat("o", 40_000), 8) // ~10K tokens each
	before := slices.Clone(messages)
	window := int64(128_000)

	freed := pruneLiveToolOutput(messages, window, 0)
	if freed < livePruneMinimumTokens(window) {
		t.Fatalf("freed %d tokens, want at least %d", freed, livePruneMinimumTokens(window))
	}
	var pruned, intact int
	for i, msg := range messages {
		if msg.Role != "tool" {
			continue
		}
		if strings.Contains(chatcontent.Text(msg.Content), "tool output pruned") {
			pruned++
			continue
		}
		intact++
		if chatcontent.Text(msg.Content) != chatcontent.Text(before[i].Content) {
			t.Errorf("message %d was neither pruned nor left alone", i)
		}
	}
	if pruned == 0 || intact == 0 {
		t.Errorf("want some results pruned and the newest kept, got %d pruned and %d intact", pruned, intact)
	}
	if len(repairToolCallPairing(messages)) != len(messages) {
		t.Error("pruning dropped a tool call or result")
	}
}

func TestPruneLiveToolOutputProtectsUnansweredResults(t *testing.T) {
	messages := compactToolTestMessages(strings.Repeat("o", 40_000), 8)
	before := slices.Clone(messages)

	if freed := pruneLiveToolOutput(messages, 128_000, estimateMessagesTokens(messages)); freed != 0 {
		t.Errorf("output the model has not read yet must be protected, freed %d tokens", freed)
	}
	assertMessagesUnchanged(t, before, messages)
}

func TestPruneLiveToolOutputSkipsSavingsBelowTheMinimum(t *testing.T) {
	window := int64(128_000)
	messages := compactToolTestMessages(strings.Repeat("o", 40_000), 4) // ~10K tokens each
	before := slices.Clone(messages)

	// The gate is only under test if the fixture has something prunable to reject.
	available := pruneOldToolOutput(slices.Clone(messages), livePruneProtectTokens(window), livePruneEdgeBytes(window))
	if available <= 0 || available >= livePruneMinimumTokens(window) {
		t.Fatalf("fixture must offer a saving inside (0, %d), got %d", livePruneMinimumTokens(window), available)
	}

	if freed := pruneLiveToolOutput(messages, window, 0); freed != 0 {
		t.Errorf("a saving under the minimum should not be applied, freed %d tokens", freed)
	}
	assertMessagesUnchanged(t, before, messages)
}

// Just past twice the edge size the marker costs more than the middle it
// replaces, so pruning must leave the result alone rather than inflate it.
func TestPrunedToolOutputNeverGrowsTheResult(t *testing.T) {
	for _, size := range []int{4_001, 4_010, 4_038, 4_039, 4_100} {
		text := strings.Repeat("x", size)
		if got := prunedToolOutput(text, 2_000); len(got) > size {
			t.Errorf("pruning a %d-byte result produced %d bytes", size, len(got))
		}
	}
}

func TestPruneOldToolOutputNeverReportsNegativeSavings(t *testing.T) {
	id := "call-0"
	messages := []parallelworks.ChatMessage{
		{Role: "tool", ToolCallID: &id, Content: strings.Repeat("x", 4_001)},
	}
	if freed := pruneOldToolOutput(messages, 0, 2_000); freed < 0 {
		t.Errorf("pruning reported %d tokens freed", freed)
	}
}

func TestCompactRecentStartAlwaysLeavesSomethingToSummarize(t *testing.T) {
	id := "orphan"
	// A history of nothing but orphaned tool results walks the backtrack all the
	// way down; the tail must still stop short of swallowing the whole history.
	messages := []parallelworks.ChatMessage{{Role: "system", Content: "sys"}}
	for range 8 {
		messages = append(messages, parallelworks.ChatMessage{Role: "tool", ToolCallID: &id, Content: "out"})
	}
	if got := compactRecentStart(messages, 1, 1_000_000); got <= 1 {
		t.Errorf("compactRecentStart returned %d, leaving no messages to summarize", got)
	}
}

func TestPruneOldToolOutputKeepsImageResults(t *testing.T) {
	id := "call-0"
	messages := []parallelworks.ChatMessage{
		{Role: "tool", ToolCallID: &id, Content: []chatcontent.Part{
			{Type: "text", Text: strings.Repeat("t", 1_000)},
			{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: "data:image/png;base64,AAAA"}},
		}},
		{Role: "tool", ToolCallID: &id, Content: strings.Repeat("o", 4_000)},
	}
	pruned := slices.Clone(messages)
	pruneOldToolOutput(pruned, 10, summaryPrunedEdgeBytes)

	parts, ok := pruned[0].Content.([]chatcontent.Part)
	if !ok {
		t.Fatalf("image-bearing tool result was rewritten to %T, dropping its image", pruned[0].Content)
	}
	if len(parts) != 2 || parts[1].ImageURL == nil {
		t.Errorf("image part did not survive pruning: %+v", parts)
	}
	if !strings.Contains(chatcontent.Text(pruned[1].Content), "tool output pruned") {
		t.Error("the text-only result beyond the protected budget should still be pruned")
	}
}

func TestPruneOldToolOutputKeepsNewestAndPairing(t *testing.T) {
	output := strings.Repeat("x", 8_000) // ~2K tokens each, so 5K protects the newest two
	messages := compactToolTestMessages(output, 6)
	pruned := slices.Clone(messages)
	freed := pruneOldToolOutput(pruned, 5_000, summaryPrunedEdgeBytes)
	if freed <= 0 {
		t.Error("pruning four oversized results should report tokens freed")
	}

	var results []string
	for i, msg := range pruned {
		if msg.Role != "tool" {
			continue
		}
		if msg.ToolCallID == nil || *msg.ToolCallID != *messages[i].ToolCallID {
			t.Fatalf("message %d lost its tool call id", i)
		}
		results = append(results, chatcontent.Text(msg.Content))
	}
	if len(results) != 6 {
		t.Fatalf("want 6 tool results, got %d", len(results))
	}
	for _, kept := range results[len(results)-2:] {
		if strings.Contains(kept, "tool output pruned") {
			t.Error("tool output inside the protected budget should stay intact")
		}
	}
	for _, old := range results[:len(results)-2] {
		if !strings.Contains(old, "tool output pruned") {
			t.Error("tool output beyond the protected budget should be pruned")
		}
		if !strings.HasPrefix(old, "call-") {
			t.Error("pruning should keep the head of the tool result")
		}
	}
	if len(repairToolCallPairing(pruned)) != len(pruned) {
		t.Error("pruning dropped a tool call or result")
	}
}

func TestBuildSummaryPromptFocus(t *testing.T) {
	budget := compactInputBudget(0)
	messages := []parallelworks.ChatMessage{{Role: "user", Content: "hello"}}
	if got, _ := buildSummaryPrompt(messages, "", budget); strings.Contains(got, "especially preserve") {
		t.Error("focus text present without a focus")
	}
	got, _ := buildSummaryPrompt(messages, "the API design decisions", budget)
	if !strings.Contains(got, "the API design decisions") {
		t.Errorf("focus missing from prompt:\n%s", got)
	}
}

func TestBuildSummaryPromptIncludesToolCalls(t *testing.T) {
	messages := []parallelworks.ChatMessage{{
		Role: "assistant",
		ToolCalls: []parallelworks.ToolCall{{
			Function: parallelworks.FunctionCall{
				Name:      "EditFile",
				Arguments: `{"path":"important.go"}`,
			},
		}},
	}}
	got, _ := buildSummaryPrompt(messages, "", compactInputBudget(0))
	if !strings.Contains(got, `Tool call EditFile: {"path":"important.go"}`) {
		t.Errorf("summary prompt omitted tool call context:\n%s", got)
	}
}

func TestEstimateMessagesTokensIncludesReplayedToolCalls(t *testing.T) {
	arguments := strings.Repeat("x", 8_000)
	chatMessages := []parallelworks.ChatMessage{{
		Role: "assistant",
		ToolCalls: []parallelworks.ToolCall{{
			Function: parallelworks.FunctionCall{Name: "WriteFile", Arguments: arguments},
		}},
	}}
	if got := estimateMessagesTokens(chatMessages); got < 2_000 {
		t.Errorf("chat tool-call estimate = %d, want at least the argument size", got)
	}

	responsesMessages := []parallelworks.ChatMessage{{
		Role: "assistant",
		ResponsesOutput: []any{map[string]any{
			"type":      "function_call",
			"name":      "WriteFile",
			"arguments": arguments,
		}},
	}}
	if got := estimateMessagesTokens(responsesMessages); got < 2_000 {
		t.Errorf("Responses replay estimate = %d, want at least the argument size", got)
	}
}

func TestEstimateMessagesTokensCountsImageParts(t *testing.T) {
	url := "data:image/png;base64," + strings.Repeat("A", 4_000)
	typed := []parallelworks.ChatMessage{{
		Role:    "user",
		Content: []chatcontent.Part{{Type: "text", Text: "look"}, {Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: url}}},
	}}
	decoded := []parallelworks.ChatMessage{{
		Role: "user",
		Content: []any{
			map[string]any{"type": "text", "text": "look"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}},
		},
	}}
	text := []parallelworks.ChatMessage{{Role: "user", Content: "look"}}

	textOnly := estimateMessagesTokens(text)
	for name, messages := range map[string][]parallelworks.ChatMessage{"typed": typed, "decoded": decoded} {
		got := estimateMessagesTokens(messages)
		if got != textOnly+imagePartTokens {
			t.Errorf("%s estimate = %d, want %d (text %d plus one image)", name, got, textOnly+imagePartTokens, textOnly)
		}
	}
}

func summarizingServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(sseHandler(func(string) (int, string) {
		return http.StatusOK, "data: {\"choices\":[{\"delta\":{\"content\":\"a fine summary\"}}]}\n\ndata: [DONE]\n\n"
	}))
	t.Cleanup(srv.Close)
	return srv
}

func imageDataURL() string {
	return "data:image/png;base64," + strings.Repeat("A", 20_000)
}

func earlierImageNote(url string) string {
	return fmt.Sprintf("[earlier image, %d bytes]", len(url))
}

// Compaction replaces the images of earlier turns with a text placeholder while
// the latest turn keeps its own, so the freed context is real and the model can
// still see what the user just sent.
func TestCompactMessagesReplacesHistoricalUserImages(t *testing.T) {
	url := imageDataURL()
	messages := []parallelworks.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "first question"},
		{Role: "assistant", Content: "first answer"},
		{Role: "assistant", Content: "thinking"},
		{Role: "assistant", Content: "still thinking"},
		{Role: "user", Content: []chatcontent.Part{
			{Type: "text", Text: "what is in this diagram?"},
			{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: url}},
		}},
		{Role: "assistant", Content: "a flowchart"},
		{Role: "user", Content: []chatcontent.Part{
			{Type: "text", Text: "and this one?"},
			{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: url}},
		}},
		{Role: "assistant", Content: "a bar chart"},
	}
	windowStart := len(messages) - DefaultPreserveMessages

	compacted, _, _, _, err := CompactMessages(
		t.Context(), parallelworks.NewClient(summarizingServer(t).URL), "m", messages, CompactOptions{ImageNote: earlierImageNote})
	if err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}

	historical, latest := compacted[2], compacted[4]
	if chatcontent.HasImage(historical.Content) {
		t.Errorf("historical user image survived compaction: %#v", historical.Content)
	}
	if historical.Role != "user" {
		t.Errorf("historical message role = %q, want user", historical.Role)
	}
	text := chatcontent.Text(historical.Content)
	if !strings.Contains(text, "what is in this diagram?") {
		t.Errorf("historical text was dropped: %q", text)
	}
	if !strings.Contains(text, earlierImageNote(url)) {
		t.Errorf("historical image placeholder missing: %q", text)
	}
	if !chatcontent.HasImage(latest.Content) {
		t.Errorf("latest turn lost its image: %#v", latest.Content)
	}

	before := estimateMessagesTokens(messages[windowStart:])
	after := estimateMessagesTokens(compacted[2:])
	if after >= before {
		t.Errorf("preserved window estimate %d -> %d, want a drop", before, after)
	}
	t.Logf("preserved window estimate %d -> %d", before, after)

	if !chatcontent.HasImage(messages[windowStart].Content) {
		t.Error("CompactMessages mutated the caller's messages")
	}
}

// A reminder after the prompt, such as a runtime switch's, does not open a turn of its own.
func TestCompactionKeepsTheLatestPromptsImagesPastAReminder(t *testing.T) {
	prompt := parallelworks.ChatMessage{Role: "user", Content: []chatcontent.Part{{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: imageDataURL()}}}}
	recent := preservedRecentMessages([]parallelworks.ChatMessage{prompt, {Role: "user", Content: systemReminder(switchedModelReminder)}}, 0, earlierImageNote)
	if !chatcontent.HasImage(recent[0].Content) {
		t.Errorf("the latest prompt lost its image to a later reminder: %v", recent[0].Content)
	}
}

// A rewritten tool result must stay a tool result: same role, same call id, and
// still paired with the assistant message that requested it.
func TestCompactMessagesReplacesHistoricalToolResultImage(t *testing.T) {
	url := imageDataURL()
	messages := []parallelworks.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "first question"},
		{Role: "assistant", Content: "first answer"},
		{Role: "user", Content: "read the screenshot"},
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{
			ID:       new("call-1"),
			Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":"shot.png"}`},
		}}},
		{Role: "tool", ToolCallID: new("call-1"), Content: []any{
			map[string]any{"type": "text", "text": "Read image shot.png"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}},
		}},
		{Role: "assistant", Content: "it shows a login form"},
		{Role: "user", Content: "thanks"},
		{Role: "assistant", Content: "anytime"},
	}

	compacted, _, _, _, err := CompactMessages(
		t.Context(), parallelworks.NewClient(summarizingServer(t).URL), "m", messages, CompactOptions{ImageNote: earlierImageNote})
	if err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}

	// compactRecentStart pulls the assistant tool call in with its result, so the
	// preserved window is [assistant call, tool result, assistant, user, assistant].
	call, result := compacted[2], compacted[3]
	if len(call.ToolCalls) != 1 || call.ToolCalls[0].ID == nil || *call.ToolCalls[0].ID != "call-1" {
		t.Fatalf("assistant tool call was not preserved: %#v", call)
	}
	if result.Role != "tool" || result.ToolCallID == nil || *result.ToolCallID != "call-1" {
		t.Fatalf("tool result identity changed: role %q, id %v", result.Role, result.ToolCallID)
	}
	if chatcontent.HasImage(result.Content) {
		t.Errorf("historical tool result image survived compaction: %#v", result.Content)
	}
	text := chatcontent.Text(result.Content)
	if !strings.Contains(text, "Read image shot.png") {
		t.Errorf("tool result text was dropped: %q", text)
	}
	if !strings.Contains(text, earlierImageNote(url)) {
		t.Errorf("tool result placeholder missing: %q", text)
	}

	before := estimateMessagesTokens(messages[4:])
	after := estimateMessagesTokens(compacted[2:])
	if after >= before {
		t.Errorf("preserved window estimate %d -> %d, want a drop", before, after)
	}
	t.Logf("preserved window estimate %d -> %d", before, after)
}

// A subagent inherits the parent's catalog so its compaction threshold sizes
// to its own model's window rather than the unknown-model default.
func TestShareModelMetadataSeedsContextWindow(t *testing.T) {
	parent := &Agent{model: "big-model", usage: &UsageTracker{}}
	parent.SetModelCatalog([]parallelworks.ModelEntry{
		{ID: "big-model", ContextWindow: new(int64(1_000_000))},
		{ID: "small-model", ContextWindow: new(int64(32_000))},
	})

	child := &Agent{model: "small-model", usage: &UsageTracker{}}
	parent.shareModelMetadata(child)

	if got := child.platformContextWindow(); got != 32_000 {
		t.Errorf("child window = %d, want 32000 (its own model, not the parent's)", got)
	}
	if !child.modelMetadataLoaded {
		t.Error("child metadata should be marked loaded")
	}
}

func TestActiveSkillsCompactionContextPreservesSkillInstructions(t *testing.T) {
	prompt := `<skill_content name="deploy" source="user">
Follow the deployment runbook exactly.
</skill_content>`
	record := SessionSkillActivation{Name: "deploy", Prompt: prompt, Marker: "activation-1"}
	context, omitted := activeSkillsCompactionContext([]SessionSkillActivation{record}, maxActiveSkillsCompactionLen)
	if !strings.Contains(context, `<active_skills preserved="true">`) || !strings.Contains(context, prompt) {
		t.Errorf("active skill was not preserved verbatim: %q", context)
	}
	if len(omitted) != 0 {
		t.Errorf("nothing should be omitted: %v", omitted)
	}
}

// A small window cannot carry the flat 64KB of preserved skill context, so the
// skill budget follows the compaction budget and reports what it dropped.
func TestCompactMessagesScalesSkillContextToTheWindow(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(captureSummaryRequests(&bodies))
	defer srv.Close()

	prompt := `<skill_content name="deploy" source="user">` + strings.Repeat("d", 20_000) + `</skill_content>`
	record := SessionSkillActivation{Name: "deploy", Prompt: prompt, Marker: "activation-1"}
	messages := compactTestMessages(strings.Repeat("k", 500), 10)

	_, _, omittedWide, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages,
		CompactOptions{ActiveSkills: []SessionSkillActivation{record}, ContextWindow: 200_000})
	if err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	if len(omittedWide) != 0 {
		t.Errorf("a 200K window has room for the skill prompt, omitted %v", omittedWide)
	}

	_, _, omittedNarrow, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages,
		CompactOptions{ActiveSkills: []SessionSkillActivation{record}, ContextWindow: 8_000})
	if err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	if len(omittedNarrow) != 1 || omittedNarrow[0] != "deploy" {
		t.Errorf("an 8K window cannot hold the skill prompt, omitted %v", omittedNarrow)
	}
}

// The skill block rides in the compacted conversation, not in the summarization
// request, so a provider rejecting the request must not shrink it.
func TestCompactMessagesKeepsSkillContextAcrossRetries(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(sseHandler(func(string) (int, string) {
		attempts++
		if attempts <= 2 {
			return http.StatusBadRequest, `{"message":"context_length_exceeded: the request is too large"}`
		}
		return http.StatusOK, summarySSEResponse
	}))
	defer srv.Close()

	prompt := `<skill_content name="deploy" source="user">` + strings.Repeat("d", 50_000) + `</skill_content>`
	record := SessionSkillActivation{Name: "deploy", Prompt: prompt, Marker: "activation-1"}
	messages := compactTestMessages(strings.Repeat("k", 500), 40)

	_, _, omitted, _, err := CompactMessages(t.Context(), parallelworks.NewClient(srv.URL), "m", messages,
		CompactOptions{ActiveSkills: []SessionSkillActivation{record}, ContextWindow: 200_000})
	if err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("want two rejections and one accepted retry, got %d requests", attempts)
	}
	if len(omitted) != 0 {
		t.Errorf("a 200K window still holds the skill prompt after retries, omitted %v", omitted)
	}
}

func TestSkillSafeSummaryMessagesOmitInstructionBodies(t *testing.T) {
	record := SessionSkillActivation{
		Name: "deploy", Prompt: "secret deployment instructions", Marker: "activation-1",
		Invocation: "/deploy prod",
	}
	direct := parallelworks.ChatMessage{Role: "user", Content: skillActivationEnvelope(record)}
	markSkillActivationMessage(&direct, record.Marker)
	markSkillInvocationMessage(&direct, record.Invocation)
	messages := []parallelworks.ChatMessage{
		direct,
		{Role: "tool", Content: skillActivationEnvelope(record)},
		{Role: "user", Content: compactSummaryMarker + "\n" + skillActivationEnvelope(record)},
	}

	safe := skillSafeSummaryMessages(messages, []SessionSkillActivation{record})
	for i, message := range safe {
		if strings.Contains(chatcontent.Text(message.Content), record.Prompt) {
			t.Fatalf("summary message %d retained the skill body: %#v", i, message)
		}
	}
	if got := chatcontent.Text(safe[0].Content); got != record.Invocation {
		t.Errorf("direct activation summary text = %q, want %q", got, record.Invocation)
	}
	if got := chatcontent.Text(safe[1].Content); !strings.Contains(got, "Skill /deploy activated") {
		t.Errorf("tool activation summary text = %q", got)
	}
}

func TestSkillSafeSummaryMessagesUseCompactedActivationProvenance(t *testing.T) {
	old := SessionSkillActivation{Name: "deploy", Prompt: "old secret instructions", Marker: "activation-old"}
	current := SessionSkillActivation{Name: "deploy", Prompt: "current instructions", Marker: "activation-current"}
	message := parallelworks.ChatMessage{
		Role:    "user",
		Content: compactSummaryMarker + "\n" + skillActivationEnvelope(old),
	}
	markSkillActivationRecords(&message, []SessionSkillActivation{old})

	safe := skillSafeSummaryMessages([]parallelworks.ChatMessage{message}, []SessionSkillActivation{current})
	if got := chatcontent.Text(safe[0].Content); strings.Contains(got, old.Prompt) {
		t.Fatalf("summary input retained an older compacted activation body: %q", got)
	}
}

func TestSkillRuntimeRestoresActiveSkillsFromRecords(t *testing.T) {
	prompt := `<skill_content name="deploy" source="user">
Follow the deployment runbook exactly.
</skill_content>`
	skill := skilldef.Skill{Name: "deploy", Dir: "/skills/deploy", ContentHash: "hash", Source: skilldef.SourceUser}
	record := SessionSkillActivation{
		Name: "deploy", Prompt: prompt, Marker: "activation-1", Dir: skill.Dir,
		ContentHash: skill.ContentHash, Source: skill.Source,
	}
	inContext := []parallelworks.ChatMessage{{Role: "tool", Content: skillActivationEnvelope(record)}}
	runtime := NewSkillRuntime("/repo", "session", nil)
	runtime.RestoreActive([]SessionSkillActivation{record}, map[string]skilldef.Skill{"deploy": skill}, inContext)
	if got := runtime.ActivePrompts(); len(got) != 1 || got[0] != prompt {
		t.Errorf("restored prompts = %#v", got)
	}
	if !runtime.IsActive("deploy") {
		t.Error("deploy should be active after restore")
	}
	if !runtime.AllowsResourceRead(filepath.Join(skilldef.CanonicalDir(skill.Dir), "reference.md")) {
		t.Error("matching skill identity should restore resource access")
	}
}

func TestSkillRuntimeRestoreDoesNotGrantReplacementSkillResources(t *testing.T) {
	prompt := `<skill_content name="deploy" source="project">instructions</skill_content>`
	replacementDir := t.TempDir()
	replacement := skilldef.Skill{
		Name: "deploy", Dir: replacementDir, ContentHash: "replacement-hash", Source: skilldef.SourceUser,
	}
	runtime := NewSkillRuntime("/repo", "session", nil)
	record := SessionSkillActivation{
		Name: "deploy", Prompt: prompt, Marker: "activation-1", Dir: "/old/project/skills/deploy",
		ContentHash: "original-hash", Source: skilldef.SourceProject,
	}
	runtime.RestoreActive(
		[]SessionSkillActivation{record},
		map[string]skilldef.Skill{"deploy": replacement},
		[]parallelworks.ChatMessage{{Role: "tool", Content: skillActivationEnvelope(record)}},
	)
	if runtime.IsActive("deploy") {
		t.Fatal("a replaced skill must not remain active")
	}
	if runtime.AllowsResourceRead(filepath.Join(skilldef.CanonicalDir(replacementDir), "reference.md")) {
		t.Error("a same-named replacement skill must not inherit active resource access")
	}
}

func TestSkillRuntimeRestoreDropsLegacyRecordsWithoutMarker(t *testing.T) {
	prompt := `<skill_content name="deploy" source="user">instructions</skill_content>`
	skillDir := t.TempDir()
	runtime := NewSkillRuntime("/repo", "session", nil)
	runtime.RestoreActive(
		[]SessionSkillActivation{{Name: "deploy", Prompt: prompt}},
		map[string]skilldef.Skill{"deploy": {Name: "deploy", Dir: skillDir, ContentHash: "hash", Source: skilldef.SourceUser}},
		[]parallelworks.ChatMessage{{Role: "tool", Content: prompt}},
	)
	if runtime.IsActive("deploy") {
		t.Error("a legacy record without an activation marker must fail closed")
	}
}

func TestSkillRuntimeRestoreRequiresMatchingEnvelope(t *testing.T) {
	record := SessionSkillActivation{Name: "deploy", Prompt: "common prompt fragment", Marker: "activation-1"}
	wrongMarker := parallelworks.ChatMessage{Role: "user", Content: skillActivationEnvelope(record)}
	markSkillActivationMessage(&wrongMarker, "other")
	for _, message := range []parallelworks.ChatMessage{
		{Role: "tool", Content: "unrelated output containing " + skillActivationEnvelope(record)},
		{Role: "user", Content: skillActivationEnvelope(record)},
		wrongMarker,
		{Role: "tool", Content: skillActivationEnvelope(SessionSkillActivation{Name: record.Name, Prompt: record.Prompt, Marker: "other"})},
	} {
		runtime := NewSkillRuntime("/repo", "session", nil)
		runtime.RestoreActive([]SessionSkillActivation{record}, nil, []parallelworks.ChatMessage{message})
		if runtime.IsActive("deploy") {
			t.Errorf("untrusted envelope location restored an activation: %#v", message)
		}
	}
}

func TestSkillRuntimeRestoresSlashActivationMessage(t *testing.T) {
	skill := skilldef.Skill{Name: "deploy", Dir: "/skills/deploy", ContentHash: "hash", Source: skilldef.SourceUser}
	record := SessionSkillActivation{
		Name: skill.Name, Prompt: "deploy instructions", Marker: "activation-1",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	message := parallelworks.ChatMessage{Role: "user", Content: skillActivationEnvelope(record)}
	markSkillActivationMessage(&message, record.Marker)
	runtime := NewSkillRuntime("/repo", "session", nil)
	runtime.RestoreActive([]SessionSkillActivation{record}, map[string]skilldef.Skill{skill.Name: skill}, []parallelworks.ChatMessage{message})
	if !runtime.IsActive("deploy") {
		t.Error("an authenticated slash activation message should restore the activation")
	}
}

func TestSkillRuntimeRestoresFromCompactionSummary(t *testing.T) {
	skill := skilldef.Skill{Name: "deploy", Dir: "/skills/deploy", ContentHash: "hash", Source: skilldef.SourceUser}
	record := SessionSkillActivation{
		Name: skill.Name, Prompt: "deploy instructions", Marker: "activation-1",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	context, _ := activeSkillsCompactionContext([]SessionSkillActivation{record}, maxActiveSkillsCompactionLen)
	message := parallelworks.ChatMessage{
		Role: "user", Content: compactSummaryMarker + "\n\nsummary" + context + "\n\n[End of summary. The conversation continues below with the most recent messages.]",
	}
	runtime := NewSkillRuntime("/repo", "session", nil)
	runtime.RestoreActive([]SessionSkillActivation{record}, map[string]skilldef.Skill{skill.Name: skill}, []parallelworks.ChatMessage{message})
	if !runtime.IsActive("deploy") {
		t.Error("a marker preserved by compaction should restore the activation")
	}
}

// An activation persisted before its turn was accepted has no prompt in the
// conversation; restoring it as "active" would block the Skill tool from ever
// re-injecting the instructions.
func TestSkillRuntimeRestoreDropsActivationsMissingFromContext(t *testing.T) {
	prompt := `<skill_content name="deploy" source="user">instructions</skill_content>`
	runtime := NewSkillRuntime("/repo", "session", nil)
	runtime.RestoreActive([]SessionSkillActivation{{Name: "deploy", Prompt: prompt, Marker: "activation-1"}}, map[string]skilldef.Skill{
		"deploy": {Name: "deploy", Dir: "/skills/deploy"},
	}, []parallelworks.ChatMessage{{Role: "user", Content: "unrelated"}})
	if runtime.IsActive("deploy") {
		t.Error("an activation whose prompt never landed in the context must not restore as active")
	}
}

// A stale record must not veto a same-named activation whose prompt IS in the
// context: presence is judged per record, not per name.
func TestSkillRuntimeRestoreKeepsLiveActivationDespiteStaleSameNameRecord(t *testing.T) {
	stale := `<skill_content name="deploy" source="user">args A</skill_content>`
	live := `<skill_content name="deploy" source="user">args B</skill_content>`
	runtime := NewSkillRuntime("/repo", "session", nil)
	skill := skilldef.Skill{Name: "deploy", Dir: "/skills/deploy", ContentHash: "hash", Source: skilldef.SourceUser}
	staleRecord := SessionSkillActivation{
		Name: skill.Name, Prompt: stale, Marker: "activation-stale",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	liveRecord := SessionSkillActivation{
		Name: skill.Name, Prompt: live, Marker: "activation-live",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	runtime.RestoreActive(
		[]SessionSkillActivation{staleRecord, liveRecord},
		map[string]skilldef.Skill{skill.Name: skill},
		[]parallelworks.ChatMessage{{Role: "tool", Content: skillActivationEnvelope(liveRecord)}},
	)
	if got := runtime.ActivePrompts(); len(got) != 1 || got[0] != live {
		t.Errorf("restored prompts = %#v, want just the live activation", got)
	}
}

func TestSanitizeInactiveSkillMessagesRemovesDirectToolAndCompactedPrompts(t *testing.T) {
	skill := skilldef.Skill{Name: "deploy", Dir: "/skills/deploy", ContentHash: "hash", Source: skilldef.SourceUser, Disabled: true}
	record := SessionSkillActivation{
		Name: skill.Name, Prompt: "secret instructions", Marker: "activation-1", Invocation: "/deploy prod",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	direct := parallelworks.ChatMessage{Role: "user", Content: skillActivationEnvelope(record)}
	markSkillActivationMessage(&direct, record.Marker)
	markSkillActivationName(&direct, record.Name)
	markSkillInvocationMessage(&direct, record.Invocation)
	staleTool := parallelworks.ChatMessage{Role: "tool", Content: "older instructions"}
	markSkillActivationMessage(&staleTool, "activation-stale")
	markSkillActivationName(&staleTool, record.Name)
	context, _ := activeSkillsCompactionContext([]SessionSkillActivation{record}, maxActiveSkillsCompactionLen)
	messages := []parallelworks.ChatMessage{
		direct,
		staleTool,
		{Role: "tool", Content: skillActivationEnvelope(record)},
		{Role: "user", Content: compactSummaryMarker + context},
	}

	cleaned := sanitizeInactiveSkillMessages(messages, []SessionSkillActivation{record}, map[string]skilldef.Skill{skill.Name: skill})
	for i, message := range cleaned {
		if strings.Contains(chatcontent.Text(message.Content), record.Prompt) {
			t.Errorf("message %d retained inactive instructions: %#v", i, message)
		}
	}
	if got := skillInvocationMessageText(cleaned[0]); got != record.Invocation {
		t.Errorf("visible invocation = %q, want %q", got, record.Invocation)
	}
	if marker := skillActivationMessageMarker(cleaned[0]); marker != "" {
		t.Errorf("inactive activation marker was retained: %q", marker)
	}
	if strings.Contains(chatcontent.Text(cleaned[1].Content), "older instructions") {
		t.Error("same-name historical tool activation was not scrubbed")
	}
	if !strings.Contains(chatcontent.Text(cleaned[3].Content), compactSummaryMarker) {
		t.Error("compaction summary was discarded while removing active skill context")
	}
}

func TestSanitizeInactiveSkillMessagesRemovesOlderCompactedActivation(t *testing.T) {
	skill := skilldef.Skill{
		Name: "deploy", Dir: "/skills/deploy", ContentHash: "hash",
		Source: skilldef.SourceUser, Disabled: true,
	}
	old := SessionSkillActivation{
		Name: skill.Name, Prompt: "old secret instructions", Marker: "activation-old",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	current := SessionSkillActivation{
		Name: skill.Name, Prompt: "current instructions", Marker: "activation-current",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	message := parallelworks.ChatMessage{
		Role:    "user",
		Content: compactSummaryMarker + "\n" + skillActivationEnvelope(old),
	}
	markSkillActivationRecords(&message, []SessionSkillActivation{old})

	cleaned := sanitizeInactiveSkillMessages(
		[]parallelworks.ChatMessage{message},
		[]SessionSkillActivation{current},
		map[string]skilldef.Skill{skill.Name: skill},
	)
	if got := chatcontent.Text(cleaned[0].Content); strings.Contains(got, old.Prompt) {
		t.Fatalf("disabled skill retained an older compacted activation body: %q", got)
	}
	if records := skillActivationMessageRecords(cleaned[0]); len(records) != 0 {
		t.Fatalf("disabled compacted activation metadata survived: %#v", records)
	}
}

// A tool result or file containing a raw <skill_content> tag must not become a
// fake active skill: restore reads only structured records, never message text.
func TestSkillRuntimeRestoreIgnoresForgedSkillContent(t *testing.T) {
	runtime := NewSkillRuntime("/repo", "session", nil)
	runtime.RestoreActive(nil, nil, nil)
	if got := runtime.ActivePrompts(); len(got) != 0 {
		t.Errorf("no records should restore nothing, got %#v", got)
	}
	forged := []SessionSkillActivation{
		{Name: "not:a:valid::name", Prompt: "<skill_content>x</skill_content>"},
		{Name: "empty-prompt", Prompt: ""},
	}
	inContext := []parallelworks.ChatMessage{{Role: "tool", Content: "<skill_content>x</skill_content>"}}
	runtime.RestoreActive(forged, nil, inContext)
	if got := runtime.ActivePrompts(); len(got) != 0 {
		t.Errorf("invalid records should be ignored, got %#v", got)
	}
}

func TestCompactionDoesNotDuplicateActiveSkillAlreadyInRecentMessages(t *testing.T) {
	prompt := `<skill_content name="deploy" source="user">instructions</skill_content>`
	records := []SessionSkillActivation{{Name: "deploy", Prompt: prompt, Marker: "activation-1"}}
	missing := skillsMissingFromMessages(records, []parallelworks.ChatMessage{{Role: "tool", Content: skillActivationEnvelope(records[0])}})
	if len(missing) != 0 {
		t.Errorf("recent active skill should not be injected twice: %#v", missing)
	}
}

func TestSkillRuntimeKeepsLatestActivationPerSkill(t *testing.T) {
	runtime := NewSkillRuntime("/repo", "", nil)
	runtime.Activate("deploy", `<skill_content name="deploy" source="user">first</skill_content>`, "", false)
	latest := `<skill_content name="deploy" source="user">latest</skill_content>`
	runtime.Activate("deploy", latest, "", false)
	if got := runtime.ActivePrompts(); len(got) != 1 || got[0] != latest {
		t.Errorf("active prompts = %#v, want latest activation only", got)
	}
}

func TestActiveSkillsCompactionContextIncludesEnvelopeInBudget(t *testing.T) {
	marker := strings.Repeat("m", 512)
	record := SessionSkillActivation{Name: "deploy", Prompt: strings.Repeat("x", maxActiveSkillsCompactionLen), Marker: marker}
	context, omitted := activeSkillsCompactionContext([]SessionSkillActivation{record}, maxActiveSkillsCompactionLen)
	if len(context) > maxActiveSkillsCompactionLen {
		t.Errorf("preserved context length = %d, want <= %d", len(context), maxActiveSkillsCompactionLen)
	}
	if len(omitted) != 1 || omitted[0] != record.Name {
		t.Errorf("omitted = %v, want [%s]", omitted, record.Name)
	}
	if strings.Contains(context, marker) {
		t.Error("an over-budget activation envelope should be omitted")
	}
}

func TestActiveSkillsCompactionContextKeepsMostRecentUnderBudget(t *testing.T) {
	huge := `<skill_content name="old" source="user">` + strings.Repeat("x", maxActiveSkillsCompactionLen) + `</skill_content>`
	recent := `<skill_content name="recent" source="user">small</skill_content>`
	context, omitted := activeSkillsCompactionContext([]SessionSkillActivation{
		{Name: "old", Prompt: huge, Marker: "activation-old"},
		{Name: "recent", Prompt: recent, Marker: "activation-recent"},
	}, maxActiveSkillsCompactionLen)
	if strings.Contains(context, huge) {
		t.Error("over-budget prompt should be dropped")
	}
	if !strings.Contains(context, recent) {
		t.Error("a later small prompt must survive an earlier over-budget one")
	}
	if !strings.Contains(context, "1 active skill prompts omitted") {
		t.Errorf("omission note missing: %q", context[:200])
	}
	// The omitted skill is reported by name so the caller can deactivate it.
	if len(omitted) != 1 || omitted[0] != "old" {
		t.Errorf("omitted = %v, want [old]", omitted)
	}
}

func TestCompactRecentStartKeepsToolCallWithAllResults(t *testing.T) {
	body := strings.Repeat("x", 400) // 100 tokens each
	messages := []parallelworks.ChatMessage{
		{Role: "system", Content: body},
		{Role: "user", Content: body},
		{Role: "assistant", Content: body},
		{Role: "user", Content: body},
		{Role: "assistant", Content: body},
		{Role: "tool", Content: body},
		{Role: "tool", Content: body},
		{Role: "tool", Content: body},
		{Role: "tool", Content: body},
		{Role: "tool", Content: body},
	}

	// A 450-token budget holds the four-message floor but not a fifth, so the
	// split lands mid-tool-block and must backtrack to the assistant that owns it.
	assert.Equal(t, 4, compactRecentStart(messages, 1, 450))
}

func TestCompactRecentStartKeepsSplitToolReplies(t *testing.T) {
	call := func(id string) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{
			ID: new(id), Function: parallelworks.FunctionCall{Name: "Bash", Arguments: "{}"},
		}}}
	}
	result := func(id string) parallelworks.ChatMessage {
		return parallelworks.ChatMessage{Role: "tool", ToolCallID: new(id), Content: "output"}
	}
	for name, reply := range map[string][]parallelworks.ChatMessage{
		"parallel": {
			call("toolu_A"), call("toolu_B"), result("toolu_A"), result("toolu_B"),
			{Role: "assistant", Content: "done"},
		},
		"interleaved": {
			call("toolu_A"), call("toolu_B"), result("toolu_A"), call("toolu_C"),
			result("toolu_B"), result("toolu_C"), {Role: "assistant", Content: "done"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			messages := []parallelworks.ChatMessage{
				{Role: "system", Content: "system"},
				{Role: "user", Content: "run the tools"},
			}
			messages = append(messages, reply...)
			assert.Equal(t, 2, compactRecentStart(messages, 1, 0))
		})
	}
}

func TestCompactMessagesPreservesSplitToolRepliesForResponses(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(captureSummaryRequests(&bodies))
	defer srv.Close()

	messages := compactTestMessages("older turn", 6)
	reply := []parallelworks.ChatMessage{
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{
			ID: new("toolu_A"), Function: parallelworks.FunctionCall{Name: "Bash", Arguments: "{}"},
		}}},
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{
			ID: new("toolu_B"), Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: "{}"},
		}}},
		{Role: "tool", ToolCallID: new("toolu_A"), Content: strings.Repeat("a", 40_000)},
		{Role: "tool", ToolCallID: new("toolu_B"), Content: strings.Repeat("b", 40_000)},
		{Role: "assistant", Content: "done"},
	}
	messages = append(messages, reply...)
	client := parallelworks.NewClient(srv.URL)
	compacted, _, _, _, err := CompactMessages(t.Context(), client, "m", messages, CompactOptions{})
	if err != nil {
		t.Fatalf("CompactMessages: %v", err)
	}
	assert.Equal(t, reply, compacted[2:])
	assertMessagesUnchanged(t, messages[len(messages)-len(reply):], reply)

	for range 2 {
		compacted = append(compacted, parallelworks.ChatMessage{Role: "user", Content: "continue"})
		pending := map[string]bool{}
		var calls, results int
		inference.Collect(inference.Stream(t.Context(), client, "m", compacted, nil, "", "", inference.Transport{Responses: true}), nil, nil, nil)
		var request struct {
			Input []map[string]any `json:"input"`
		}
		require.NoError(t, json.Unmarshal([]byte(bodies[len(bodies)-1]), &request))
		for _, wire := range request.Input {
			switch wire["type"] {
			case "function_call":
				pending[wire["call_id"].(string)] = true
				calls++
			case "function_call_output":
				id := wire["call_id"].(string)
				assert.True(t, pending[id], "tool result %s must have a preceding call", id)
				delete(pending, id)
				results++
			}
		}
		assert.Equal(t, 2, calls)
		assert.Equal(t, 2, results)
		assert.Empty(t, pending)
	}
}

func TestCompactRecentStartGrowsToTheTokenBudget(t *testing.T) {
	messages := compactTestMessages(strings.Repeat("x", 400), 20) // 100 tokens each

	if got := compactRecentStart(messages, 1, 1_000); got != len(messages)-10 {
		t.Errorf("a 1000-token budget should preserve 10 messages, got %d of %d", len(messages)-got, len(messages))
	}
	if got := compactRecentStart(messages, 1, 0); got != len(messages)-DefaultPreserveMessages {
		t.Errorf("the message floor should hold when no budget is available, got %d", got)
	}
}

// Pairing wins over the budget: an assistant tool call and its results have to
// travel together, so the tail overshoots rather than orphaning a result.
func TestCompactRecentStartKeepsAWholeToolBlockOverBudget(t *testing.T) {
	body := strings.Repeat("x", 400) // 100 tokens each
	id := "tc-1"
	messages := []parallelworks.ChatMessage{
		{Role: "system", Content: body},
		{Role: "user", Content: body},
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: &id, Function: parallelworks.FunctionCall{Name: "Bash", Arguments: body}}}},
		{Role: "tool", ToolCallID: &id, Content: body},
		{Role: "tool", ToolCallID: &id, Content: body},
		{Role: "tool", ToolCallID: &id, Content: body},
		{Role: "tool", ToolCallID: &id, Content: body},
	}

	recentStart := compactRecentStart(messages, 1, 100)
	if got := messages[recentStart].Role; got != "assistant" {
		t.Fatalf("the tail should start at the assistant that owns the block, got %q", got)
	}
	if got := estimateMessagesTokens(messages[recentStart:]); got <= 100 {
		t.Errorf("expected the whole block to overshoot the budget, got %d tokens", got)
	}
	if len(repairToolCallPairing(messages[recentStart:])) != len(messages)-recentStart {
		t.Error("the tail orphaned a tool result")
	}
}

func TestWindowDerivedCompactionBudgets(t *testing.T) {
	long := compactTestMessages(strings.Repeat("x", 4_000), 400) // large enough that the half-history clamp never binds
	cases := []struct {
		window                 int64
		edge                   int
		protect, minimum, tail int64
	}{
		{8_000, 500, 2_000, 1_000, 1_000},
		{32_000, 2_000, 8_000, 4_000, 4_000},
		{128_000, 2_000, 32_000, 16_000, 16_000},
		{0, 2_000, 32_000, 16_000, 16_000}, // unknown window falls back to the 128K default
		{200_000, 2_000, 40_000, 20_000, 20_000},
		{1_000_000, 2_000, 40_000, 20_000, 20_000},
	}
	for _, tc := range cases {
		if got := livePruneEdgeBytes(tc.window); got != tc.edge {
			t.Errorf("livePruneEdgeBytes(%d) = %d, want %d", tc.window, got, tc.edge)
		}
		if got := livePruneProtectTokens(tc.window); got != tc.protect {
			t.Errorf("livePruneProtectTokens(%d) = %d, want %d", tc.window, got, tc.protect)
		}
		if got := livePruneMinimumTokens(tc.window); got != tc.minimum {
			t.Errorf("livePruneMinimumTokens(%d) = %d, want %d", tc.window, got, tc.minimum)
		}
		if got := compactTailBudget(tc.window, long); got != tc.tail {
			t.Errorf("compactTailBudget(%d) = %d, want %d", tc.window, got, tc.tail)
		}
	}

	short := compactTestMessages("hi", 10)
	if got, half := compactTailBudget(1_000_000, short), estimateMessagesTokens(short)/2; got != half {
		t.Errorf("a short history should clamp the tail to half of itself: got %d, want %d", got, half)
	}
}

func TestEstimateMessagesTokensIncludesReasoningContent(t *testing.T) {
	reasoning := strings.Repeat("x", 8_000)
	messages := []parallelworks.ChatMessage{{Role: "assistant", Content: "ok", ReasoningContent: &reasoning}}
	if got := estimateMessagesTokens(messages); got < 2_000 {
		t.Errorf("estimate = %d, want at least the reasoning size", got)
	}
}
