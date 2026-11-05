package claudecode

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeClaudeCompletion(t *testing.T) {
	if os.Getenv("PW_TEST_CLAUDE_PROTOCOL") != "1" {
		t.Skip("set PW_TEST_CLAUDE_PROTOCOL=1 to test the installed Claude CLI with a synthetic model")
	}
	binary, err := exec.LookPath("claude")
	require.NoError(t, err)
	var requests atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			_, _ = io.WriteString(w, `{"input_tokens":10}`)
			return
		}
		n := requests.Add(1)
		var request struct {
			Tools    []any           `json:"tools"`
			Messages json.RawMessage `json:"messages"`
			System   json.RawMessage `json:"system"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		assert.Empty(t, request.Tools)
		assert.Contains(t, string(request.Messages), "isolated-helper-prompt")
		if n == 1 {
			assert.Contains(t, string(request.System), "isolated-helper-policy")
		}
		assert.NotContains(t, string(request.Messages), "workspace-memory-must-not-load")
		assert.NotContains(t, string(request.System), "workspace-memory-must-not-load")
		nativeHistoryReply(w, "msg_helper")
	}))
	defer model.Close()
	var environment []string
	for _, value := range os.Environ() {
		name, _, _ := strings.Cut(value, "=")
		if strings.HasPrefix(name, "ANTHROPIC_") || strings.HasPrefix(name, "CLAUDE_") || name == "CLAUDECODE" {
			continue
		}
		environment = append(environment, value)
	}
	profile := t.TempDir()
	environment = append(environment, "ANTHROPIC_API_KEY=pw-completion-test-not-a-credential", "ANTHROPIC_BASE_URL="+model.URL, "CLAUDE_CONFIG_DIR="+profile, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	workspace := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(workspace, ".claude"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "CLAUDE.md"), []byte("workspace-memory-must-not-load"), 0600))
	hookMarker := filepath.Join(workspace, "hook-ran")
	settings, err := json.Marshal(map[string]any{"hooks": map[string]any{"UserPromptSubmit": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "touch '" + hookMarker + "'"}}}}}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(workspace, ".claude", "settings.json"), settings, 0600))
	for _, policy := range []string{"isolated-helper-policy", ""} {
		var output string
		err = runCompletion(ctx, Config{Policy: allowClaude, Binary: binary, Workspace: workspace, Env: environment, Model: "haiku", SystemPrompt: policy}, "isolated-helper-prompt", func(event Event) error {
			if event.Type == "result" {
				output = event.Result
			}
			return nil
		})
		require.NoError(t, err)
		require.Equal(t, "remembered", output)
	}
	require.EqualValues(t, 2, requests.Load())
	_, err = os.Stat(hookMarker)
	require.True(t, os.IsNotExist(err))
	transcripts, err := filepath.Glob(filepath.Join(profile, "projects", "*", "*.jsonl"))
	require.NoError(t, err)
	require.Empty(t, transcripts)
}
