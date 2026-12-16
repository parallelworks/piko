package claudecode

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func runContextSubprocess(scenario, initializeID string, flag func(string) string) {
	if flag("--model") != "opus" {
		os.Exit(19)
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": initializeID, "response": map[string]any{}}})
	var query struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype string `json:"subtype"`
		} `json:"request"`
	}
	if json.NewDecoder(os.Stdin).Decode(&query) != nil || query.Type != "control_request" || query.Request.Subtype != "get_context_usage" {
		os.Exit(17)
	}
	response := map[string]any{"subtype": "success", "request_id": query.RequestID, "response": json.RawMessage(`{"maxTokens":1000000,"rawMaxTokens":1000000,"model":"claude-opus-test"}`)}
	switch scenario {
	case "context-old":
		response = map[string]any{"subtype": "error", "request_id": query.RequestID, "error": "unsupported get_context_usage"}
	case "context-missing":
		response["response"] = json.RawMessage(`{"model":"claude-opus-test"}`)
	case "context-malformed":
		response["response"] = json.RawMessage(`{"maxTokens":"changed-shape"}`)
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "control_response", "response": response})
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func TestContextWindow(t *testing.T) {
	for _, scenario := range []string{"context-success", "context-old", "context-missing", "context-malformed"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := fakeConfig(t, scenario)
			cfg.Model = "opus"
			window, err := ContextWindow(t.Context(), cfg)
			if scenario != "context-success" {
				if err == nil {
					t.Fatalf("accepted an unsupported context response as window %d", window)
				}
				return
			}
			if err != nil || window != 1_000_000 {
				t.Fatalf("window=%d error=%v", window, err)
			}
		})
	}
}

func TestContextWindowCacheFollowsAccountAndRuntime(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	bin := filepath.Join(home, "bin")
	versions := filepath.Join(home, "versions")
	require.NoError(t, os.MkdirAll(bin, 0700))
	require.NoError(t, os.MkdirAll(versions, 0700))
	install := func(version string) {
		target := filepath.Join(versions, version)
		require.NoError(t, os.WriteFile(target, []byte("#!/bin/sh\n# "+version+"\n"), 0700))
		_ = os.Remove(filepath.Join(bin, "claude"))
		require.NoError(t, os.Symlink(target, filepath.Join(bin, "claude")))
	}
	t.Setenv("PATH", bin)
	install("2.1.0")

	require.Zero(t, CachedContextWindow("default", "opus"))
	require.NoError(t, RecordContextWindow("default", "opus", 1_000_000))
	require.NoError(t, RecordContextWindow("work", "opus", 200_000))
	require.EqualValues(t, 1_000_000, CachedContextWindow("", "opus"), "the default account's window was not kept")
	require.EqualValues(t, 200_000, CachedContextWindow("work", "opus"))
	require.Zero(t, CachedContextWindow("default", "sonnet"))

	install("2.2.0")
	require.Zero(t, CachedContextWindow("default", "opus"), "a window from an older Claude Code survived an upgrade")
}

func TestNativeClaudeContextWindow(t *testing.T) {
	if os.Getenv("PW_TEST_CLAUDE_METADATA") != "1" {
		t.Skip("set PW_TEST_CLAUDE_METADATA=1 to read a signed-in Claude model's context window without inference")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	window, err := ContextWindow(t.Context(), Config{Policy: allowClaude, Binary: binary, Model: "opus"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Claude reported a %d-token window for opus in %s", window, time.Since(started).Round(time.Millisecond))
}
