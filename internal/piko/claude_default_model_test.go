package piko

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/claudecode"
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
	_, err := claudecode.AccountConfig("lapsed", true)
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
