package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"testing"
)

func runUsageSubprocess(t *testing.T, scenario, initializeID string) {
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": initializeID, "response": map[string]any{}}})
	var query struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype string `json:"subtype"`
			Skip    bool   `json:"skip_behaviors"`
		} `json:"request"`
	}
	if json.NewDecoder(os.Stdin).Decode(&query) != nil || query.Type != "control_request" || query.Request.Subtype != "get_usage" || !query.Request.Skip {
		os.Exit(17)
	}
	if scenario == "usage-old" {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": query.RequestID, "error": "unsupported get_usage"}})
		return
	}
	if scenario == "usage-no-response" {
		return
	}
	if scenario == "usage-cancel" {
		ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt)
		defer stop()
		if err := os.WriteFile(os.Getenv("PW_CLAUDE_MODEL_READY"), []byte("ready"), 0600); err != nil {
			os.Exit(18)
		}
		<-ctx.Done()
		return
	}
	data := `{"subscription_type":"max","rate_limits_available":true,"rate_limits":{"limits":[{"kind":"session","group":"session","percent":0,"resets_at":"2026-10-29T02:00:00.219648+00:00"},{"kind":"weekly_all","group":"weekly","percent":99,"resets_at":"2026-10-30T17:00:00Z"}]}}`
	switch scenario {
	case "usage-legacy":
		data = `{"subscription_type":"max","rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":0,"resets_at":"2026-10-29T02:00:00Z"},"seven_day":{"utilization":99,"resets_at":"2026-10-30T17:00:00Z"}}}`
	case "usage-unavailable":
		data = `{"rate_limits_available":false,"rate_limits":null}`
	case "usage-missing":
		data = `{}`
	case "usage-null":
		data = `{"rate_limits_available":true,"rate_limits":null}`
	case "usage-malformed":
		data = `{"rate_limits_available":"changed-shape"}`
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": "unrelated", "response": map[string]any{}}})
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": query.RequestID, "response": json.RawMessage(data)}})
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func TestGetUsage(t *testing.T) {
	for _, scenario := range []string{"usage-success", "usage-legacy", "usage-old", "usage-unavailable", "usage-missing", "usage-null", "usage-malformed", "usage-no-response", "api-key"} {
		t.Run(scenario, func(t *testing.T) {
			info, err := GetUsage(t.Context(), fakeConfig(t, scenario))
			if scenario != "usage-success" && scenario != "usage-legacy" {
				if err == nil {
					t.Fatal("accepted unavailable or unsupported usage")
				}
				if errors.Is(err, ErrNoUsageLimits) != (scenario == "usage-null") {
					t.Fatalf("no-limits answer and failure mixed up: %v", err)
				}
				if scenario == "usage-old" && !strings.Contains(err.Error(), "update Claude Code") {
					t.Fatalf("unsupported CLI error=%v", err)
				}
				return
			}
			if err != nil || info.RateLimits == nil || info.RateLimitsAvailable == nil || !*info.RateLimitsAvailable {
				t.Fatalf("usage=%+v error=%v", info, err)
			}
			if scenario == "usage-success" && (len(info.RateLimits.Limits) != 2 || info.RateLimits.Limits[0].Percent == nil || *info.RateLimits.Limits[0].Percent != 0) {
				t.Fatalf("zero usage was lost: %+v", info.RateLimits)
			}
		})
	}
}

func TestNativeClaudeUsage(t *testing.T) {
	if os.Getenv("PW_TEST_CLAUDE_METADATA") != "1" {
		t.Skip("set PW_TEST_CLAUDE_METADATA=1 to read signed-in Claude usage without inference")
	}
	info, err := GetUsage(t.Context(), Config{Policy: allowClaude})
	if err != nil {
		t.Fatal(err)
	}
	if info.RateLimits == nil {
		t.Fatal("runtime did not return subscription limits")
	}
	t.Log("Claude returned subscription limits without an inference prompt")
}

func TestGetUsageCancellation(t *testing.T) {
	assertMetadataCancellation(t, "usage-cancel", func(ctx context.Context, cfg Config) error { _, err := GetUsage(ctx, cfg); return err })
}
