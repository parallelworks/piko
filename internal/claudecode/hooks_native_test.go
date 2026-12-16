package claudecode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// runNativeClaudeBash has the installed Claude Code run command with Bash once, then reply, and returns the Bash tool's result.
func runNativeClaudeBash(t *testing.T, timeout time.Duration, command string, authorize func(context.Context, ToolRequest) (Decision, error), env ...string) (string, string, error) {
	t.Helper()
	if os.Getenv("PW_TEST_CLAUDE_PROTOCOL") != "1" {
		t.Skip("set PW_TEST_CLAUDE_PROTOCOL=1 to test the installed Claude CLI with a synthetic model")
	}
	binary, err := exec.LookPath("claude")
	require.NoError(t, err)
	executable, err := os.Executable()
	require.NoError(t, err)
	var requests atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		n := requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(name string, data any) {
			encoded, _ := json.Marshal(data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, encoded)
		}
		send("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant", "model": "claude-haiku-4-5-20251001", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 10, "output_tokens": 1}}})
		reason := "end_turn"
		if n == 1 {
			reason = "tool_use"
			input, _ := json.Marshal(map[string]string{"command": command, "description": "Run the command"})
			send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "toolu_bash", "name": "Bash", "input": map[string]any{}}})
			send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		} else {
			send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
			send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "protocol-ok"}})
		}
		send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": reason, "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 10}})
		send("message_stop", map[string]any{"type": "message_stop"})
	}))
	defer model.Close()
	environment := []string{}
	for _, value := range os.Environ() {
		name, _, _ := strings.Cut(value, "=")
		if strings.HasPrefix(name, "ANTHROPIC_") || strings.HasPrefix(name, "CLAUDE_") || name == "CLAUDECODE" || strings.EqualFold(name, "NO_PROXY") || strings.EqualFold(name, "HTTP_PROXY") || strings.EqualFold(name, "HTTPS_PROXY") {
			continue
		}
		environment = append(environment, value)
	}
	environment = append(environment, "ANTHROPIC_API_KEY=pw-protocol-test-not-a-credential", "ANTHROPIC_BASE_URL="+model.URL, "CLAUDE_CONFIG_DIR="+t.TempDir(), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "PW_CLAUDE_LIVE_HOOK=1")
	workspace := t.TempDir()
	cfg := Config{Policy: allowClaude, Binary: binary, Workspace: workspace, Model: "haiku", SessionID: uuid.NewString(), Env: append(environment, env...), Tools: []string{"Bash"},
		HookCommand: "'" + strings.ReplaceAll(executable, "'", "'\\''") + "' -test.run=TestHookSubprocess", Authorize: authorize}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	result := ""
	err = runCLI(ctx, cfg, "Run the command then reply.", func(e Event) error {
		for _, block := range e.Message.Content {
			if e.Type == "user" && block.Type == "tool_result" && block.ToolUseID == "toolu_bash" {
				result = string(block.Content)
			}
		}
		return nil
	})
	return workspace, result, err
}

func TestNativeClaudeRefusesAToolWhenItsHookCannotReachPW(t *testing.T) {
	var approvals atomic.Int32
	workspace, result, err := runNativeClaudeBash(t, time.Minute, "touch should-not-exist", func(_ context.Context, request ToolRequest) (Decision, error) {
		if approvals.Add(1) == 1 {
			// The hook's connection drops, as it does when PW's host is gone.
			panic(http.ErrAbortHandler)
		}
		return Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
	})
	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(workspace, "should-not-exist"))
	require.Contains(t, result, "PreToolUse:Bash hook error")
	require.EqualValues(t, 1, approvals.Load(), "Claude Code asked again after the hook failed, so the failure did not refuse the call")
}

func TestNativeClaudeReachesPWPastAProxy(t *testing.T) {
	var mu sync.Mutex
	var proxied []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		proxied = append(proxied, r.Method+" "+r.Host+r.URL.Path)
		mu.Unlock()
		http.Error(w, "this proxy reaches nothing", http.StatusBadGateway)
	}))
	defer proxy.Close()
	workspace, result, err := runNativeClaudeBash(t, time.Minute, "printf ran > marker", func(_ context.Context, request ToolRequest) (Decision, error) {
		return Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
	}, "HTTP_PROXY="+proxy.URL, "HTTPS_PROXY="+proxy.URL, "http_proxy="+proxy.URL, "https_proxy="+proxy.URL)
	require.NoError(t, err)
	require.NotContains(t, result, "hook error")
	require.FileExists(t, filepath.Join(workspace, "marker"))
	mu.Lock()
	defer mu.Unlock()
	for _, request := range proxied {
		require.NotContains(t, request, "127.0.0.1", "Claude Code sent a request for PW's host through the proxy")
	}
}

func TestNativeClaudeDecidesAnApprovalHeldPastFiveMinutes(t *testing.T) {
	if os.Getenv("PW_TEST_CLAUDE_HELD_APPROVAL") != "1" {
		t.Skip("set PW_TEST_CLAUDE_HELD_APPROVAL=1 to hold an approval past Node's five-minute request timeout")
	}
	const held = 330 * time.Second
	started := time.Now()
	workspace, result, err := runNativeClaudeBash(t, held+2*time.Minute, "printf approved > marker", func(ctx context.Context, request ToolRequest) (Decision, error) {
		select {
		case <-time.After(held):
		case <-ctx.Done():
			return Decision{}, ctx.Err()
		}
		return Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
	})
	require.NoError(t, err)
	require.NotContains(t, result, "hook error")
	data, err := os.ReadFile(filepath.Join(workspace, "marker"))
	require.NoError(t, err)
	require.Equal(t, "approved", string(data))
	require.GreaterOrEqual(t, time.Since(started), held)
}
