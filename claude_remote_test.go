package piko

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/piko/claudecode"
	"github.com/parallelworks/piko/inference"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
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
	call(http.MethodGet, path+"/claude-code/accounts", "", http.StatusOK)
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

func TestRemoteCatalogsListAboveTheCeilingOnlyForTheOwner(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_USAGE_JSON", claudeUsageFixture)
	if err := inference.Add("lab", inference.Endpoint{URL: "http://host-only.invalid/v1", Models: []inference.Model{{ID: "coder"}}}); err != nil {
		t.Fatal(err)
	}
	subject := "user:owner@platform.test"
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return subject }
	t.Cleanup(func() { currentPlatformSubject = previous })
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m", RemoteControl: new(true), PermissionMode: "bypass-permissions"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string) (int, string) {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		req.Header.Set("X-PW-User", "owner")
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(recorder, req)
		return recorder.Code, recorder.Body.String()
	}
	path := "/v1/sessions/" + ls.id
	catalogs := map[string]string{
		path + "/claude-code/accounts?namesOnly=true": `"name":"default"`,
		path + "/claude-code/accounts":                "weeklyResetsAt",
		path + "/models":                              `"id":"claude-code/`,
		path + "/inference/models":                    "inference-server/lab/coder",
	}
	for catalog, want := range catalogs {
		if status, body := call(http.MethodGet, catalog, ""); status != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("GET %s above the ceiling: %d %s, want 200 listing %s", catalog, status, body, want)
		}
	}
	for _, drive := range []struct{ method, path, body string }{
		{http.MethodPatch, path + "/settings", `{"claudeAccount":"default"}`},
		{http.MethodPatch, path + "/settings", `{"model":"claude-code/sonnet"}`},
		{http.MethodPost, path + "/messages", `{"text":"hello"}`},
	} {
		if status, body := call(drive.method, drive.path, drive.body); status != http.StatusForbidden || !strings.Contains(body, string(problems.AboveRemoteCeiling.Code)) {
			t.Fatalf("%s %s %s above the ceiling: %d %s, want 403 %s", drive.method, drive.path, drive.body, status, body, problems.AboveRemoteCeiling.Code)
		}
	}
	if ls.agent.Model() != "o:p/m" || ls.agent.PermissionModeString() != "bypass-permissions" {
		t.Fatalf("a refused remote change still applied: model %q, mode %q", ls.agent.Model(), ls.agent.PermissionModeString())
	}

	subject = "user:someone-else@platform.test"
	for catalog := range catalogs {
		if status, body := call(http.MethodGet, catalog, ""); status != http.StatusForbidden || !strings.Contains(body, string(problems.OwnerMismatch.Code)) {
			t.Fatalf("GET %s signed in as another user: %d %s, want 403 %s", catalog, status, body, problems.OwnerMismatch.Code)
		}
	}
}

func TestClaudeAccountsRequireInstallationOnDaemonHost(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	t.Setenv("PATH", t.TempDir())
	conn := newDaemonConn(rig.dial)
	status, err := conn.status(t.Context())
	if err != nil || status.ClaudeInstalled {
		t.Fatalf("host without Claude: status=%+v error=%v", status, err)
	}
	for _, namesOnly := range []bool{true, false} {
		if _, err := rig.server.readClaudeAccounts(t.Context(), currentPlatformSubject(), namesOnly, false, false, false); !errors.Is(err, claudecode.ErrNotInstalled) {
			t.Fatalf("namesOnly=%v: %v", namesOnly, err)
		}
	}
	agent := rig.server.get(id).agent
	if _, err := agent.HandleSlashCommand(t.Context(), "claude-code", "use default"); !errors.Is(err, claudecode.ErrNotInstalled) {
		t.Fatalf("account command without Claude: %v", err)
	}
	if agent.Model() != "o:p/m" {
		t.Fatal("account command changed the session model")
	}
	for _, path := range []string{"/v1/claude-code/accounts?namesOnly=true", "/v1/sessions/" + id + "/claude-code/accounts?namesOnly=true"} {
		recorder := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), string(problems.ClaudeNotInstalled.Code)) {
			t.Fatalf("%s without Claude installed: %d %s", path, recorder.Code, recorder.Body)
		}
	}
	installClaudeTestBinary(t)
	status, err = conn.status(t.Context())
	if err != nil || !status.ClaudeInstalled {
		t.Fatalf("host with Claude: status=%+v error=%v", status, err)
	}
	if _, err := rig.server.readClaudeAccounts(t.Context(), currentPlatformSubject(), true, false, false, false); err != nil {
		t.Fatalf("installed Claude account names: %v", err)
	}
}

func TestClaudeModelsForSignedOutAccountAskForSignIn(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_AUTH_SIGNED_OUT", "1")
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	for _, remoteUser := range []string{"", "owner"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/claude-code/models?account=default", nil)
		if remoteUser != "" {
			req.Header.Set("X-PW-User", remoteUser)
		}
		recorder := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(recorder, req)
		if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), `"code":"claude_sign_in_required"`) {
			t.Fatalf("remote user %q: status %d: %s", remoteUser, recorder.Code, recorder.Body)
		}
	}
}
