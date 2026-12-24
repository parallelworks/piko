package piko

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/stretchr/testify/require"
)

func promptLifecycleEnv(t *testing.T, backend, script, config string) (*hookTestEnv, string) {
	t.Helper()
	env := scriptedEnv(t, permissions.ModeAcceptEdits, script, config, sseText("answer"))
	env.agent.sessionId = NewSessionId()
	env.agent.skillRuntime.SetSessionID(env.agent.sessionId)
	suppressAutoName(env.agent)
	t.Cleanup(func() { env.agent.Close(t.Context()) })
	input := filepath.Join(t.TempDir(), "input.json")
	if backend == "claude" {
		installClaudeTestBinary(t)
		env.agent.SetModel("claude-code/sonnet")
		t.Setenv("PW_CLAUDE_INPUT_LOG", input)
	}
	return env, input
}

func pendingTestSkill(t *testing.T, agent *Agent) (skilldef.Skill, string) {
	t.Helper()
	skill := skilldef.Skill{Name: "deploy", Description: "deploy safely", UserInvocable: true, Body: "Deploy $ARGUMENTS", Dir: skilldef.CanonicalDir(t.TempDir()), ContentHash: "hash", Source: skilldef.SourceUser, AllowedTools: []string{"Bash(git status:*)"}}
	require.NoError(t, os.WriteFile(filepath.Join(skill.Dir, "reference.md"), []byte("reference"), 0600))
	agent.replaceSkillState(map[string]skilldef.Skill{skill.Name: skill}, nil, nil, agent.workspace)
	agent.rebuildTools()
	prompt, ok := agent.ResolveSkill(t.Context(), skill.Name, "preview")
	require.True(t, ok)
	require.True(t, agent.skillRuntime.IsActive(skill.Name))
	require.False(t, agent.engine.Decide("Bash", json.RawMessage(`{"command":"git status"}`)).NeedsConfirm)
	return skill, prompt
}

func TestPromptHooksRollbackPendingSkills(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		for _, event := range []string{"UserPromptExpansion", "UserPromptSubmit"} {
			t.Run(backend+"/"+event, func(t *testing.T) {
				env, input := promptLifecycleEnv(t, backend, `echo "blocked for testing" >&2; exit 2`, `{"`+event+`":[{"hooks":[{"command":"SCRIPT"}]}]}`)
				skill, prompt := pendingTestSkill(t, env.agent)
				_, err := env.agent.RunTurn(t.Context(), prompt)
				_, blocked := errors.AsType[promptBlockedError](err)
				require.True(t, blocked, "%v", err)
				require.True(t, env.agent.promptDropped)
				require.False(t, env.agent.skillRuntime.IsActive(skill.Name))
				require.False(t, env.agent.skillRuntime.AllowsResourceRead(filepath.Join(skill.Dir, "reference.md")))
				require.True(t, env.agent.engine.Decide("Bash", json.RawMessage(`{"command":"git status"}`)).NeedsConfirm)
				require.Empty(t, env.agent.snapshotMessages())
				require.Empty(t, *env.requests)
				_, err = os.Stat(input)
				require.ErrorIs(t, err, os.ErrNotExist)
				_, messages, activations, err := LoadSession(env.agent.sessionId)
				require.True(t, err == nil || errors.Is(err, os.ErrNotExist), "%v", err)
				require.Empty(t, messages)
				require.Empty(t, activations)
			})
		}
	}
}

func TestSessionNamingFollowsPromptHooks(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend+"/blocked", func(t *testing.T) {
			env, _ := promptLifecycleEnv(t, backend, `echo "blocked for testing" >&2; exit 2`, `{"UserPromptSubmit":[{"hooks":[{"command":"SCRIPT"}]}]}`)
			env.agent.resetLabels()
			_, err := env.agent.RunTurn(t.Context(), "summarize the confidential merger terms")
			_, blocked := errors.AsType[promptBlockedError](err)
			require.True(t, blocked, "%v", err)
			require.False(t, namingAttempted(env.agent))
			env.agent.naming.Wait()
			require.Empty(t, autoNameOf(env.agent))
			require.Empty(t, *env.requests)
		})
	}
	t.Run("native/rewritten", func(t *testing.T) {
		env, _ := promptLifecycleEnv(t, "native", `echo '{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","updatedInput":{"prompt":"summarize the redacted terms"}}}'`, `{"UserPromptSubmit":[{"hooks":[{"command":"SCRIPT"}]}]}`)
		env.agent.resetLabels()
		_, err := env.agent.RunTurn(t.Context(), "summarize the confidential merger terms")
		require.NoError(t, err)
		require.True(t, namingAttempted(env.agent))
		env.agent.naming.Wait()
		var naming []string
		for _, body := range *env.requests {
			if strings.Contains(body, namingMarker) {
				naming = append(naming, body)
			}
		}
		require.Len(t, naming, 1)
		require.Contains(t, naming[0], "summarize the redacted terms")
		require.NotContains(t, naming[0], "confidential merger")
	})
}

func TestClaudePolicyRefusalRunsNoPromptHooks(t *testing.T) {
	env, input := promptLifecycleEnv(t, "claude", `touch "$PW_PROJECT_DIR/hook-ran"`, `{"UserPromptExpansion":[{"hooks":[{"command":"SCRIPT"}]}],"UserPromptSubmit":[{"hooks":[{"command":"SCRIPT"}]}]}`)
	env.agent.clientMu.Lock()
	env.agent.client = orgSettingsServer(t, http.StatusOK, `{"settings":{"disableClaudeCode":true}}`)
	env.agent.clientMu.Unlock()
	skill, prompt := pendingTestSkill(t, env.agent)
	env.agent.queueModeNotice(permissions.ModePlan)
	_, err := env.agent.RunTurn(t.Context(), prompt)
	require.Error(t, err)
	require.True(t, env.agent.promptDropped)
	require.False(t, env.agent.skillRuntime.IsActive(skill.Name))
	_, pending := env.agent.takePendingCommand()
	require.False(t, pending)
	require.NotEmpty(t, env.agent.drainModeNotice())
	_, err = os.Stat(filepath.Join(env.ws, "hook-ran"))
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(input)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestSkillInvocationWithFileReferenceRestoresOnResume(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			env, _ := promptLifecycleEnv(t, backend, `exit 0`, `{}`)
			require.NoError(t, os.WriteFile(filepath.Join(env.ws, "notes.txt"), []byte("referenced notes"), 0600))
			skill := skilldef.Skill{Name: "deploy", Description: "deploy safely", UserInvocable: true, Body: "Deploy $ARGUMENTS", Dir: skilldef.CanonicalDir(t.TempDir()), ContentHash: "hash", Source: skilldef.SourceUser}
			env.agent.replaceSkillState(map[string]skilldef.Skill{skill.Name: skill}, nil, nil, env.agent.workspace)
			prompt, ok := env.agent.ResolveSkill(t.Context(), skill.Name, "@notes.txt")
			require.True(t, ok)
			_, err := env.agent.RunTurn(t.Context(), prompt)
			require.NoError(t, err)
			_, messages, activations, err := LoadSession(env.agent.sessionId)
			require.NoError(t, err)
			require.Len(t, activations, 1)
			require.Contains(t, chatcontent.Text(messages[0].Content), "referenced notes")
			require.True(t, messageHasSkillActivation(messages[0], activations[0]))
			restored := NewSkillRuntime(env.ws, env.agent.sessionId, nil)
			restored.RestoreActive(activations, env.agent.skillsSnapshot(), messages)
			require.True(t, restored.IsActive(skill.Name))
		})
	}
}

func TestPromptExpansionRunsBeforeSubmit(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			script := `payload=$(cat); printf '%s\n' "$payload" >> "$PW_PROJECT_DIR/prompts.jsonl"; if printf '%s' "$payload" | grep -q UserPromptExpansion; then echo '{"hookSpecificOutput":{"updatedInput":{"prompt":"rewritten directive"},"additionalContext":"expansion context"}}'; fi`
			env, _ := promptLifecycleEnv(t, backend, script, `{"UserPromptExpansion":[{"hooks":[{"command":"SCRIPT"}]}],"UserPromptSubmit":[{"hooks":[{"command":"SCRIPT"}]}]}`)
			env.agent.replaceSkillState(nil, map[string]skilldef.Command{"inspect": {Name: "inspect", Body: "inspect $ARGUMENTS", Source: skilldef.SourceUser}}, nil, env.ws)
			prompt, ok := env.agent.ResolveCustomCommand(t.Context(), "inspect", "current branch")
			require.True(t, ok)
			_, err := env.agent.RunTurn(t.Context(), prompt)
			require.NoError(t, err)
			data, err := os.ReadFile(filepath.Join(env.ws, "prompts.jsonl"))
			require.NoError(t, err)
			decoder := json.NewDecoder(strings.NewReader(string(data)))
			var expansion, submit map[string]any
			require.NoError(t, decoder.Decode(&expansion))
			require.NoError(t, decoder.Decode(&submit))
			require.False(t, decoder.More())
			require.Equal(t, "UserPromptExpansion", expansion["hook_event_name"])
			require.Equal(t, "inspect", expansion["command_name"])
			require.Equal(t, "current branch", expansion["command_args"])
			require.Contains(t, expansion["prompt"], "inspect current branch")
			require.Equal(t, "UserPromptSubmit", submit["hook_event_name"])
			require.Equal(t, "rewritten directive", submit["prompt"])
			require.Contains(t, chatcontent.Text(env.agent.snapshotMessages()[0].Content), "expansion context")
		})
	}
}

func TestPromptHookRewriteDropsSkillAuthorityAndExpandsReferences(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			env, input := promptLifecycleEnv(t, backend, `echo '{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","updatedInput":{"prompt":"inspect @replacement.txt"},"additionalContext":"rewrite context"}}'`, `{"UserPromptSubmit":[{"hooks":[{"command":"SCRIPT"}]}]}`)
			require.NoError(t, os.WriteFile(filepath.Join(env.ws, "replacement.txt"), []byte("reference content"), 0600))
			skill, prompt := pendingTestSkill(t, env.agent)
			_, err := env.agent.RunTurn(t.Context(), prompt)
			require.NoError(t, err)
			require.False(t, env.agent.skillRuntime.IsActive(skill.Name))
			require.True(t, env.agent.engine.Decide("Bash", json.RawMessage(`{"command":"git status"}`)).NeedsConfirm)
			messages := env.agent.snapshotMessages()
			require.NotEmpty(t, messages)
			require.Contains(t, chatcontent.Text(messages[0].Content), "reference content")
			require.Contains(t, chatcontent.Text(messages[0].Content), "rewrite context")
			require.Empty(t, skillActivationMessageMarker(messages[0]))
			if backend == "claude" {
				wire, err := os.ReadFile(input)
				require.NoError(t, err)
				require.Contains(t, string(wire), "reference content")
			}
			_, _, activations, err := LoadSession(env.agent.sessionId)
			require.NoError(t, err)
			require.Empty(t, activations)
		})
	}
}

func TestSkillAcceptancePreservesInjectedContext(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			env, _ := promptLifecycleEnv(t, backend, `echo '{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"session-hook-context"}}'`, `{"UserPromptSubmit":[{"hooks":[{"command":"SCRIPT"}]}]}`)
			skill, prompt := pendingTestSkill(t, env.agent)
			_, err := env.agent.RunTurn(t.Context(), prompt)
			require.NoError(t, err)
			_, messages, activations, err := LoadSession(env.agent.sessionId)
			require.NoError(t, err)
			require.Len(t, activations, 1)
			require.True(t, messageHasSkillActivation(messages[0], activations[0]))
			require.Contains(t, chatcontent.Text(messages[0].Content), "session-hook-context")
			restored := NewSkillRuntime(env.ws, env.agent.sessionId, nil)
			restored.RestoreActive(activations, env.agent.skillsSnapshot(), messages)
			require.True(t, restored.IsActive(skill.Name))
		})
	}
}

func TestStopHookLifecycleMatchesAcrossBackends(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		for _, scenario := range []string{"block", "context", "child"} {
			t.Run(backend+"/"+scenario, func(t *testing.T) {
				event := "Stop"
				if scenario == "child" {
					event = "SubagentStop"
				}
				script := `cat >> "$PW_PROJECT_DIR/hook-inputs.jsonl"; echo >> "$PW_PROJECT_DIR/hook-inputs.jsonl"; `
				if scenario == "block" {
					script += `echo '{"decision":"block","reason":"keep working"}'`
				} else {
					script += `if [ -f "$PW_PROJECT_DIR/once" ]; then exit 0; fi; touch "$PW_PROJECT_DIR/once"; echo '{"hookSpecificOutput":{"hookEventName":"` + event + `","additionalContext":"verify before finishing"}}'`
				}
				env, _ := promptLifecycleEnv(t, backend, script, `{"`+event+`":[{"hooks":[{"command":"SCRIPT"}]}]}`)
				log := filepath.Join(t.TempDir(), "exchanges.jsonl")
				if backend == "claude" {
					t.Setenv("PW_CLAUDE_EXCHANGE_LOG", log)
					t.Setenv("PW_CLAUDE_REPEAT_STOP", "1")
				}
				if scenario == "child" {
					parent := NewAgent(AgentConfig{Workspace: env.ws})
					t.Cleanup(func() { parent.Close(t.Context()) })
					env.agent.parentRoot = parent
					env.agent.depth, env.agent.taskId, env.agent.agentType = 1, "task-1", "tester"
				}
				_, err := env.agent.RunTurn(t.Context(), "do the work")
				require.NoError(t, err)
				calls := 2
				if scenario == "block" {
					calls = maxConsecutiveStopBlocks + 1
				}
				if backend == "claude" {
					exchanges := readClaudeExchangeLog(t, log)
					require.Len(t, exchanges, calls)
					feedback := "verify before finishing"
					if scenario == "block" {
						feedback = "keep working"
					}
					require.Contains(t, string(exchanges[1].Input), feedback)
				} else {
					require.Len(t, *env.requests, calls)
				}
				data, err := os.ReadFile(filepath.Join(env.ws, "hook-inputs.jsonl"))
				require.NoError(t, err)
				var inputs []map[string]any
				decoder := json.NewDecoder(strings.NewReader(string(data)))
				for decoder.More() {
					var input map[string]any
					require.NoError(t, decoder.Decode(&input))
					inputs = append(inputs, input)
				}
				require.Len(t, inputs, min(calls, maxConsecutiveStopBlocks))
				require.Equal(t, false, inputs[0]["stop_hook_active"])
				require.Equal(t, true, inputs[1]["stop_hook_active"])
				require.Equal(t, event, inputs[0]["hook_event_name"])
				if scenario == "child" {
					require.Equal(t, "task-1", inputs[0]["agent_id"])
					require.Equal(t, "tester", inputs[0]["agent_type"])
				}
			})
		}
	}
}

func TestPromptHooksBlockForkedSkillsBeforeTheyStart(t *testing.T) {
	for _, event := range []string{"UserPromptExpansion", "UserPromptSubmit"} {
		t.Run(event, func(t *testing.T) {
			env, _ := promptLifecycleEnv(t, "native", `echo "blocked for testing" >&2; exit 2`, `{"`+event+`":[{"hooks":[{"command":"SCRIPT"}]}]}`)
			skill := skilldef.Skill{Name: "review", Description: "review code", UserInvocable: true, Body: "Review $ARGUMENTS", Fork: true, Source: skilldef.SourceUser}
			env.agent.replaceSkillState(map[string]skilldef.Skill{skill.Name: skill}, nil, nil, env.agent.workspace)
			prompt, ok := env.agent.ResolveSkill(t.Context(), skill.Name, "auth.go")
			require.True(t, ok)
			_, err := env.agent.RunTurn(t.Context(), prompt)
			_, blocked := errors.AsType[promptBlockedError](err)
			require.True(t, blocked, "%v", err)
			require.Empty(t, *env.requests)
			require.Empty(t, env.agent.liveSubagents())
		})
	}
}
