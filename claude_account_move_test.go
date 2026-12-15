package piko

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/claudecode"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

func TestMovingAClaudeAccountsSessionsSwitchesEveryOtherOne(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	for _, name := range []string{"work", "spare"} {
		_, err := claudecode.AccountConfig(name, true)
		require.NoError(t, err)
	}
	start := func(account string) *liveSession {
		t.Helper()
		ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet", ClaudeAccount: account}, false, false)
		require.NoError(t, err)
		return ls
	}
	self, other, remote, spare := start("work"), start("work"), start("work"), start("spare")
	remote.agent.SetRemoteControl(true)
	ids := func(sessions ...*liveSession) []string {
		out := make([]string, len(sessions))
		for i, ls := range sessions {
			out[i] = ls.currentId()
		}
		slices.Sort(out)
		return out
	}

	accounts, err := rig.server.readClaudeAccounts(t.Context(), currentPlatformSubject(), true, true, false, false)
	require.NoError(t, err)
	listed := map[string][]string{}
	for _, a := range accounts {
		listed[a.Name] = a.Sessions
	}
	require.Equal(t, ids(self, other, remote), listed["work"])
	require.Equal(t, ids(spare), listed["spare"])
	require.Equal(t, ids(remote), ids(rig.server.claudeAccountSessions("work", currentPlatformSubject(), true)...), "a remote caller sees sessions it may not drive")

	move := func(from, body, user string) serverapi.ClaudeAccountMoveResponse {
		t.Helper()
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/claude-code/accounts/"+from+"/move", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if user != "" {
			request.Header.Set("X-PW-User", user)
		}
		response := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(response, request)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var out serverapi.ClaudeAccountMoveResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &out))
		return out
	}

	require.Equal(t, ids(remote), move("work", `{"to":"spare"}`, "owner").Moved)
	require.Equal(t, "work", other.agent.ClaudeAccount(), "a remote caller moved a session it may not drive")
	require.Equal(t, ids(other), move("work", `{"to":"spare","except":"`+self.currentId()+`"}`, "").Moved)
	require.Equal(t, "work", self.agent.ClaudeAccount())
	for _, ls := range []*liveSession{other, remote, spare} {
		require.Equal(t, "spare", ls.agent.ClaudeAccount())
	}
	require.Empty(t, move("spare", `{"to":"spare"}`, "").Moved)

	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: "native"}, rig.ws, false)
	defer runner.Close()
	moved, err := runner.MoveClaudeAccountSessions(t.Context(), "spare", "work")
	require.NoError(t, err)
	require.Equal(t, ids(other, remote, spare), moved)
}
