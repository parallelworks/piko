package code

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaudeHelperRechecksManagedPolicy(t *testing.T) {
	for _, source := range []string{"organization", "local"} {
		t.Run(source, func(t *testing.T) {
			rig := newClientTestRig(t)
			installClaudeTestBinary(t)
			logPath := filepath.Join(t.TempDir(), "completions.jsonl")
			t.Setenv("PW_CLAUDE_COMPLETION_LOG", logPath)
			agent := NewAgent(AgentConfig{Client: rig.sdk, Model: "claude-code/haiku", Workspace: rig.ws, Mode: permissions.ModeBypass})
			t.Cleanup(func() { require.NoError(t, agent.Close(t.Context())) })
			reply, err := (promptCompleter{agent: agent}).Complete(t.Context(), "", "An allowed helper check")
			require.NoError(t, err)
			require.Equal(t, "helper reply", reply)
			require.FileExists(t, logPath)
			beforeIn, beforeOut := agent.UsageTokens()
			require.NoError(t, os.Remove(logPath))
			if source == "organization" {
				rig.claudeDisabled.Store(true)
			} else {
				path, err := settings.FilePath()
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, []byte(`{"disableClaudeCode":true}`), 0o600))
			}
			reply, err = (promptCompleter{agent: agent}).Complete(t.Context(), "", "A forbidden helper check")
			require.Error(t, err)
			assert.Empty(t, reply)
			assert.NoFileExists(t, logPath)
			afterIn, afterOut := agent.UsageTokens()
			assert.Equal(t, beforeIn, afterIn)
			assert.Equal(t, beforeOut, afterOut)
			requireClaudeDisabled(t, err)
		})
	}
}

func TestClaudeHelperPolicyLookupFailsClosed(t *testing.T) {
	for _, source := range []string{"no platform", "unavailable policy"} {
		t.Run(source, func(t *testing.T) {
			setTestHome(t)
			installClaudeTestBinary(t)
			logPath := filepath.Join(t.TempDir(), "completions.jsonl")
			t.Setenv("PW_CLAUDE_COMPLETION_LOG", logPath)
			var client *parallelworks.Client
			if source == "unavailable policy" {
				client = orgSettingsServer(t, http.StatusServiceUnavailable, `{"error":"policy unavailable"}`)
			}
			agent := NewAgent(AgentConfig{Client: client, Model: "claude-code/haiku", Workspace: t.TempDir(), Mode: permissions.ModeBypass})
			t.Cleanup(func() { require.NoError(t, agent.Close(t.Context())) })
			reply, err := (promptCompleter{agent: agent}).Complete(t.Context(), "", "Do not run without a policy decision")
			require.Error(t, err)
			require.Empty(t, reply)
			require.NoFileExists(t, logPath)
			input, output := agent.UsageTokens()
			require.Zero(t, input+output)
		})
	}
}

func TestNativeHelperKeepsWorkingWhenClaudeIsDisabled(t *testing.T) {
	rig := newClientTestRig(t)
	rig.claudeDisabled.Store(true)
	agent := rig.server.get(rig.newSession(t)).agent
	reply, err := (promptCompleter{agent: agent}).Complete(t.Context(), "", "Use the platform model")
	require.NoError(t, err)
	require.Equal(t, "answer", reply)
}

func TestWorkflowClaudeHelperPolicyAppliesAcrossParentBackends(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var requests atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				requests.Add(1)
				assert.Equal(t, "claude", request.Backend)
				assert.Empty(t, requestToolNames(t, request.Body))
				return workflowReply{Text: "allowed-runtime-helper-evidence"}
			}, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
				if backend == "native" {
					installNativeClaudeProtocol(t, rig.modelURL)
				}
			})
			before := ls.agent.snapshotMessages()
			helper := promptCompleter{agent: ls.agent}
			reply, err := helper.Complete(t.Context(), "claude-code/haiku", "Check managed helper access")
			require.NoError(t, err)
			require.Equal(t, "allowed-runtime-helper-evidence", reply)
			require.EqualValues(t, 1, requests.Load())
			require.Equal(t, before, ls.agent.snapshotMessages())
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 20, input+output)
			rig.claudeDisabled.Store(true)
			reply, err = helper.Complete(t.Context(), "claude-code/haiku", "Do not run while disabled")
			requireClaudeDisabled(t, err)
			require.Empty(t, reply)
			require.EqualValues(t, 1, requests.Load())
			afterInput, afterOutput := ls.agent.UsageTokens()
			require.Equal(t, input, afterInput)
			require.Equal(t, output, afterOutput)
			rig.claudeDisabled.Store(false)
			reply, err = helper.Complete(t.Context(), "claude-code/haiku", "Check restored helper access")
			require.NoError(t, err)
			require.Equal(t, "allowed-runtime-helper-evidence", reply)
			require.EqualValues(t, 2, requests.Load())
			require.Equal(t, before, ls.agent.snapshotMessages())
			input, output = ls.agent.UsageTokens()
			require.EqualValues(t, 40, input+output)
		})
	}
}

func TestManagedClaudePolicyCoversNativeDelegationSettings(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	ls := rig.server.get(rig.newSession(t))
	rig.claudeDisabled.Store(true)
	err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{SubagentModel: new("claude-code/haiku")}, false)
	requireClaudeDisabled(t, err)
	require.Empty(t, ls.agent.SubagentModel())
	require.Equal(t, "o:p/m", ls.agent.Model())
	require.NoError(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{SubagentModel: new("o:p/allowed")}, false))
	require.Equal(t, "o:p/allowed", ls.agent.SubagentModel())
	rig.claudeDisabled.Store(false)
	require.NoError(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{SubagentModel: new("claude-code/haiku")}, false))
	require.Equal(t, "claude-code/haiku", ls.agent.SubagentModel())
	require.Equal(t, "o:p/m", ls.agent.Model())
	rig.claudeDisabled.Store(true)
	_, _, err = ls.agent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "d", Prompt: "p"})
	requireClaudeDisabled(t, err)
	ls.agent.subagentsMu.Lock()
	spawned := ls.agent.subagentsSpawned
	ls.agent.subagentsMu.Unlock()
	require.Zero(t, spawned)
}

func TestClaudePolicyRefusalRollsBackPendingPromptState(t *testing.T) {
	for _, source := range []string{"organization", "unavailable policy", "canceled"} {
		t.Run(source, func(t *testing.T) {
			rig := newClientTestRig(t)
			installClaudeTestBinary(t)
			client := rig.sdk
			if source == "unavailable policy" {
				client = orgSettingsServer(t, http.StatusServiceUnavailable, `{"error":"policy unavailable"}`)
			}
			inputPath := filepath.Join(t.TempDir(), "input.json")
			t.Setenv("PW_CLAUDE_INPUT_LOG", inputPath)
			agent := NewAgent(AgentConfig{Client: client, Model: "claude-code/haiku", Workspace: rig.ws, Mode: permissions.ModeAcceptEdits, SessionId: NewSessionId()})
			t.Cleanup(func() { require.NoError(t, agent.Close(t.Context())) })
			skill, prompt := pendingTestSkill(t, agent)
			before := agent.snapshotMessages()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch source {
			case "canceled":
				cancel()
			case "organization":
				rig.claudeDisabled.Store(true)
			}
			var refused bool
			for message := range agent.RunTurnStreaming(ctx, prompt) {
				if event, ok := message.(AgentStreamEvent); ok {
					assert.NotEqual(t, "prompt_read", event.Type)
					refused = refused || event.Type == "error"
				}
			}
			require.True(t, refused)
			assert.True(t, agent.promptDropped)
			assert.False(t, agent.skillRuntime.IsActive(skill.Name))
			assert.False(t, agent.skillRuntime.AllowsResourceRead(filepath.Join(skill.Dir, "reference.md")))
			assert.True(t, agent.engine.Decide("Bash", json.RawMessage(`{"command":"git status"}`)).NeedsConfirm)
			_, pending := agent.takePendingCommand()
			assert.False(t, pending)
			assert.Equal(t, before, agent.snapshotMessages())
			assert.NoFileExists(t, inputPath)
			input, output := agent.UsageTokens()
			assert.Zero(t, input+output)
		})
	}
}
