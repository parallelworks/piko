package piko

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/fakeclaude"
	"github.com/stretchr/testify/require"
)

// claudeHookTurn runs one turn whose Claude Code calls Bash with command, and returns the hook each event took and the tool's result.
func claudeHookTurn(t *testing.T, a *Agent, command string) (map[string]string, string, error) {
	t.Helper()
	policies := filepath.Join(t.TempDir(), "settings.jsonl")
	t.Setenv("PW_CLAUDE_POLICY_LOG", policies)
	input, err := json.Marshal(map[string]string{"command": command})
	require.NoError(t, err)
	calls, err := json.Marshal([]fakeclaude.Call{{Name: "Bash", Input: input}})
	require.NoError(t, err)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", string(calls))
	a.SetInteractiveCallbacks(func(context.Context, string, string, string) ConfirmResult { return ConfirmResult{Allowed: true} }, nil, nil)
	before := len(a.snapshotMessages())
	_, turnErr := a.RunTurn(t.Context(), "run the command")
	result := ""
	for _, message := range a.snapshotMessages()[before:] {
		if message.Role == "tool" {
			result = chatcontent.Text(message.Content)
		}
	}
	file, err := os.Open(policies)
	require.NoError(t, err)
	defer file.Close()
	types := map[string]string{}
	for scanner := bufio.NewScanner(file); scanner.Scan(); {
		var settings struct {
			Hooks map[string][]struct {
				Hooks []struct {
					Type string `json:"type"`
				} `json:"hooks"`
			} `json:"hooks"`
		}
		require.NoError(t, json.Unmarshal(scanner.Bytes(), &settings))
		if len(settings.Hooks) == 0 {
			continue
		}
		clear(types)
		for event, groups := range settings.Hooks {
			types[event] = groups[0].Hooks[0].Type
		}
	}
	return types, result, turnErr
}

func claudeHookModes() map[string]string {
	return map[string]string{"http": fakeclaude.Version, "command": "2.1.294"}
}

func TestClaudeToolCallsTakeTheirHooksOverHTTPWhenClaudeCodeCan(t *testing.T) {
	for mode, version := range claudeHookModes() {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("PW_CLAUDE_VERSION", version)
			a, _ := claudeCompletionAgent(t)
			types, result, err := claudeHookTurn(t, a, "printf ran > marker")
			require.NoError(t, err)
			require.Equal(t, map[string]string{"SessionStart": "command", "Stop": "command", "PreToolUse": mode, "PostToolUse": mode, "PostToolUseFailure": mode, "PostToolBatch": mode}, types)
			require.NotContains(t, result, "hook error")
			data, err := os.ReadFile(filepath.Join(a.workspace, "marker"))
			require.NoError(t, err)
			require.Equal(t, "ran", string(data))
		})
	}
}

func TestClaudeRefusesAToolCallWhenThePermissionHostIsUnreachable(t *testing.T) {
	for mode, version := range claudeHookModes() {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("PW_CLAUDE_VERSION", version)
			t.Setenv("PW_CLAUDE_HOOK_DOWN", "PreToolUse")
			a, _ := claudeCompletionAgent(t)
			_, result, err := claudeHookTurn(t, a, "touch marker")
			require.NoError(t, err)
			require.NoFileExists(t, filepath.Join(a.workspace, "marker"))
			require.Contains(t, result, "PreToolUse hook error")
			if mode == "http" {
				require.Contains(t, result, `blocking because onFailure is "block"`)
			}
		})
	}
}

func TestClaudeFallsBackToCommandHooksWhenItsSettingsRefuseTheHookURL(t *testing.T) {
	t.Setenv("PW_CLAUDE_MANAGED_HOOK_URLS", `["https://hooks.example.com/*"]`)
	a, _ := claudeCompletionAgent(t)
	var notices []string
	a.onNotice = func(notice string) { notices = append(notices, notice) }
	types, result, err := claudeHookTurn(t, a, "touch marker")
	require.ErrorIs(t, err, claudecode.ErrHookURLRefused)
	require.Equal(t, "http", types["PreToolUse"])
	require.Contains(t, result, "does not match any pattern in allowedHttpHookUrls")
	require.NoFileExists(t, filepath.Join(a.workspace, "marker"))
	require.Len(t, notices, 1)
	require.Equal(t, 1, strings.Count(strings.TrimSpace(notices[0]), "\n")+1, "the notice is one line: %q", notices[0])
	require.Contains(t, notices[0], "allowedHttpHookUrls")

	types, _, err = claudeHookTurn(t, a, "touch marker")
	require.NoError(t, err)
	require.Equal(t, "command", types["PreToolUse"])
	require.FileExists(t, filepath.Join(a.workspace, "marker"))
}
