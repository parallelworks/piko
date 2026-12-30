package piko

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/fakeclaude"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/assert"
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
	a.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer { return approval.Answer{Allowed: true} }, nil, nil)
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

// claudeHookWaits reports whether piko holds one of Claude Code's hooks until the stream catches up. Only the goroutines show it: the hook's handler stands at a select of this package's own. If the wait moves to another package, the names here have to follow it.
func claudeHookWaits() bool {
	var stacks strings.Builder
	_ = pprof.Lookup("goroutine").WriteTo(&stacks, 2)
	for stack := range strings.SplitSeq(stacks.String(), "\n\n") {
		state, calls, _ := strings.Cut(stack, "\n")
		innermost, _, _ := strings.Cut(calls, "\n")
		if strings.Contains(state, "[select") && strings.Contains(innermost, "/internal/piko.") && strings.Contains(calls, "/internal/claudecode.newSessionPermissionHost") {
			return true
		}
	}
	return false
}

// A hook of Claude Code's can reach piko before the stream delivers the calls, results or reply it refers to. The turn goes as it does when the stream comes first.
func TestClaudeHooksThatOvertakeTheStream(t *testing.T) {
	for _, event := range []string{"PreToolUse", "PostToolBatch", "Stop"} {
		t.Run(event, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			testhome.WriteFile(t, filepath.Join(a.workspace, "a.txt"), "alpha-marker")
			testhome.WriteFile(t, filepath.Join(a.workspace, "b.txt"), "beta-marker")
			dir, gate := t.TempDir(), t.TempDir()
			exchangeLog, stopInput := filepath.Join(dir, "exchanges.jsonl"), filepath.Join(dir, "stop.json")
			t.Setenv("PW_CLAUDE_HOOK_FIRST", event)
			t.Setenv("PW_CLAUDE_HOOK_FIRST_GATE", gate)
			t.Setenv("PW_CLAUDE_EXCHANGE_LOG", exchangeLog)
			t.Setenv("PW_CLAUDE_SHARED_ONCE", filepath.Join(dir, "called"))
			t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"ReadFile","input":{"path":"a.txt"}},{"name":"ReadFile","input":{"path":"b.txt"}}]`)
			// The batch hook's context goes out in a request of its own, which carries piko's record of the batch.
			attachUserHooks(t, a, map[hooks.Event]string{
				hooks.PostToolBatch: `echo '{"hookSpecificOutput":{"hookEventName":"PostToolBatch","additionalContext":"batch-feedback-marker"}}'`,
				hooks.Stop:          fmt.Sprintf("cat > %q", stopInput),
			})
			type outcome struct {
				reply string
				err   error
			}
			turn := make(chan outcome, 1)
			go func() {
				reply, err := a.RunTurn(t.Context(), "read both files")
				turn <- outcome{reply, err}
			}()

			var got outcome
			waited := false
			testwait.Within(t, 30*time.Second, "the hook to wait or the turn to end", func() bool {
				select {
				case got = <-turn:
					return true
				default:
					// Another hook can wait too, when piko is slow to read the stream.
					_, err := os.Stat(filepath.Join(gate, "started"))
					waited = err == nil && claudeHookWaits()
					return waited
				}
			})
			if waited {
				testhome.WriteFile(t, filepath.Join(gate, "release"), "")
				got = <-turn
			}

			require.NoError(t, got.err)
			exchanges := readClaudeExchangeLog(t, exchangeLog)
			require.Len(t, exchanges, 2)
			assert.Contains(t, string(exchanges[1].Input), "batch-feedback-marker")
			var results []string
			for _, block := range lastClaudeTranscriptMessage(t, exchanges[1].Resume) {
				results = append(results, block.Type+" "+block.Text+string(block.Content))
			}
			if assert.Len(t, results, 2, "the request after the batch should end on its two results") {
				assert.Regexp(t, "^tool_result .*alpha-marker", results[0])
				assert.Regexp(t, "^tool_result .*beta-marker", results[1])
			}
			heard, err := os.ReadFile(stopInput)
			require.NoError(t, err)
			var stop struct {
				LastMessage string `json:"last_assistant_message"`
			}
			require.NoError(t, json.Unmarshal(heard, &stop))
			assert.Equal(t, got.reply, stop.LastMessage, "the Stop hook should hear the reply")
			assert.True(t, waited, "the hook should wait for the stream")
		})
	}
}

// lastClaudeTranscriptMessage is the last message of a conversation piko hands to Claude Code.
func lastClaudeTranscriptMessage(t *testing.T, path string) []claudecode.Block {
	t.Helper()
	transcript, err := os.ReadFile(path)
	require.NoError(t, err)
	var last []claudecode.Block
	for line := range strings.Lines(string(transcript)) {
		var record struct {
			Message struct {
				Content []claudecode.Block `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &record) == nil {
			last = record.Message.Content
		}
	}
	return last
}
