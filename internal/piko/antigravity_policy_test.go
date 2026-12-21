package piko

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/fakeagy"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func requireAntigravityDisabled(t *testing.T, err error) {
	t.Helper()
	found, ok := errors.AsType[*problem.Problem](err)
	require.True(t, ok, "expected a policy refusal, got %v", err)
	require.Equal(t, problems.AntigravityDisabled.Code, found.Code)
}

func TestManagedAntigravityRestrictionBlocksUseAndRefreshesBeforeTheNextTurn(t *testing.T) {
	log := installAgyTestBinary(t, fakeagy.Script{Default: []fakeagy.Step{{Say: "ran"}}})
	rig := newClientTestRig(t)
	native := rig.server.get(rig.newSession(t))
	session := newAntigravitySession(t, rig, "accept-edits")
	rig.antigravityDisabled.Store(true)

	_, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: antigravityTestModel}, false, false)
	requireAntigravityDisabled(t, err)
	requireAntigravityDisabled(t, native.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new(antigravityTestModel)}, false))
	_, err = native.agent.HandleSlashCommand(t.Context(), "model", antigravityTestModel)
	requireAntigravityDisabled(t, err)
	_, err = native.agent.AntigravityModels(t.Context(), true)
	requireAntigravityDisabled(t, err)
	_, err = session.agent.RunTurn(t.Context(), "must not run")
	requireAntigravityDisabled(t, err)
	result := antigravityCompletion(t.Context(), rig.sdk, antigravityTestModel, "", nil, nil)
	requireAntigravityDisabled(t, result.Err)
	recorder := httptest.NewRecorder()
	rig.server.handler().ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/antigravity/models", nil))
	require.Equal(t, http.StatusForbidden, recorder.Code)
	require.Empty(t, agyTurnPrompts(agyLog(t, log)), "agy was prompted while the organization turned Antigravity off")

	rig.antigravityDisabled.Store(false)
	_, err = session.agent.RunTurn(t.Context(), "may run")
	require.NoError(t, err)
	require.Len(t, agyTurnPrompts(agyLog(t, log)), 1)
}

func TestLocalAntigravityOptOutCannotBeOverriddenByWorkspaceSettings(t *testing.T) {
	installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	var status serverapi.Status
	antigravityBackend{}.reportStatus(&status)
	require.True(t, status.AntigravityAllowed)

	path, err := settings.FilePath()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(`{"disableAntigravity":true}`), 0600))
	require.NoError(t, os.MkdirAll(filepath.Join(rig.ws, ".agents"), 0700))
	require.NoError(t, os.WriteFile(settings.ProjectSettingsPath(rig.ws, "settings.json"), []byte(`{"disableAntigravity":false}`), 0600))
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(rig.ws, true))
	require.True(t, *LoadSettings(rig.ws).DisableAntigravity)
	requireAntigravityDisabled(t, requireAntigravity(t.Context(), rig.sdk))
	_, err = rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: antigravityTestModel}, false, false)
	requireAntigravityDisabled(t, err)
	status = serverapi.Status{}
	antigravityBackend{}.reportStatus(&status)
	require.False(t, status.AntigravityAllowed)
}

func TestRememberedAntigravityBackendGivesWayWhileTurnedOff(t *testing.T) {
	installAgyTestBinary(t, fakeagy.Script{})
	rig := newClientTestRig(t)
	require.NoError(t, settings.SaveCodeModel("o:p/m"))
	require.NoError(t, settings.SaveCodeAntigravityModel(antigravityTestModel))

	session, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws}, false, false)
	require.NoError(t, err)
	require.Equal(t, antigravityTestModel, session.agent.Model())

	rig.antigravityDisabled.Store(true)
	session, err = rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws}, false, false)
	require.NoError(t, err)
	require.Equal(t, "o:p/m", session.agent.Model(), "a new session started on Antigravity while the organization turned it off")
}

func TestAntigravityPolicyLookupFailsClosed(t *testing.T) {
	setTestHome(t)
	require.Error(t, requireAntigravityPolicy(t.Context(), nil))
	sdk := orgSettingsServer(t, http.StatusServiceUnavailable, `{"error":"unavailable"}`)
	require.ErrorContains(t, requireAntigravityPolicy(t.Context(), sdk), "could not reach the platform to check the organization's Antigravity policy")
	sdk = orgSettingsServer(t, http.StatusOK, `not the settings`)
	require.Error(t, requireAntigravityPolicy(t.Context(), sdk), "an answer that isn't the settings allowed Antigravity")
	sdk = orgSettingsServer(t, http.StatusOK, `{"settings":{"disableAntigravity":true}}`)
	requireAntigravityDisabled(t, requireAntigravityPolicy(t.Context(), sdk))
	require.NoError(t, requireClaudeCodePolicy(t.Context(), sdk), "turning Antigravity off turned Claude Code off")
	sdk = orgSettingsServer(t, http.StatusOK, `{"settings":{"disableClaudeCode":true}}`)
	require.NoError(t, requireAntigravityPolicy(t.Context(), sdk), "turning Claude Code off turned Antigravity off")
	requireClaudeDisabled(t, requireClaudeCodePolicy(t.Context(), sdk))
}

func TestOrganizationPolicyRefusalShowsThePlatformsMessage(t *testing.T) {
	setTestHome(t)
	sdk := orgSettingsServer(t, http.StatusUnauthorized, `{"error":true,"message":"Your session expired.","code":"unauthorized"}`)
	for _, err := range []error{requireClaudeCodePolicy(t.Context(), sdk), requireAntigravityPolicy(t.Context(), sdk)} {
		require.EqualError(t, err, "API error 401 Unauthorized: Your session expired.")
		apiErr, ok := errors.AsType[*parallelworks.APIError](err)
		require.True(t, ok)
		require.Equal(t, http.StatusUnauthorized, apiErr.StatusCode)
	}
}

// One answer holds both integrations' policy, so a check for either keeps it while the platform gives none.
func TestOrganizationPolicyKeepsOneAnswerForBothIntegrations(t *testing.T) {
	setTestHome(t)
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"settings":{"disableAntigravity":true}}`))
	}))
	t.Cleanup(srv.Close)
	sdk := newPolicyTestClient(t, srv.URL)

	require.NoError(t, requireClaudeCodePolicy(t.Context(), sdk))
	down.Store(true)
	requireAntigravityDisabled(t, requireAntigravityPolicy(t.Context(), sdk))
}
