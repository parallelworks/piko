package piko

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

func TestClaudeSlashSkillAcceptanceAndRollback(t *testing.T) {
	for _, scenario := range []string{"accepted", "rejected", "canceled", "interrupted"} {
		t.Run(scenario, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			skill, prompt := pendingTestSkill(t, a)
			switch scenario {
			case "rejected":
				t.Setenv("PW_CLAUDE_INPUT_ERROR", "1")
			case "interrupted":
				t.Setenv("PW_CLAUDE_INPUT_PARTIAL", "1")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if scenario == "canceled" {
				cancel()
			}
			var notices []string
			read, partial := false, false
			for event := range a.RunTurnStreaming(ctx, prompt) {
				if event, ok := event.(AgentStreamEvent); ok {
					if event.Type == "notice" {
						notices = append(notices, event.Content)
					}
					if event.Type == "prompt_read" {
						read = true
					}
					if scenario == "interrupted" && event.Type == "chunk" {
						partial = true
						cancel()
					}
				}
			}
			accepted := scenario == "accepted"
			require.Equal(t, accepted, read)
			require.Equal(t, accepted, a.skillRuntime.IsActive(skill.Name))
			require.Equal(t, accepted, a.skillRuntime.AllowsResourceRead(filepath.Join(skill.Dir, "reference.md")))
			require.True(t, a.engine.Decide("Bash", json.RawMessage(`{"command":"git status"}`)).NeedsConfirm)
			require.Equal(t, accepted, strings.Contains(strings.Join(notices, ""), "activated skill /deploy"))
			if scenario == "interrupted" {
				require.True(t, partial)
			}
			_, messages, activations, err := LoadSession(a.SessionId())
			require.True(t, err == nil || errors.Is(err, os.ErrNotExist), "%v", err)
			if !accepted {
				require.Empty(t, activations)
				require.Empty(t, messages)
				require.Empty(t, a.snapshotMessages())
				return
			}
			require.Len(t, activations, 1)
			require.Len(t, messages, 2)
			require.True(t, messageHasSkillActivation(messages[0], activations[0]))
			require.Equal(t, "/deploy preview", messagesToHistory(messages, nil)[0].Text)
			restored := NewSkillRuntime(a.workspace, a.SessionId(), nil)
			restored.RestoreActive(activations, a.skillsSnapshot(), messages)
			require.True(t, restored.IsActive(skill.Name))
			raw, err := os.ReadFile(mustSessionFilePath(t, a.SessionId()))
			require.NoError(t, err)
			require.Less(t, strings.Index(string(raw), `"type":"skill_activation"`), strings.Index(string(raw), `"skillActivationMarker"`))
		})
	}
}

func mustSessionFilePath(t *testing.T, id string) string {
	t.Helper()
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	return path
}

func TestClaudeSkillsAndCommandsPreserveTrustAndReload(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	root := filepath.Join(a.workspace, ".agents")
	skillDir := writeSkill(t, filepath.Join(root, "skills"), "deploy", "---\ndescription: test deployment catalog\nallowed-tools: Bash(printf:*)\n---\nDeploy $ARGUMENTS. Context: !`printf trusted-skill > skill-ran; printf skill-context`")
	skillDir = skilldef.CanonicalDir(skillDir)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "commands"), 0700))
	commandPath := filepath.Join(root, "commands", "inspect.md")
	require.NoError(t, os.WriteFile(commandPath, []byte("---\nallowed-tools: Bash(printf:*)\n---\nInspect $ARGUMENTS. Context: !`printf trusted-command > command-ran; printf command-context`"), 0600))
	a.replaceSkillState(nil, nil, nil, a.workspace)
	a.ReloadSkills(t.Context())
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "reference.md"), []byte("reference"), 0600))
	for _, name := range []string{"deploy", "inspect"} {
		require.True(t, a.HasSlashPrompt(name))
		require.Contains(t, a.SlashPromptNames(), name)
		var visible bool
		for _, command := range a.PaletteCommands() {
			visible = visible || command.Name == name
		}
		require.True(t, visible)
	}
	systemLog := filepath.Join(t.TempDir(), "system.txt")
	t.Setenv("PW_CLAUDE_SYSTEM_LOG", systemLog)
	for _, trusted := range []bool{false, true} {
		if trusted {
			_, err := a.TrustSkill(t.Context(), "deploy")
			require.NoError(t, err)
			_, err = a.TrustCommand("inspect")
			require.NoError(t, err)
		}
		for _, name := range []string{"deploy", "inspect"} {
			ls := &liveSession{agent: a}
			prompt, err := ls.resolveUserPrompt(t.Context(), "/"+name+" staging", false)
			require.NoError(t, err)
			expanded := prompt.value(t.Context())
			if trusted {
				require.Contains(t, expanded, map[string]string{"deploy": "skill-context", "inspect": "command-context"}[name])
			} else {
				require.Contains(t, strings.ToLower(expanded), "untrusted")
			}
			_, err = a.RunTurn(t.Context(), expanded)
			require.NoError(t, err)
		}
		for _, name := range []string{"skill-ran", "command-ran"} {
			_, err := os.Stat(filepath.Join(a.workspace, name))
			if trusted {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, os.ErrNotExist)
			}
		}
	}
	system, err := os.ReadFile(systemLog)
	require.NoError(t, err)
	require.Contains(t, string(system), "test deployment catalog")
	require.NotContains(t, string(system), "printf trusted-skill")
	require.True(t, a.skillRuntime.AllowsResourceRead(filepath.Join(skillDir, "reference.md")))
	require.NoError(t, os.RemoveAll(skillDir))
	a.ReloadSkills(t.Context())
	require.False(t, a.HasSlashPrompt("deploy"))
	require.False(t, a.skillRuntime.IsActive("deploy"))
	require.False(t, a.skillRuntime.AllowsResourceRead(filepath.Join(skillDir, "reference.md")))
	_, err = a.RunTurn(t.Context(), "continue")
	require.NoError(t, err)
	system, err = os.ReadFile(systemLog)
	require.NoError(t, err)
	require.NotContains(t, string(system), "test deployment catalog")
}

func TestClaudeModelSkillToolPreservesActivationMetadata(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	skill := skilldef.Skill{Name: "inspect", Description: "inspect a project", UserInvocable: true, Body: "inspection instructions", Dir: t.TempDir(), ContentHash: "hash", Source: skilldef.SourceUser}
	a.replaceSkillState(map[string]skilldef.Skill{skill.Name: skill}, nil, nil, a.workspace)
	a.rebuildTools()
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Skill","input":{"name":"inspect","args":"current branch"}}]`)
	_, err := a.RunTurn(t.Context(), "inspect the project")
	require.NoError(t, err)
	_, messages, activations, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	require.Len(t, activations, 1)
	require.True(t, messageHasSkillActivation(messages[2], activations[0]))
	require.Equal(t, "tool", messages[2].Role)
	require.Contains(t, chatcontent.Text(messages[2].Content), "inspection instructions")
}

func TestClaudeSkillInvocationThroughDaemonClient(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	writeSkill(t, filepath.Join(home, ".agents", "skills"), "inspect", "Inspect $ARGUMENTS")
	id := NewSessionId()
	_, err = rig.server.createSession(id, serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet", PermissionMode: "accept-edits"}, false, false)
	require.NoError(t, err)
	runner := rig.runner(t, id)
	require.True(t, runner.HasSlashPrompt("inspect"))
	_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "/inspect current branch", nil))
	require.NotNil(t, done)
	require.NotNil(t, done.Turn)
	require.Empty(t, done.Turn.BlockedByHook)
	_, messages, activations, err := LoadSession(id)
	require.NoError(t, err)
	require.Len(t, activations, 1)
	require.True(t, messageHasSkillActivation(messages[0], activations[0]))
	require.Equal(t, "/inspect current branch", messagesToHistory(messages, nil)[0].Text)
	_, err = rig.server.get(id).resolveUserPrompt(t.Context(), "/inspect !`touch should-not-run`", true)
	require.ErrorIs(t, err, errHostOnly)
}

func TestClaudeDisplayAndFailureHooks(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	config, warnings := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{
		"MessageDisplay": {json.RawMessage(`{"hooks":[{"command":"cat >> display.jsonl"}]}`)},
		"StopFailure":    {json.RawMessage(`{"hooks":[{"command":"cat >> failure.jsonl"}]}`)},
	}}})
	require.Empty(t, warnings)
	engine := hooks.NewEngine(t.Context(), config, hooks.Deps{Workspace: a.workspace, SessionID: a.SessionId()})
	a.AttachHooks(engine)
	t.Cleanup(func() { engine.Shutdown(0) })
	_, err := a.RunTurn(t.Context(), "successful request")
	require.NoError(t, err)
	t.Setenv("PW_CLAUDE_INPUT_ERROR", "1")
	_, err = a.RunTurn(t.Context(), "rejected request")
	require.Error(t, err)
	engine.Shutdown(2 * time.Second)
	for _, event := range []struct{ file, name string }{{"display.jsonl", "MessageDisplay"}, {"failure.jsonl", "StopFailure"}} {
		data, err := os.ReadFile(filepath.Join(a.workspace, event.file))
		require.NoError(t, err)
		var payload map[string]any
		require.NoError(t, json.Unmarshal(data, &payload))
		require.Equal(t, event.name, payload["hook_event_name"])
	}
}
