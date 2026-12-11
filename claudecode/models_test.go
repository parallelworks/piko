package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
)

func runModelDiscoverySubprocess(t *testing.T, scenario string, flag func(string) string) {
	if flag("--tools") != "" || flag("--mcp-config") != `{"mcpServers":{}}` || !strings.Contains(flag("--settings"), `"disableAllHooks":true`) {
		os.Exit(14)
	}
	var request struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype string `json:"subtype"`
		} `json:"request"`
	}
	if json.NewDecoder(os.Stdin).Decode(&request) != nil || request.Type != "control_request" || request.Request.Subtype != "initialize" {
		os.Exit(15)
	}
	if strings.HasPrefix(scenario, "usage-") {
		runUsageSubprocess(t, scenario, request.RequestID)
		return
	}
	if strings.HasPrefix(scenario, "context-") {
		runContextSubprocess(scenario, request.RequestID, flag)
		return
	}
	if scenario == "cancel" {
		ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt)
		defer stop()
		if err := os.WriteFile(os.Getenv("PW_CLAUDE_MODEL_READY"), []byte("ready"), 0600); err != nil {
			os.Exit(16)
		}
		fmt.Println(`{"type":"probe_ready"}`)
		<-ctx.Done()
		return
	}
	if scenario == "malformed" {
		fmt.Println(`not json`)
		return
	}
	if scenario == "exit" {
		fmt.Fprint(os.Stderr, strings.Repeat("x", 9000))
		return
	}
	models := []ModelInfo{{Value: "default", DisplayName: "Default (recommended)", ResolvedModel: "claude-opus-test"}, {Value: "claude-sonnet-test", DisplayName: "Sonnet test", SupportsEffort: true, SupportedEffortLevels: []string{"low", "high"}}}
	if scenario == "missing-models" {
		models = nil
	}
	if scenario == "invalid-model" {
		models[0].Value = ""
	}
	if scenario == "no-response" {
		return
	}
	response := map[string]any{"subtype": "success", "request_id": request.RequestID, "response": map[string]any{"models": models}}
	if scenario == "error" {
		response = map[string]any{"subtype": "error", "request_id": request.RequestID, "error": "unsupported initialize"}
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": "another-request"}})
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "control_response", "response": response})
	// Keep input open as the real CLI does: discovery must stop the process itself.
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func TestDiscoverModels(t *testing.T) {
	for _, scenario := range []string{"success", "api-key", "error", "missing-models", "invalid-model", "no-response", "malformed", "exit"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := fakeConfig(t, scenario)
			models, err := DiscoverModels(t.Context(), cfg)
			if scenario != "success" {
				if err == nil {
					t.Fatal("accepted an unavailable or invalid catalog")
				}
				if len(err.Error()) > 8500 {
					t.Fatalf("diagnostics exceeded cap: %d", len(err.Error()))
				}
				return
			}
			if err != nil || len(models) != 2 || models[1].DisplayName != "Sonnet test" || len(models[1].SupportedEffortLevels) != 2 {
				t.Fatalf("models=%+v error=%v", models, err)
			}
		})
	}
}

func TestNativeClaudeModels(t *testing.T) {
	if os.Getenv("PW_TEST_CLAUDE_METADATA") != "1" {
		t.Skip("set PW_TEST_CLAUDE_METADATA=1 to query a signed-in Claude account without inference")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	models, err := DiscoverModels(t.Context(), Config{Policy: allowClaude, Binary: binary})
	if err != nil {
		t.Fatal(err)
	}
	if len(models) == 0 {
		t.Fatal("Claude returned no models")
	}
	t.Logf("Claude returned %d model choices without an inference prompt", len(models))
	for _, model := range models {
		if model.Value == "" || model.DisplayName == "" {
			t.Fatalf("incomplete model: %+v", model)
		}
	}
}

func TestDiscoverModelsCancellation(t *testing.T) {
	assertMetadataCancellation(t, "cancel", func(ctx context.Context, cfg Config) error { _, err := DiscoverModels(ctx, cfg); return err })
}

func assertMetadataCancellation(t *testing.T, scenario string, query func(context.Context, Config) error) {
	t.Helper()
	cfg := fakeConfig(t, scenario)
	ready := filepath.Join(t.TempDir(), "ready")
	cfg.Env = append(cfg.Env, "PW_CLAUDE_MODEL_READY="+ready)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- query(ctx, cfg) }()
	testwait.Within(t, 5*time.Second, "the discovery subprocess to initialize", func() bool {
		_, err := os.Stat(ready)
		return err == nil
	})
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error=%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("discovery did not stop on cancellation")
	}
}
