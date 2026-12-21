package piko

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

func TestRenamingClaudeAccountKeepsSessionAndTranscript(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	for _, name := range []string{"work", "personal"} {
		_, err := claudecode.CreateAccountConfig(t.Context(), name)
		require.NoError(t, err)
	}
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return "user:owner@platform.test" }
	t.Cleanup(func() { currentPlatformSubject = previous })
	session, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", ClaudeAccount: "work"}, false, false)
	require.NoError(t, err)
	_, err = session.agent.RunTurn(t.Context(), "first turn")
	require.NoError(t, err)
	before := headerCopy(session.agent)
	require.NotEmpty(t, before.ClaudeTranscriptPath)

	handler := rig.server.handler()
	rename := func(name, label string, status int) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(serverapi.ClaudeAccountRenameRequest{DisplayName: label})
		require.NoError(t, err)
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/claude-code/accounts/"+name+"/rename", strings.NewReader(string(body)))
		request.Header.Set("X-PW-User", "owner")
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		require.Equal(t, status, response.Code, response.Body.String())
		return response
	}
	rename("work", "Work-Subscription", http.StatusForbidden)
	require.Empty(t, claudecode.AccountLabel("work"))
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	rename("default", "another", http.StatusUnprocessableEntity)
	rename("work", "..", http.StatusUnprocessableEntity)
	rename("missing", "another", http.StatusNotFound)
	duplicate := rename("work", "Personal", http.StatusConflict)
	require.Contains(t, duplicate.Body.String(), "claude_account_name_taken")
	rename("work", "Work-Subscription", http.StatusNoContent)

	for _, path := range []string{"/v1/claude-code/accounts?namesOnly=true", "/v1/claude-code/accounts?cached=true"} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var accounts []serverapi.ClaudeAccount
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &accounts))
		require.Len(t, accounts, 3)
		require.Equal(t, "work", accounts[2].Name)
		require.Equal(t, "Work-Subscription", accounts[2].DisplayName)
	}
	require.Equal(t, "work", session.agent.ClaudeAccount())
	_, err = session.agent.RunTurn(t.Context(), "continue the conversation")
	require.NoError(t, err)
	after := headerCopy(session.agent)
	require.Equal(t, before.ClaudeSessionID, after.ClaudeSessionID)
	require.Equal(t, before.ClaudeTranscriptPath, after.ClaudeTranscriptPath)
	status, err := newDaemonConn(rig.dial).status(t.Context())
	require.NoError(t, err)
	require.True(t, status.ClaudeAccountRename)
}
