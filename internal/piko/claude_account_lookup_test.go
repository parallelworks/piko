package piko

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

func TestClaudeAccountLookupListsTheProfileASavedNameOpens(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_USAGE_JSON", claudeUsageFixture)
	for _, name := range []string{"work", "personal"} {
		_, err := claudecode.CreateAccountConfig(t.Context(), name)
		require.NoError(t, err)
	}
	require.NoError(t, claudecode.RenameAccount(t.Context(), "work", "Office"))
	id := rig.newSession(t)
	read := func(path string) []serverapi.ClaudeAccount {
		t.Helper()
		response := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var accounts []serverapi.ClaudeAccount
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &accounts))
		require.NotNil(t, accounts, "answered null for %s", path)
		return accounts
	}

	work := []serverapi.ClaudeAccount{{Name: "work", DisplayName: "Office"}}
	alias := []serverapi.ClaudeAccount{}
	if claudecode.SameProfile("work", "WORK") {
		alias = work
	}
	for _, route := range []string{"/v1/claude-code/accounts", "/v1/sessions/" + id + "/claude-code/accounts"} {
		names := route + "?namesOnly=true"
		require.Len(t, read(names), 3)
		require.Equal(t, work, read(names+"&account=work"))
		require.Equal(t, alias, read(names+"&account=WORK"))
		require.Equal(t, []serverapi.ClaudeAccount{{Name: "default"}}, read(names+"&account=default"))
		for _, other := range []string{"missing", "Office", "..%2Fwork"} {
			require.Empty(t, read(names+"&account="+other), other)
		}
	}

	for _, account := range read("/v1/claude-code/accounts") {
		require.NotNil(t, account.FetchedAt, account.Name)
	}
	usage := read("/v1/claude-code/accounts?cached=true&account=work")
	require.Len(t, usage, 1)
	require.Equal(t, "work", usage[0].Name)
	for _, account := range read("/v1/claude-code/accounts?cached=true") {
		require.NotNil(t, account.FetchedAt, "looking up one account dropped the usage read for "+account.Name)
	}
}
