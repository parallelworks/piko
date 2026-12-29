package piko

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestClaudeRecommendedModelIsTheListedModelDefaultResolvesTo(t *testing.T) {
	for name, tt := range map[string]struct {
		catalog []claudecode.ModelInfo
		want    string
	}{
		"a listed model": {
			catalog: []claudecode.ModelInfo{{Value: "default", ResolvedModel: "claude-opus-5"}, {Value: "opus", ResolvedModel: "claude-opus-5"}, {Value: "sonnet", ResolvedModel: "claude-sonnet-5"}},
			want:    "claude-code/opus",
		},
		"no listed model": {
			catalog: []claudecode.ModelInfo{{Value: "default", ResolvedModel: "claude-opus-5"}, {Value: "sonnet", ResolvedModel: "claude-sonnet-5"}},
			want:    "claude-code/claude-opus-5",
		},
		"Claude Code doesn't say": {catalog: []claudecode.ModelInfo{{Value: "default"}, {Value: "sonnet", ResolvedModel: "claude-sonnet-5"}}},
		"no default":              {catalog: []claudecode.ModelInfo{{Value: "sonnet", ResolvedModel: "claude-sonnet-5"}}},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tt.want, claudeRecommendedModel(tt.catalog))
		})
	}
}

func TestClaudeCodesDefaultChosenLastOutranksAnOlderClaudeModel(t *testing.T) {
	for name, tt := range map[string]struct {
		prefs settings.CodeSettings
		want  string
	}{
		"default chosen after a model saved before Claude models had their own key": {prefs: settings.CodeSettings{ClaudeModel: "claude-code/default", Model: "claude-code/sonnet"}},
		"a model saved before Claude models had their own key":                      {prefs: settings.CodeSettings{Model: "claude-code/sonnet"}, want: "claude-code/sonnet"},
		"a Claude model with a native one":                                          {prefs: settings.CodeSettings{ClaudeModel: "claude-code/haiku", Model: "o:p/native"}, want: "claude-code/haiku"},
		"default with a native one":                                                 {prefs: settings.CodeSettings{ClaudeModel: "claude-code/default", Model: "o:p/native"}},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tt.want, claudeModelPreference(tt.prefs))
		})
	}
}

func TestNewClaudeSessionsStartOnTheRecommendedModel(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	require.NoError(t, settings.SaveCodeModel("claude-code/default"))

	var listed []parallelworks.ModelEntry
	require.NoError(t, json.Unmarshal(serveLocal(t, rig.server.handler(), http.MethodGet, "/v1/claude-code/models").Body.Bytes(), &listed))
	require.NotEmpty(t, listed)
	for _, model := range listed {
		require.NotEqual(t, "claude-code/default", model.ID, "Claude Code's default is listed as a model")
	}

	for name, req := range map[string]serverapi.CreateSessionRequest{
		"no model, with default remembered": {Workspace: rig.ws, Backend: backendClaudeCode},
		"Claude Code's default asked for":   {Workspace: rig.ws, Model: "claude-code/default"},
	} {
		t.Run(name, func(t *testing.T) {
			ls, err := rig.server.createSession(NewSessionId(), req, false, false)
			require.NoError(t, err)
			require.Equal(t, "claude-code/opus", ls.agent.Model())
			require.Equal(t, "claude-code/opus", headerCopy(ls.agent).Model)
		})
	}
}

// A switch to a Claude account from another provider takes the first model listed.
func TestTheRecommendedClaudeModelIsListedFirst(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_MODELS_JSON", `[{"value":"default","displayName":"Default (recommended)","resolvedModel":"claude-sonnet-test"},{"value":"opus","displayName":"Opus test","resolvedModel":"claude-opus-test"},{"value":"sonnet","displayName":"Sonnet test","resolvedModel":"claude-sonnet-test"},{"value":"haiku","displayName":"Haiku test","resolvedModel":"claude-haiku-test"}]`)

	var listed []parallelworks.ModelEntry
	require.NoError(t, json.Unmarshal(serveLocal(t, rig.server.handler(), http.MethodGet, "/v1/claude-code/models").Body.Bytes(), &listed))
	ids := make([]string, len(listed))
	for i, model := range listed {
		ids[i] = model.ID
	}
	require.Equal(t, []string{"claude-code/sonnet", "claude-code/opus", "claude-code/haiku"}, ids)
}

func TestARecommendedClaudeModelListedAheadOfTheDefaultStaysThere(t *testing.T) {
	catalog := []claudecode.ModelInfo{{Value: "opus", ResolvedModel: "claude-opus-5"}, {Value: "opus-long", ResolvedModel: "claude-opus-5"}, {Value: "sonnet", ResolvedModel: "claude-sonnet-5"}, {Value: "default", ResolvedModel: "claude-opus-5"}}
	listed := listRecommendedModel(catalog)
	require.Equal(t, "opus", listed[0].Value)
	require.Equal(t, claudeRecommendedModel(catalog), claudeRecommendedModel(listed), "listing the recommended model changed which one new sessions start on")
}

func TestASubagentOnClaudeCodesDefaultNamesItsModelFromTheSessionsCatalog(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	discoveries := filepath.Join(t.TempDir(), "discoveries")
	t.Setenv("PW_CLAUDE_MODELS_COUNT", discoveries)
	// A known window keeps the session's window lookup, which runs in the background, out of the discovery count.
	require.NoError(t, claudecode.RecordContextWindow("", "opus", 200_000))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: backendClaudeCode}, false, false)
	require.NoError(t, err)
	before, err := os.ReadFile(discoveries)
	require.NoError(t, err)

	child := ls.agent.newChildAgent(ls.agent, childSpec{taskId: "task-1", model: claudeCodeDefaultModel, workspace: rig.ws, mode: permissions.ModeReadOnly})
	t.Cleanup(func() { require.NoError(t, child.Close(t.Context())) })
	child.nameClaudeCodeDefault(t.Context())
	require.Equal(t, "claude-code/opus", child.Model())
	after, err := os.ReadFile(discoveries)
	require.NoError(t, err)
	require.Equal(t, string(before), string(after), "the subagent asked Claude Code for its models again")
}

func TestReviewersAndHookAgentsOnClaudeCodesDefaultLookItUpInTheSessionsCatalog(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_MODELS_JSON", `[{"value":"default","displayName":"Default (recommended)"},{"value":"sonnet","displayName":"Sonnet test"}]`)
	discoveries := filepath.Join(t.TempDir(), "discoveries")
	t.Setenv("PW_CLAUDE_MODELS_COUNT", discoveries)
	// A known window keeps the helpers' window lookups out of the discovery count.
	require.NoError(t, claudecode.RecordContextWindow("", "default", 200_000))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: backendClaudeCode}, false, false)
	require.NoError(t, err)
	require.Equal(t, claudeCodeDefaultModel, ls.agent.Model())
	before, err := os.ReadFile(discoveries)
	require.NoError(t, err)

	reviewer := ls.agent.newReviewer("")
	t.Cleanup(func() { require.NoError(t, reviewer.Close(t.Context())) })
	reviewer.nameClaudeCodeDefault(t.Context())
	_, _, _ = (agentHookRunner{agent: ls.agent}).RunHookAgent(t.Context(), "verify", "verify")
	after, err := os.ReadFile(discoveries)
	require.NoError(t, err)
	require.Equal(t, string(before), string(after), "a reviewer or hook agent asked Claude Code for its models again")
}

func TestResumingASubagentWithClaudeCodesDefaultIsRefusedOnlyOffClaudeCode(t *testing.T) {
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	epoch := root.currentSubagentEpoch()
	claude := root.newChildAgent(root, childSpec{taskId: "task-1", model: "claude-code/opus", workspace: root.workspace, mode: permissions.ModeReadOnly})
	root.registerSubagent(t.Context(), "task-1", claude, func() {}, epoch)
	native := root.newChildAgent(root, childSpec{taskId: "task-2", model: "o:p/native", workspace: root.workspace, mode: permissions.ModeReadOnly})
	root.registerSubagent(t.Context(), "task-2", native, func() {}, epoch)
	// Stopped before it runs a turn, so a resume that gets past its model check ends as cancelled.
	stopped, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := root.resumeSubagentBlocking(stopped, SubagentRequest{ID: "task-1", Prompt: "go on", Resume: true, Model: claudeCodeDefaultModel})
	require.ErrorIs(t, err, context.Canceled, "a resume asking a Claude Code child for the default was refused")

	_, err = root.resumeSubagentBlocking(stopped, SubagentRequest{ID: "task-2", Prompt: "go on", Resume: true, Model: claudeCodeDefaultModel})
	require.ErrorContains(t, err, "Claude Code's default")
	require.Equal(t, "o:p/native", native.Model())

	// Direction to a child mid-task never changes its model, so the model it names isn't checked.
	_, release := native.beginTurn()
	defer release()
	out, err := root.resumeSubagentBlocking(t.Context(), SubagentRequest{ID: "task-2", Prompt: "focus on the api package", Resume: true, Model: claudeCodeDefaultModel})
	require.NoError(t, err)
	require.Contains(t, out, "mid-task")
}

func TestResumingAClaudeSubagentOnAnotherModelWithClaudeCodesDefaultMovesItToTheRecommendedModel(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: backendClaudeCode}, false, false)
	require.NoError(t, err)
	root := ls.agent
	epoch := root.currentSubagentEpoch()
	child := root.newChildAgent(root, childSpec{taskId: "task-1", model: "claude-code/claude-sonnet-test", workspace: rig.ws, mode: permissions.ModeReadOnly})
	root.registerSubagent(t.Context(), "task-1", child, func() {}, epoch)

	_, err = root.resumeSubagentBlocking(t.Context(), SubagentRequest{ID: "task-1", Prompt: "go on", Resume: true, Model: claudeCodeDefaultModel})
	require.NoError(t, err)
	require.Equal(t, "claude-code/opus", child.Model())
}

func TestASessionCantSwitchToClaudeCodesDefault(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/claude-sonnet-test"}, false, false)
	require.NoError(t, err)

	_, err = ls.agent.HandleSlashCommand(t.Context(), "model", "default")
	require.ErrorContains(t, err, "Claude Code's default")
	require.ErrorContains(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("claude-code/default")}, false), "Claude Code's default")
	require.ErrorContains(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{SubagentModel: new("claude-code/default")}, false), "Claude Code's default")
	require.Equal(t, "claude-code/claude-sonnet-test", ls.agent.Model())
}

func TestAClaudeSessionOnDefaultNamesItsModelOnceClaudeCodeCanSay(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	_, err := claudecode.CreateAccountConfig(t.Context(), "lapsed")
	require.NoError(t, err)
	account, err := appdirs.ConfigPath("claude-code", "accounts", "lapsed")
	require.NoError(t, err)
	signedOut := filepath.Join(account, "signed-out")
	require.NoError(t, os.WriteFile(signedOut, nil, 0600))

	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: backendClaudeCode, ClaudeAccount: "lapsed"}, false, false)
	require.NoError(t, err, "a signed-out account still opens a session, to sign in from it")
	require.Equal(t, "claude-code/default", ls.agent.Model())
	_, err = ls.agent.RunTurn(t.Context(), "while signed out")
	require.Error(t, err)
	require.Equal(t, "claude-code/default", ls.agent.Model())

	require.NoError(t, os.Remove(signedOut))
	_, err = ls.agent.RunTurn(t.Context(), "once signed in")
	require.NoError(t, err)
	require.Equal(t, "claude-code/opus", ls.agent.Model())
	require.Equal(t, "claude-code/opus", headerCopy(ls.agent).Model)
}

func TestAClaudeSessionSavedOnDefaultKeepsItUntilItsNextTurn(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	_, err := claudecode.CreateAccountConfig(t.Context(), "lapsed")
	require.NoError(t, err)
	account, err := appdirs.ConfigPath("claude-code", "accounts", "lapsed")
	require.NoError(t, err)
	signedOut := filepath.Join(account, "signed-out")
	require.NoError(t, os.WriteFile(signedOut, nil, 0600))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: backendClaudeCode, ClaudeAccount: "lapsed"}, false, false)
	require.NoError(t, err)
	require.Equal(t, claudeCodeDefaultModel, ls.agent.Model())
	require.NoError(t, ls.agent.saveHeader())
	rig.server.drop(ls.id, reasonOther)
	require.NoError(t, os.Remove(signedOut))

	resumed, err := rig.server.createSession(ls.id, serverapi.CreateSessionRequest{}, true, false)
	require.NoError(t, err)
	require.Equal(t, claudeCodeDefaultModel, resumed.agent.Model(), "adopting a session saved on Claude Code's default named its model before a turn")
	_, err = resumed.agent.RunTurn(t.Context(), "carry on")
	require.NoError(t, err)
	require.Equal(t, "claude-code/opus", resumed.agent.Model())
	require.Equal(t, "claude-code/opus", headerCopy(resumed.agent).Model)
}

func TestAClaudeSessionKeepsDefaultWhileClaudeCodeDoesntNameIt(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_MODELS_JSON", `[{"value":"default","displayName":"Default (recommended)"},{"value":"sonnet","displayName":"Sonnet test"}]`)

	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: backendClaudeCode}, false, false)
	require.NoError(t, err)
	_, err = ls.agent.RunTurn(t.Context(), "run on Claude Code's default")
	require.NoError(t, err)
	require.Equal(t, "claude-code/default", ls.agent.Model())
}

func TestAClaudeSessionOnAModelNoChoiceListsKeepsItsEffortLevelsAndAWayBack(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_MODELS_JSON", `[{"value":"default","displayName":"Default (recommended)","resolvedModel":"claude-opus-solo","supportsEffort":true,"supportedEffortLevels":["low","high"]},{"value":"sonnet","displayName":"Sonnet test","resolvedModel":"claude-sonnet-test"}]`)

	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: backendClaudeCode}, false, false)
	require.NoError(t, err)
	require.Equal(t, "claude-code/claude-opus-solo", ls.agent.Model())
	require.Equal(t, []string{"low", "high"}, ls.agent.SupportedEfforts())
	listed, err := ls.agent.LocalModels(t.Context(), false)
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(listed, func(model parallelworks.ModelEntry) bool { return model.ID == "claude-code/claude-opus-solo" }), "the model the session runs on isn't offered to switch back to")
	require.Equal(t, "claude-code/claude-opus-solo", listed[0].ID, "the model Claude Code recommends isn't listed where its default stood")
}

func TestAClaudeSessionKeptOnDefaultRunsTheEffortLevelsDefaultSupports(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_MODELS_JSON", `[{"value":"default","displayName":"Default (recommended)","supportsEffort":true,"supportedEffortLevels":["low","high"]},{"value":"sonnet","displayName":"Sonnet test"}]`)

	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: backendClaudeCode}, false, false)
	require.NoError(t, err)
	require.Equal(t, claudeCodeDefaultModel, ls.agent.Model())
	require.Equal(t, []string{"low", "high"}, ls.agent.SupportedEfforts())
	listed, err := ls.agent.LocalModels(t.Context(), false)
	require.NoError(t, err)
	for _, model := range listed {
		require.NotEqual(t, claudeCodeDefaultModel, model.ID, "Claude Code's default is listed as a model")
	}
}
