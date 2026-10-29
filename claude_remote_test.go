package code

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
)

func TestRemoteClaudeAccountsAndModelsRespectSessionPolicy(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_USAGE_JSON", claudeUsageFixture)
	if _, err := claudecode.AccountConfig("work@pw", true); err != nil {
		t.Fatal(err)
	}
	noSaveErr(t, settings.SaveCodeClaudeAccount("default"))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m", RemoteControl: new(true), PermissionMode: "accept-edits"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string, want int) string {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		req.Header.Set("X-PW-User", "owner")
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(recorder, req)
		if recorder.Code != want {
			t.Fatalf("%s %s: status %d, want %d: %s", method, path, recorder.Code, want, recorder.Body)
		}
		return recorder.Body.String()
	}
	path := "/v1/sessions/" + ls.id
	call(http.MethodGet, "/v1/claude-code/accounts?namesOnly=true", "", http.StatusForbidden)
	if body := call(http.MethodGet, path+"/claude-code/accounts?namesOnly=true", "", http.StatusOK); !strings.Contains(body, "work@pw") || strings.Contains(body, "UsedPercent") {
		t.Fatal("account names waited for usage or were omitted")
	}
	if body := call(http.MethodGet, path+"/claude-code/accounts", "", http.StatusOK); !strings.Contains(body, "weeklyResetsAt") {
		t.Fatal("account usage lost reset times")
	}
	call(http.MethodGet, path+"/models", "", http.StatusOK)
	call(http.MethodPatch, path+"/settings", `{"model":"claude-code/sonnet","allocation":""}`, http.StatusOK)
	if ls.agent.Model() != "claude-code/sonnet" {
		t.Fatal("remote model selection did not switch the existing session to Claude")
	}
	call(http.MethodPost, path+"/commands", `{"name":"claude-code","args":"use work@pw"}`, http.StatusOK)
	if ls.agent.ClaudeAccount() != "work@pw" || settings.LoadCode().ClaudeAccount != "default" {
		t.Fatal("remote command did not select the session account independently")
	}
	call(http.MethodPost, path+"/commands", `{"name":"claude-code","args":"login another"}`, http.StatusForbidden)
	startTestTurn(ls)
	call(http.MethodPatch, path+"/settings", `{"claudeAccount":"default","persistClaudeAccount":true}`, http.StatusOK)
	if ls.agent.ClaudeAccount() != "work@pw" {
		t.Fatal("remote patch changed accounts during a turn")
	}
	ls.finishTurn()
	if ls.agent.ClaudeAccount() != "default" || settings.LoadCode().ClaudeAccount != "default" {
		t.Fatal("the held account was not applied independently")
	}
	ls.agent.SetPermissionModeByName(t.Context(), "bypass-permissions")
	call(http.MethodGet, path+"/claude-code/accounts", "", http.StatusForbidden)
	call(http.MethodPatch, path+"/settings", `{"claudeAccount":"work@pw"}`, http.StatusForbidden)
	ls.agent.SetPermissionModeByName(t.Context(), "accept-edits")
	ls.agent.SetRemoteControl(false)
	call(http.MethodGet, path+"/claude-code/accounts", "", http.StatusForbidden)
	call(http.MethodPost, path+"/commands", `{"name":"claude-code","args":"use work@pw"}`, http.StatusForbidden)
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	call(http.MethodGet, "/v1/claude-code/accounts?namesOnly=true", "", http.StatusOK)
	call(http.MethodGet, "/v1/claude-code/models?account=work%40pw", "", http.StatusOK)
	call(http.MethodPost, "/v1/claude-code/account", `{"name":"work@pw"}`, http.StatusForbidden)
	call(http.MethodPost, "/v1/sessions", `{"workspace":"`+rig.ws+`","model":"claude-code/default","claudeAccount":"work@pw","permissionMode":"accept-edits"}`, http.StatusOK)
	if settings.LoadCode().ClaudeAccount != "default" {
		t.Fatal("remote creation changed the host's default account")
	}
}
