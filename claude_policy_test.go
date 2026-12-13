package code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	"github.com/parallelworks/foundation/problem"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func requireClaudeDisabled(t *testing.T, err error) {
	t.Helper()
	found, ok := errors.AsType[*problem.Problem](err)
	require.True(t, ok, "expected a policy refusal, got %v", err)
	require.Equal(t, problems.ClaudeDisabled.Code, found.Code)
}

func TestManagedClaudeRestrictionBlocksUseAndRefreshesBeforeTheNextTurn(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	nativeID := rig.newSession(t)
	native := rig.server.get(nativeID)
	claude, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
	require.NoError(t, err)
	rig.claudeDisabled.Store(true)
	_, err = rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
	requireClaudeDisabled(t, err)
	requireClaudeDisabled(t, native.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("claude-code/default")}, false))
	_, err = native.agent.HandleSlashCommand(t.Context(), "model", "claude-code/default")
	requireClaudeDisabled(t, err)
	_, err = native.agent.HandleSlashCommand(t.Context(), "claude-code", "use default")
	requireClaudeDisabled(t, err)
	_, err = native.agent.LocalModels(t.Context(), true)
	requireClaudeDisabled(t, err)
	_, err = claude.agent.RunTurn(t.Context(), "must not run")
	requireClaudeDisabled(t, err)
	for _, path := range []string{"/v1/claude-code/accounts?namesOnly=true", "/v1/claude-code/models", "/v1/sessions/" + nativeID + "/claude-code/accounts"} {
		recorder := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		require.Equal(t, http.StatusForbidden, recorder.Code, path)
	}
	require.Equal(t, "o:p/m", native.agent.Model())
	_, err = native.agent.RunTurn(t.Context(), "approved native model")
	require.NoError(t, err)
	rig.server.shutdownAll("other")
	server := newAppServer(t.Context(), rig.sdk, "test")
	defer server.shutdownAll("other")
	_, err = server.createSession(claude.id, serverapi.CreateSessionRequest{Workspace: rig.ws}, true, false)
	requireClaudeDisabled(t, err)
	rig.claudeDisabled.Store(false)
	_, err = server.createSession(claude.id, serverapi.CreateSessionRequest{Workspace: rig.ws}, true, false)
	require.NoError(t, err)
}

func TestLocalClaudeOptOutCannotBeOverriddenByWorkspaceSettings(t *testing.T) {
	rig := newClientTestRig(t)
	path, err := settings.FilePath()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(`{"disableClaudeCode":true}`), 0600))
	require.NoError(t, os.MkdirAll(filepath.Join(rig.ws, ".agents"), 0700))
	require.NoError(t, os.WriteFile(settings.ProjectSettingsPath(rig.ws, "settings.json"), []byte(`{"disableClaudeCode":false}`), 0600))
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(rig.ws, true))
	require.True(t, *LoadSettings(rig.ws).DisableClaudeCode)
	requireClaudeDisabled(t, requireClaudeCode(t.Context(), rig.sdk))
	require.False(t, slices.ContainsFunc(slashCommandInfos(nil, nil), func(c serverapi.SlashCommand) bool { return c.Name == "claude-code" }))
}

func TestClaudePolicyLookupFailsClosed(t *testing.T) {
	setTestHome(t)
	installClaudeTestBinary(t)
	sdk := orgSettingsServer(t, http.StatusServiceUnavailable, `{"error":"unavailable"}`)
	require.Error(t, requireClaudeCode(t.Context(), sdk))
	sdk = orgSettingsServer(t, http.StatusOK, `{"settings":{"disableClaudeCode":true}}`)
	requireClaudeDisabled(t, requireClaudeCode(t.Context(), sdk))
	sdk = orgSettingsServer(t, http.StatusOK, `{"settings":{"disableClaudeCode":false}}`)
	require.NoError(t, requireClaudeCode(t.Context(), sdk))
	var status serverapi.Status
	require.NoError(t, json.Unmarshal([]byte(`{}`), &status))
	require.False(t, status.ClaudeCodeAllowed)
}

func TestClaudePolicyKeepsThePlatformsLastAnswerWhileItGivesNone(t *testing.T) {
	setTestHome(t)
	var status atomic.Int32
	var disabled atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(status.Load()))
		_, _ = fmt.Fprintf(w, `{"settings":{"disableClaudeCode":%t}}`, disabled.Load())
	}))
	t.Cleanup(srv.Close)
	sdk := newPolicyTestClient(t, srv.URL)

	status.Store(http.StatusServiceUnavailable)
	require.ErrorContains(t, requireClaudeCodePolicy(t.Context(), sdk), "could not reach the platform", "Claude Code ran before the platform ever answered")

	status.Store(http.StatusOK)
	require.NoError(t, requireClaudeCodePolicy(t.Context(), sdk))
	status.Store(http.StatusServiceUnavailable)
	require.NoError(t, requireClaudeCodePolicy(t.Context(), sdk), "a platform that couldn't answer failed a turn it allowed")
	status.Store(http.StatusUnauthorized)
	require.Error(t, requireClaudeCodePolicy(t.Context(), sdk), "the platform's own refusal gave way to its last answer")
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, requireClaudeCodePolicy(cancelled, sdk), context.Canceled, "an interrupted turn ran on the last answer")

	status.Store(http.StatusOK)
	disabled.Store(true)
	requireClaudeDisabled(t, requireClaudeCodePolicy(t.Context(), sdk))
	srv.Close()
	requireClaudeDisabled(t, requireClaudeCodePolicy(t.Context(), sdk))
}

func TestClaudeAccountPickerSharesTheOrganizationsAnswer(t *testing.T) {
	setTestHome(t)
	var requests atomic.Int32
	var disabled atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"settings":{"disableClaudeCode":%t}}`, disabled.Load())
	}))
	t.Cleanup(srv.Close)
	now := time.Now()
	policy := newClaudeUsagePolicy(func() *parallelworks.Client { return parallelworks.NewClient(srv.URL) })
	policy.now = func() time.Time { return now }

	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() { assert.NoError(t, policy.allow(t.Context())) })
	}
	wg.Wait()
	require.EqualValues(t, 1, requests.Load(), "the picker's polls and usage reads each asked the platform")

	disabled.Store(true)
	require.NoError(t, policy.allow(t.Context()))
	now = now.Add(claudeUsagePolicyTTL)
	requireClaudeDisabled(t, policy.allow(t.Context()))
	requireClaudeDisabled(t, policy.allow(t.Context()))
	require.EqualValues(t, 3, requests.Load(), "an answer older than %s stood, or a refusal was reused", claudeUsagePolicyTTL)

	disabled.Store(false)
	require.NoError(t, policy.allow(t.Context()))
	require.NoError(t, policy.allow(t.Context()))
	require.EqualValues(t, 4, requests.Load())

	path, err := settings.FilePath()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(`{"disableClaudeCode":true}`), 0600))
	requireClaudeDisabled(t, policy.allow(t.Context()))
}

func TestClaudeCommandsFollowManagedPolicyWithoutMutatingCachedPalette(t *testing.T) {
	rig := newClientTestRig(t)
	commands := []serverapi.SlashCommand{{Name: "claude-code"}, {Name: "model"}}
	for _, disabled := range []bool{false, true, false} {
		rig.claudeDisabled.Store(disabled)
		choices := claudeCodeCommands(t.Context(), claudePolicy(rig.sdk), commands)
		require.Equal(t, !disabled, slices.ContainsFunc(choices, func(c serverapi.SlashCommand) bool { return c.Name == "claude-code" }))
		require.Contains(t, choices, serverapi.SlashCommand{Name: "model"})
		require.Len(t, commands, 2)
	}
	rig.claudeDisabled.Store(true)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
	t.Cleanup(runner.Close)
	require.False(t, paletteLists(runner, "claude-code"))
	require.True(t, paletteLists(runner, "model"))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m", RemoteControl: new(true)}, false, false)
	require.NoError(t, err)
	id := ls.id
	isClaude := func(c serverapi.SlashCommand) bool { return c.Name == "claude-code" }
	require.True(t, slices.ContainsFunc(ls.agent.PaletteCommands(), isClaude), "the session's own palette lists /claude-code")
	palette := func(remoteUser string) serverapi.Palette {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/sessions/"+id+"/palette", nil)
		if remoteUser != "" {
			req.Header.Set("X-PW-User", remoteUser)
		}
		recorder := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(recorder, req)
		require.Equal(t, http.StatusOK, recorder.Code)
		var palette serverapi.Palette
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &palette))
		return palette
	}
	require.False(t, slices.ContainsFunc(palette("").Commands, isClaude))
	require.True(t, slices.ContainsFunc(palette("someone").Commands, isClaude), "a remote palette leaves the organization's policy to ingress")

	path, err := settings.FilePath()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(`{"disableClaudeCode":true}`), 0600))
	require.False(t, slices.ContainsFunc(palette("someone").Commands, isClaude), "a remote palette still follows the machine's managed settings")
}
