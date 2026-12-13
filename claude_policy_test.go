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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	"github.com/parallelworks/core/internal/auth"
	"github.com/parallelworks/core/internal/auth/authtest"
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

// One daemon can hold clients of several organizations on a host, as a session that took its own credential does.
func TestClaudePolicyNeverFallsBackOnAnotherIdentitysAnswer(t *testing.T) {
	setTestHome(t)
	var up atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"settings":{"disableClaudeCode":%t}}`, r.Header.Get("Authorization") == "Bearer pwoa_disabled")
	}))
	t.Cleanup(srv.Close)
	allowed := newPolicyTestClient(t, srv.URL, parallelworks.WithAuth(&parallelworks.BasicAuth{Username: "pwt_allowed"}))
	disabledClient := func() *parallelworks.Client {
		return parallelworks.NewClient(srv.URL, parallelworks.WithAuth(&parallelworks.BearerAuth{Token: "pwoa_disabled"}))
	}
	refused := disabledClient()

	up.Store(true)
	disabled, err := claudeCodeDisabled(t.Context(), allowed)
	require.NoError(t, err)
	require.False(t, disabled)

	up.Store(false)
	_, err = claudeCodeDisabled(t.Context(), refused)
	require.ErrorContains(t, err, "could not reach the platform", "a lookup the platform didn't answer took another organization's answer")
	disabled, err = claudeCodeDisabled(t.Context(), allowed)
	require.NoError(t, err)
	require.False(t, disabled)

	up.Store(true)
	disabled, err = claudeCodeDisabled(t.Context(), refused)
	require.NoError(t, err)
	require.True(t, disabled)

	up.Store(false)
	for name, sdk := range map[string]*parallelworks.Client{"the same client": refused, "a rebuilt client": disabledClient()} {
		disabled, err = claudeCodeDisabled(t.Context(), sdk)
		require.NoError(t, err, name)
		require.True(t, disabled, "%s lost its organization's refusal", name)
	}
	disabled, err = claudeCodeDisabled(t.Context(), allowed)
	require.NoError(t, err)
	require.False(t, disabled, "another organization's refusal stood in for this one's answer")
}

// A sign-in keeps its last answer while its access token is renewed and its client rebuilt, and a login that replaces
// it under the same context, which an older client then sends, does not inherit it.
func TestClaudePolicyFollowsTheSignInRatherThanItsAccessToken(t *testing.T) {
	setTestHome(t)
	signInTestEnv(t)
	var up atomic.Bool
	var mu sync.Mutex
	var sent string
	srv := authtest.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = r.Header.Get("Authorization")
		mu.Unlock()
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"settings":{"disableClaudeCode":false}}`))
	}))
	usePlatform(t, srv)
	claudePolicyAnswers.Clear()
	t.Cleanup(claudePolicyAnswers.Clear)
	host := strings.TrimPrefix(srv.URL, "https://")
	login := func(user, organization, token string) *parallelworks.Client {
		t.Helper()
		require.NoError(t, auth.UpdateCredentials(t.Context(), func(creds *auth.CredentialFileFormat) error {
			creds.Identities = map[string]auth.Identity{"work": {
				Server: host, Name: "work", CanonicalName: "user:" + user + "@" + host, Organization: organization, Token: token,
				OAuth: &auth.OAuthSession{ClientId: auth.OAuthClientId, SignInId: user + "-login", ExpiresAt: time.Now().Add(time.Hour), RefreshToken: "pwor_" + user},
			}}
			creds.CurrentIdentity = "work"
			return nil
		}))
		auth.ResetSDKClient()
		sdk, err := codePlatformClient(t.Context())
		require.NoError(t, err)
		return sdk
	}
	lastSent := func() string {
		mu.Lock()
		defer mu.Unlock()
		return sent
	}

	up.Store(true)
	first := login("ada", "acme", "pwoa_ada_1")
	disabled, err := claudeCodeDisabled(t.Context(), first)
	require.NoError(t, err)
	require.False(t, disabled)

	up.Store(false)
	renewed := login("ada", "acme", "pwoa_ada_2")
	for name, sdk := range map[string]*parallelworks.Client{"the client built after the renewal": renewed, "the client built before it": first} {
		disabled, err = claudeCodeDisabled(t.Context(), sdk)
		require.NoError(t, err, "%s lost the sign-in's last answer", name)
		require.False(t, disabled)
		require.Equal(t, "Bearer pwoa_ada_2", lastSent(), name)
	}

	login("grace", "initech", "pwoa_grace")
	_, err = claudeCodeDisabled(t.Context(), first)
	require.Equal(t, "Bearer pwoa_grace", lastSent())
	require.ErrorContains(t, err, "could not reach the platform", "the login that replaced the context ran on the previous login's answer")
}

// Another shell can save a credential into the sign-in's context after the policy check named who it asks, and the
// request then carries that credential.
func TestClaudePolicyKeepsNoAnswerForALoginSavedDuringTheLookup(t *testing.T) {
	setTestHome(t)
	signInTestEnv(t)
	var up atomic.Bool
	srv := authtest.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"settings":{"disableClaudeCode":%t}}`, r.Header.Get("Authorization") == "Bearer pwt_acme")
	}))
	usePlatform(t, srv)
	claudePolicyAnswers.Clear()
	t.Cleanup(claudePolicyAnswers.Clear)
	host := strings.TrimPrefix(srv.URL, "https://")
	save := func(token, organization string) {
		t.Helper()
		require.NoError(t, auth.UpdateCredentials(t.Context(), func(creds *auth.CredentialFileFormat) error {
			creds.Identities = map[string]auth.Identity{"work": {Server: host, Name: "work", CanonicalName: "user:ada@" + host, Organization: organization, Token: token}}
			creds.CurrentIdentity = "work"
			return nil
		}))
	}
	save("pwt_acme", "acme")
	auth.ResetSDKClient()
	sdk, err := codePlatformClient(t.Context())
	require.NoError(t, err)
	up.Store(true)
	disabled, err := claudeCodeDisabled(t.Context(), sdk)
	require.NoError(t, err)
	require.True(t, disabled)

	read := auth.GetCredentialsFromFilesystem
	t.Cleanup(func() { auth.GetCredentialsFromFilesystem = read })
	var saved atomic.Bool
	auth.GetCredentialsFromFilesystem = func() (*auth.CredentialFileFormat, error) {
		credentials, err := read()
		if saved.CompareAndSwap(false, true) {
			save("pwt_initech", "initech")
		}
		return credentials, err
	}
	disabled, err = claudeCodeDisabled(t.Context(), sdk)
	require.NoError(t, err)
	require.False(t, disabled, "the lookup did not send the login saved during it")
	auth.GetCredentialsFromFilesystem = read

	save("pwt_acme", "acme")
	up.Store(false)
	disabled, err = claudeCodeDisabled(t.Context(), sdk)
	require.NoError(t, err)
	require.True(t, disabled, "acme's refusal gave way to the answer the login saved during its lookup got")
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
