package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/claudecode"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/permissions"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestClaudeAccountSwitchWaitsForTurnAndSurvivesResume(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	for _, name := range []string{"first", "second"} {
		if _, err := claudecode.AccountConfig(name, true); err != nil {
			t.Fatal(err)
		}
	}
	logPath := filepath.Join(t.TempDir(), "profiles.jsonl")
	t.Setenv("PW_CLAUDE_PROFILE_LOG", logPath)
	t.Setenv("PW_CLAUDE_USAGE_JSON", claudeUsageFixture)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", ClaudeAccount: "first"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ls.agent.RunTurn(t.Context(), "first turn"); err != nil {
		t.Fatal(err)
	}
	before := headerCopy(ls.agent)
	if before.ClaudeTranscriptPath == "" {
		t.Fatal("did not persist the native transcript path")
	}
	runner := rig.runner(t, ls.id)
	previousReviewer := ls.agent.reviewerKey(t.Context())
	startTestTurn(ls)
	if err := runner.SelectClaudeAccount(t.Context(), "second"); err != nil {
		t.Fatal(err)
	}
	if ls.agent.ClaudeAccount() != "first" {
		t.Fatal("changed credentials under a running turn")
	}
	ls.finishTurn()
	if ls.agent.reviewerKey(t.Context()) == previousReviewer {
		t.Fatal("account switch reused an approval reviewer from the previous profile")
	}
	if ls.agent.ClaudeAccount() != "second" {
		t.Fatal("did not apply the selected account at the boundary")
	}
	if _, err := ls.agent.RunTurn(t.Context(), "second turn"); err != nil {
		t.Fatal(err)
	}
	header, messages, _, err := LoadSession(ls.id)
	if err != nil || header.ClaudeAccount != "second" || header.ClaudeSessionID != before.ClaudeSessionID || header.ClaudeTranscriptPath != before.ClaudeTranscriptPath || len(messages) != 4 {
		t.Fatalf("conversation changed: header=%+v messages=%d error=%v", header, len(messages), err)
	}
	if _, err := runner.HandleSlashCommand(t.Context(), "usage", ""); err != nil {
		t.Fatal(err)
	}
	accounts, err := settledClaudeAccounts(t, rig, runner)
	if err != nil || len(accounts) != 3 {
		t.Fatalf("accounts=%v %v", accounts, err)
	}
	for _, a := range accounts {
		if a.Error != "" || a.FiveHourUsedPercent == nil || a.WeeklyUsedPercent == nil || *a.WeeklyUsedPercent != 99 {
			t.Fatalf("account usage=%+v", a)
		}
	}
	reviewer := ls.agent.newReviewer("")
	if reviewer.ClaudeAccount() != "second" {
		t.Fatal("approval reviewer uses another account")
	}
	reviewer.Close(t.Context())
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{ClaudeAccount: new("first"), PersistClaudeAccount: true}, true); err != nil {
		t.Fatal(err)
	}
	if settings.LoadCode().ClaudeAccount != "second" || ls.agent.ClaudeAccount() != "first" {
		t.Fatal("remote account selection changed the host default or did not change the session")
	}
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{ClaudeAccount: new("second")}, false); err != nil {
		t.Fatal(err)
	}
	if got := announced(ls.agent); !slices.Equal(got[max(len(got)-2, 0):], []string{"Claude Code account: first", "Claude Code account: second"}) {
		t.Fatalf("account switches announced %q, want each in the panel's words", got)
	}
	if err := runner.SelectClaudeAccount(t.Context(), "missing"); err == nil || ls.agent.ClaudeAccount() != "second" {
		t.Fatal("missing profile changed the account")
	}
	runner.Close()
	rig.server.shutdownAll("other")
	server := newAppServer(t.Context(), rig.sdk, "test")
	defer server.shutdownAll("other")
	resumed, err := server.createSession(ls.id, serverapi.CreateSessionRequest{Workspace: rig.ws}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.agent.ClaudeAccount() != "second" {
		t.Fatal("daemon restart lost the selected account")
	}
	if _, err := resumed.agent.RunTurn(t.Context(), "after restart"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	usedSecond, explicitResume := false, false
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		var entry struct {
			Profile string   `json:"profile"`
			Args    []string `json:"args"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil {
			t.Fatal("invalid helper log")
		}
		if filepath.Base(entry.Profile) == "second" {
			usedSecond = true
			for i, arg := range entry.Args {
				if arg == "--resume" && i+1 < len(entry.Args) && entry.Args[i+1] == before.ClaudeTranscriptPath {
					explicitResume = true
				}
			}
		}
	}
	if !usedSecond || !explicitResume {
		t.Fatal("the selected profile and explicit transcript were not passed to Claude")
	}
}

// The account is the whole session's, so the main session files a switch made in a subagent's view, which still shows it too.
func TestClaudeAccountSwitchedFromASubagentIsTheSessions(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	for _, name := range []string{"first", "second"} {
		_, err := claudecode.AccountConfig(name, true)
		require.NoError(t, err)
	}
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", ClaudeAccount: "first"}, false, false)
	require.NoError(t, err)
	root := ls.agent
	child := root.newChildAgent(root, childSpec{taskId: "task-1", model: root.Model(), workspace: root.workspace, mode: permissions.ModeReadOnly})

	out, err := child.HandleSlashCommand(t.Context(), "claude-code", "use second")
	require.NoError(t, err)
	require.Equal(t, "Claude Code account: second", out)
	require.Equal(t, "second", root.ClaudeAccount())
	require.Contains(t, announced(root), "Claude Code account: second")
	require.Empty(t, announced(child))
	var told []string
	ls.mu.Lock()
	for _, ev := range ls.events {
		if ev.Type == "notice" && ev.Recorded {
			told = append(told, ev.Content)
		}
	}
	ls.mu.Unlock()
	require.Contains(t, told, "Claude Code account: second", "the windows were not told")
}

func TestLaunchFollowsTheLastBackendAndKeepsEachModel(t *testing.T) {
	installClaudeTestBinary(t)
	rig := newClientTestRig(t)
	if err := SaveLastModel("o:p/native"); err != nil {
		t.Fatal(err)
	}
	if err := SaveLastModel("claude-code/haiku"); err != nil {
		t.Fatal(err)
	}
	prefs := LoadSettings(rig.ws)
	if nativeModelPreference(prefs) != "o:p/native" || claudeModelPreference(prefs) != "claude-code/haiku" {
		t.Fatalf("preferences=%+v", prefs)
	}
	for _, backend := range []string{"", "native", "claude-code"} {
		ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: backend}, false, false)
		if err != nil {
			t.Fatal(err)
		}
		want := "o:p/native"
		if backend != "native" {
			want = "claude-code/haiku"
		}
		if ls.agent.Model() != want {
			t.Fatalf("backend %q selected %s", backend, ls.agent.Model())
		}
	}
	if err := SaveLastModel("o:p/native"); err != nil {
		t.Fatal(err)
	}
	if ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws}, false, false); err != nil || ls.agent.Model() != "o:p/native" {
		t.Fatalf("after choosing a platform model: %v", err)
	}
	if err := SaveLastModel("claude-code/haiku"); err != nil {
		t.Fatal(err)
	}
	if ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Allocation: "a"}, false, false); err != nil || ls.agent.Model() != "o:p/native" {
		t.Fatalf("an allocation without a model did not start on the platform model: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws}, false, false); err != nil || ls.agent.Model() != "o:p/native" {
		t.Fatalf("Claude Code no longer installed: %v", err)
	}
	legacy := settings.CodeSettings{Model: "claude-code/opus"}
	if nativeModelPreference(legacy) != "" {
		t.Fatal("an old Claude default escaped into native launch")
	}
	if err := settings.SaveCodeModel("claude-code/opus"); err != nil {
		t.Fatal(err)
	}
	deferred := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: "native"}, rig.ws, false)
	defer deferred.Close()
	if deferred.SessionId() != "" || deferred.Model() != "" {
		t.Fatal("a missing native model did not leave the initial picker pending")
	}
}

func TestBackendSwitchKeepsConversationAndWaitsForTurn(t *testing.T) {
	requests := make(chan []parallelworks.ChatMessage, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "completions") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		var body struct {
			Messages []parallelworks.ChatMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		for _, message := range body.Messages {
			if message.Role == "user" && contentText(message.Content) == "new platform turn" {
				requests <- body.Messages
				break
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"platform-answer-marker\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer model.Close()
	rig := newClientTestRigWithModel(t, model.URL)
	installClaudeTestBinary(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	ls := rig.server.get(id)
	if _, err := ls.agent.RunTurn(t.Context(), "original conversation"); err != nil {
		t.Fatal(err)
	}
	ls.agent.appendMessage(parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new("platform_call"), Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":"history.txt"}`}}}})
	ls.agent.appendMessage(parallelworks.ChatMessage{Role: "tool", ToolCallID: new("platform_call"), Content: "platform-tool-result-marker"})
	before := len(ls.agent.snapshotMessages())
	startTestTurn(ls)
	runner.SetModel("claude-code/default")
	if serverapi.IsClaudeModel(ls.agent.Model()) {
		t.Fatal("changed runtime under a running turn")
	}
	ls.finishTurn()
	if runner.SessionId() != id || !serverapi.IsClaudeModel(ls.agent.Model()) || len(ls.agent.snapshotMessages()) != before {
		t.Fatal("backend change replaced the conversation")
	}
	t.Setenv("PW_CLAUDE_TOOL_HISTORY_TEST", "1")
	if _, err := ls.agent.RunTurn(t.Context(), "continue on Claude"); err != nil {
		t.Fatal(err)
	}
	first := headerCopy(ls.agent)
	data, err := os.ReadFile(first.ClaudeTranscriptPath)
	if err != nil || !strings.Contains(string(data), "original conversation") || !strings.Contains(string(data), "platform-tool-result-marker") || !strings.Contains(string(data), `"tool_result"`) {
		t.Fatalf("Claude did not import the original history: %v", err)
	}
	runner.SetModel("o:p/native")
	if runner.SessionId() != id || ls.agent.Model() != "o:p/native" || headerCopy(ls.agent).ClaudeSessionID != "" {
		t.Fatal("switch back lost the session or kept stale native history")
	}
	skipModelMetadata(ls.agent)
	if _, err := ls.agent.RunTurn(t.Context(), "new platform turn"); err != nil {
		t.Fatal(err)
	}
	nativeMessages := <-requests
	found := false
	for _, message := range nativeMessages {
		if message.Role == "tool" && message.ToolCallID != nil && *message.ToolCallID == "claude_call" && contentText(message.Content) == "claude-tool-result-marker" {
			found = true
		}
	}
	if !found {
		t.Fatal("platform request lost Claude's tool result role or identity")
	}
	t.Setenv("PW_CLAUDE_TOOL_HISTORY_TEST", "")
	runner.SetModel("claude-code/default")
	if _, err := ls.agent.RunTurn(t.Context(), "back to Claude"); err != nil {
		t.Fatal(err)
	}
	second := headerCopy(ls.agent)
	data, err = os.ReadFile(second.ClaudeTranscriptPath)
	if err != nil || second.ClaudeSessionID == first.ClaudeSessionID || !strings.Contains(string(data), "continue on Claude") || !strings.Contains(string(data), "new platform turn") {
		t.Fatalf("repeated switching resumed stale history: %v", err)
	}
	header, messages, _, err := LoadSession(id)
	if err != nil || header.Model != "claude-code/default" || len(messages) != 12 {
		t.Fatalf("saved conversation changed: %d messages, %v", len(messages), err)
	}
	runner.Close()
	rig.server.shutdownAll("other")
	resumedServer := newAppServer(t.Context(), rig.sdk, "test")
	defer resumedServer.shutdownAll("other")
	resumed, err := resumedServer.createSession(id, serverapi.CreateSessionRequest{Workspace: rig.ws}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if headerCopy(resumed.agent).ClaudeSessionID != second.ClaudeSessionID {
		t.Fatal("restart lost native history identity")
	}
	if _, err := resumed.agent.RunTurn(t.Context(), "after restart"); err != nil {
		t.Fatal(err)
	}
	if headerCopy(resumed.agent).ClaudeSessionID != second.ClaudeSessionID {
		t.Fatal("unchanged history was imported twice after restart")
	}
}

func TestClaudeCatalogWorksBeforeTheFirstSessionAndUsesProfileCaches(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	account := "giraffesyo@pw"
	deferred := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: "native"}, rig.ws, false)
	defer deferred.Close()
	if models, err := deferred.LocalModels(t.Context(), false); err != nil || len(models) == 0 {
		t.Fatalf("initial discovery=%v %v", models, err)
	}
	if _, err := claudecode.AccountConfig(account, true); err != nil {
		t.Fatal(err)
	}
	if err := deferred.SelectClaudeAccount(t.Context(), account); err != nil {
		t.Fatal(err)
	}
	if deferred.ClaudeAccount() != account {
		t.Fatal("initial account selection was lost")
	}
	deferred.SetModel("claude-code/default")
	if deferred.Model() != "claude-code/default" || deferred.ClaudeAccount() != account {
		t.Fatal("initial picker lost the selected Claude profile")
	}
	if got := announced(rig.server.get(deferred.SessionId()).agent); !slices.Equal(got, []string{"Claude Code account: " + account, "Model: Default (recommended)"}) {
		t.Fatalf("the session announced %q, want the account and the model picked before it existed", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := deferred.LocalModels(ctx, true); err == nil {
		t.Fatal("ignored canceled discovery")
	}
	if rig.server.claudeModels.forAccount(account) == rig.server.claudeModels.forAccount("default") {
		t.Fatal("profile catalogs share one cache")
	}
}

func TestNativeStartupOpensPickerWhenOnlyAClaudeDefaultExists(t *testing.T) {
	old := mainAgentDef
	mainAgentDef = nil
	t.Cleanup(func() { mainAgentDef = old })
	legacy := settings.CodeSettings{Model: "claude-code/haiku"}
	for _, backend := range []string{"", "native"} {
		spec := sessionSpec{create: serverapi.CreateSessionRequest{Backend: backend}}
		if !spec.needsModelAtLaunch(legacy) {
			t.Fatalf("backend %q did not open the model picker", backend)
		}
		if spec.needsModelAtLaunch(settings.CodeSettings{Model: "o:p/native"}) {
			t.Fatal("forgot a saved native model")
		}
	}
	if (sessionSpec{resumeId: "saved-claude"}).needsModelAtLaunch(legacy) {
		t.Fatal("resume discarded its recorded backend")
	}
	if (sessionSpec{create: serverapi.CreateSessionRequest{Backend: "claude-code"}}).needsModelAtLaunch(legacy) {
		t.Fatal("explicit Claude launch opened the native picker")
	}
}

func TestClaudeStartedSessionCanUsePlatformToolsAndAllocation(t *testing.T) {
	installClaudeTestBinary(t)
	rig := newClientTestRig(t)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("org:platform/model")}, true); err == nil {
		t.Fatal("remote model selection bypassed the allocation requirement")
	}
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("org:platform/model")}, false); err != nil {
		t.Fatalf("local model selection could not open the allocation picker: %v", err)
	}
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Allocation: new("research")}, false); err != nil {
		t.Fatal(err)
	}
	if ls.agent.taskDisabled() || ls.agent.currentTools().tool("Task") == nil || ls.agent.Allocation() != "research" {
		t.Fatal("Claude startup discarded platform configuration")
	}
}

func TestNamedClaudeAccountRequiresDaemonSupport(t *testing.T) {
	posted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/status" {
			fmt.Fprint(w, `{"protocolVersion":2}`)
			return
		}
		posted = true
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	conn := newDaemonConn(func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(server.URL, "http://"))
	})
	_, err := conn.createSession(t.Context(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "claude-code/default", ClaudeAccount: "work"})
	if err == nil || !strings.Contains(err.Error(), "restart") || posted {
		t.Fatalf("old daemon accepted an account it cannot isolate: %v", err)
	}
}

func TestClaudeAccountsReportSignInRequired(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_AUTH_SIGNED_OUT", "1")
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: "native"}, rig.ws, false)
	defer runner.Close()
	accounts, err := settledClaudeAccounts(t, rig, runner)
	if err != nil || len(accounts) != 1 || !accounts[0].SignInRequired {
		t.Fatalf("sign-in state was lost over the daemon protocol: %+v %v", accounts, err)
	}
}

func TestClaudeAccountsReportResetTimes(t *testing.T) {
	for _, test := range []struct {
		name  string
		usage string
		known bool
	}{
		{name: "structured", usage: claudeUsageFixture, known: true},
		{name: "legacy", usage: `{"rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":0,"resets_at":"2099-10-29T02:00:00Z"},"seven_day":{"utilization":99,"resets_at":"2099-10-30T17:00:00Z"}}}`, known: true},
		{name: "scoped only", usage: `{"rate_limits_available":true,"rate_limits":{"limits":[{"kind":"weekly_scoped","percent":12,"resets_at":"2026-10-30T17:00:00Z","scope":{"model":{"display_name":"Fable"}}}]}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig := newClientTestRig(t)
			installClaudeTestBinary(t)
			t.Setenv("PW_CLAUDE_USAGE_JSON", test.usage)
			runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: "native"}, rig.ws, false)
			defer runner.Close()
			accounts, err := settledClaudeAccounts(t, rig, runner)
			if err != nil || len(accounts) != 1 || accounts[0].Error != "" {
				t.Fatalf("accounts=%+v %v", accounts, err)
			}
			a := accounts[0]
			if !test.known {
				if a.FiveHourUsedPercent != nil || a.WeeklyUsedPercent != nil || a.FiveHourResetsAt != nil || a.WeeklyResetsAt != nil {
					t.Fatalf("scoped limit became a global quota: %+v", a)
				}
				return
			}
			if a.FiveHourUsedPercent == nil || *a.FiveHourUsedPercent != 0 || a.WeeklyUsedPercent == nil || *a.WeeklyUsedPercent != 99 || a.FiveHourResetsAt == nil || !a.FiveHourResetsAt.Equal(time.Date(2099, 10, 29, 2, 0, 0, 0, time.UTC)) || a.WeeklyResetsAt == nil || !a.WeeklyResetsAt.Equal(time.Date(2099, 10, 30, 17, 0, 0, 0, time.UTC)) {
				t.Fatalf("usage/reset data was lost over the daemon protocol: %+v", a)
			}
		})
	}
}

func TestClaudeAccountNamesOnlyReadSavedProfiles(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	logPath := filepath.Join(t.TempDir(), "claude-calls.jsonl")
	t.Setenv("PW_CLAUDE_PROFILE_LOG", logPath)
	if _, err := claudecode.AccountConfig("giraffesyo@pw", true); err != nil {
		t.Fatal(err)
	}
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: "native"}, rig.ws, false)
	defer runner.Close()
	names, err := runner.ClaudeAccountNames(t.Context())
	if err != nil || len(names) != 2 || names[0] != "default" || names[1] != "giraffesyo@pw" {
		t.Fatalf("saved account names=%v %v", names, err)
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatal("account completion launched Claude to read authentication or usage")
	}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/claude-code/account-names", nil)
	request.Header.Set("X-PW-User", "remote")
	response := httptest.NewRecorder()
	rig.server.handler().ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || strings.Contains(response.Body.String(), "giraffesyo@pw") {
		t.Fatal("remote account completion exposed host profiles")
	}
}

func TestClaudeAccountCompletionNeedsDaemonWithNamesEndpoint(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	runner := &ClientRunner{conn: newDaemonConn(func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(server.URL, "http://"))
	})}
	_, err := runner.ClaudeAccountNames(t.Context())
	if err == nil || !strings.Contains(err.Error(), "restart the piko daemon") {
		t.Fatalf("old daemon did not offer the restart action: %v", err)
	}
}

func TestRemovingAClaudeAccountRefusesWhileASessionUsesIt(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	for _, name := range []string{"work@pw", "spare"} {
		_, err := claudecode.AccountConfig(name, true)
		require.NoError(t, err)
	}
	noSaveErr(t, settings.SaveCodeClaudeAccount("spare"))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet", ClaudeAccount: "work@pw"}, false, false)
	require.NoError(t, err)
	remove := func(name, user string) int {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/v1/claude-code/accounts/"+name, nil)
		if user != "" {
			request.Header.Set("X-PW-User", user)
		}
		response := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(response, request)
		return response.Code
	}
	require.Equal(t, http.StatusConflict, remove("work@pw", ""))
	require.Equal(t, http.StatusForbidden, remove("spare", "remote"))

	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: "native"}, rig.ws, false)
	defer runner.Close()
	require.NoError(t, runner.RemoveClaudeAccount(t.Context(), "spare"))
	names, err := claudecode.Accounts()
	require.NoError(t, err)
	require.Equal(t, []string{"default", "work@pw"}, names)
	require.Empty(t, settings.LoadCode().ClaudeAccount, "new sessions still default to the removed account")
	require.Equal(t, "work@pw", ls.agent.ClaudeAccount())

	// A conversation whose profile is gone, its transcript with it, can still move to another account.
	work, err := claudecode.AccountConfig("work@pw", false)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(strings.TrimPrefix(work.Env[len(work.Env)-1], "CLAUDE_CONFIG_DIR=")))
	ls.agent.headerMu.Lock()
	ls.agent.sessionHeaderLocked().ClaudeSessionID = "native-session"
	ls.agent.headerMu.Unlock()
	require.NoError(t, ls.agent.prepareClaudeAccount(t.Context(), "default"))
	ls.agent.headerMu.Lock()
	require.Empty(t, ls.agent.sessionHeaderLocked().ClaudeSessionID, "the next turn would resume a transcript that no longer exists")
	ls.agent.headerMu.Unlock()
}

func TestRemovingTheAccountHoldingAConversationsTranscriptRebuildsItFromHistory(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	_, err := claudecode.AccountConfig("work", true)
	require.NoError(t, err)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", ClaudeAccount: "work"}, false, false)
	require.NoError(t, err)
	_, err = ls.agent.RunTurn(t.Context(), "first turn")
	require.NoError(t, err)
	require.NoError(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{ClaudeAccount: new("default")}, false))
	before := headerCopy(ls.agent)
	require.NotEmpty(t, before.ClaudeTranscriptPath)

	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: "native"}, rig.ws, false)
	defer runner.Close()
	require.NoError(t, runner.RemoveClaudeAccount(t.Context(), "work"))
	require.NoFileExists(t, before.ClaudeTranscriptPath)

	_, err = ls.agent.RunTurn(t.Context(), "second turn")
	require.NoError(t, err)
	require.NotEqual(t, before.ClaudeSessionID, headerCopy(ls.agent).ClaudeSessionID)
}

func TestRemovingTheAccountANewSessionWouldUseFallsBackToDefault(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	_, err := claudecode.AccountConfig("spare", true)
	require.NoError(t, err)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: "claude-code", ClaudeAccount: "spare"}, rig.ws, false)
	defer runner.Close()
	require.NoError(t, runner.SelectClaudeAccount(t.Context(), "spare"))
	require.NoError(t, runner.RemoveClaudeAccount(t.Context(), "spare"))
	require.Equal(t, "default", runner.ClaudeAccount())
}

func TestRemoteCallerRemovesAClaudeAccountUnderRemoteStartPolicy(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	for _, name := range []string{"work", "spare"} {
		_, err := claudecode.AccountConfig(name, true)
		require.NoError(t, err)
	}
	subject := "user:owner@platform.test"
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return subject }
	t.Cleanup(func() { currentPlatformSubject = previous })
	_, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet", ClaudeAccount: "work"}, false, false)
	require.NoError(t, err)
	viaAgent := false
	remove := func(name string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/v1/claude-code/accounts/"+name, nil)
		request.Header.Set(serverapi.UserHeader, "owner")
		if viaAgent {
			request.Header.Set(serverapi.ViaAgentHeader, "1")
		}
		response := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(response, request)
		return response
	}
	refused := func(name, code string) {
		t.Helper()
		response := remove(name)
		require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
		require.Contains(t, response.Body.String(), code)
	}

	refused("spare", "remote_start_off")
	viaAgent = true
	busy := remove("work")
	require.Equal(t, http.StatusConflict, busy.Code, busy.Body.String())
	require.Contains(t, busy.Body.String(), "claude_account_in_use")
	subject = ""
	refused("spare", "owner_mismatch")
	viaAgent = false
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	refused("spare", "owner_mismatch")
	subject = "user:owner@platform.test"

	inUse := remove("work")
	require.Equal(t, http.StatusConflict, inUse.Code, inUse.Body.String())
	require.Contains(t, inUse.Body.String(), "claude_account_in_use")
	require.Equal(t, http.StatusUnprocessableEntity, remove("default").Code)
	require.Equal(t, http.StatusNotFound, remove("missing").Code)

	removed := remove("spare")
	require.Equal(t, http.StatusNoContent, removed.Code, removed.Body.String())
	names, err := claudecode.Accounts()
	require.NoError(t, err)
	require.Equal(t, []string{"default", "work"}, names)

	status, err := newDaemonConn(rig.dial).status(t.Context())
	require.NoError(t, err)
	require.True(t, status.ClaudeAccountRemove)
}

func TestRemovingAClaudeAccountIsAtomicWithStartingToUseIt(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	gate := t.TempDir()
	t.Setenv("PW_CLAUDE_TEST_LOGOUT_GATE", gate)
	_, err := claudecode.AccountConfig("spare", true)
	require.NoError(t, err)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet"}, false, false)
	require.NoError(t, err)
	remove := func() *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/v1/claude-code/accounts/spare", nil)
		response := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(response, request)
		return response
	}

	// A claim taken before the removal checks keeps the account.
	release, err := claudeAccountUse.claim("spare")
	require.NoError(t, err)
	held := remove()
	require.Equal(t, http.StatusConflict, held.Code, held.Body.String())
	require.Contains(t, held.Body.String(), string(problems.ClaudeAccountInUse.Code))
	release()

	removed := make(chan *httptest.ResponseRecorder, 1)
	var removal sync.WaitGroup
	removal.Go(func() { removed <- remove() })
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(gate, "release"), nil, 0o600)
		removal.Wait()
	})
	testwait.For(t, "the removal to reach its sign-out", func() bool {
		_, err := os.Stat(filepath.Join(gate, "started"))
		return err == nil
	})

	// While it signs the account out, nothing can start using it.
	removing := func(err error) {
		t.Helper()
		failure, ok := errors.AsType[*problem.Problem](err)
		require.True(t, ok, "%v", err)
		require.Equal(t, problems.ClaudeAccountRemoving.Code, failure.Code)
	}
	removing(ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{ClaudeAccount: new("spare")}, false))
	_, err = ls.agent.HandleSlashCommand(t.Context(), "claude-code", "use spare")
	removing(err)
	_, err = rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet", ClaudeAccount: "spare"}, false, false)
	removing(err)
	_, err = rig.server.startClaudeLogin(t.Context(), "", "", "spare", 80, 24)
	removing(err)
	require.Equal(t, "default", claudecode.AccountName(ls.agent.ClaudeAccount()))

	require.NoError(t, os.WriteFile(filepath.Join(gate, "release"), nil, 0o600))
	response := <-removed
	require.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	names, err := claudecode.Accounts()
	require.NoError(t, err)
	require.Equal(t, []string{"default"}, names)
	reuse, err := claudeAccountUse.claim("spare")
	require.NoError(t, err, "a finished removal still refuses the name")
	reuse()
}

func TestClaudeAccountsSendOnlyAFixedMessageOffTheComputer(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	noSaveErr(t, settings.SaveCodeRemoteStart(true))
	leak := "Claude Code exited: OAuth token sk-ant-secret in /Users/someone/.claude/.credentials.json"
	rig.server.claudeUsage = newClaudeUsageCache(t.Context(), func(_ context.Context, name string) claudeUsageRead {
		if name == "default" {
			return claudeUsageRead{account: serverapi.ClaudeAccount{Name: name}, err: errors.New(leak)}
		}
		return claudeUsageRead{account: serverapi.ClaudeAccount{Name: name}, err: fmt.Errorf("%s: %w", leak, claudecode.ErrTimedOut)}
	})
	_, err := claudecode.AccountConfig("slow", true)
	require.NoError(t, err)
	accounts := func(user string) (string, []serverapi.ClaudeAccount) {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/claude-code/accounts", nil)
		if user != "" {
			request.Header.Set("X-PW-User", user)
		}
		response := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(response, request)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var out []serverapi.ClaudeAccount
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &out))
		return response.Body.String(), out
	}

	body, remote := accounts("owner")
	require.NotContains(t, body, "sk-ant")
	require.NotContains(t, body, ".credentials")
	require.Equal(t, string(problems.ClaudeUsageUnavailable.Code), remote[0].ErrorCode)
	require.Equal(t, "Claude Code could not report this account's usage; try again later", remote[0].Error)
	require.Equal(t, string(problems.ClaudeTimedOut.Code), remote[1].ErrorCode)
	require.Equal(t, "Claude Code did not answer in time; try again", remote[1].Error)

	_, local := accounts("")
	require.Equal(t, leak, local[0].Error, "the computer's own user sees what failed")
	require.Equal(t, string(problems.ClaudeUsageUnavailable.Code), local[0].ErrorCode)
}

func TestATerminalSignInHoldsItsAccountAgainstRemoval(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	_, err := claudecode.AccountConfig("spare", true)
	require.NoError(t, err)
	remove := func() *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/v1/claude-code/accounts/spare", nil)
		response := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(response, request)
		return response
	}
	held := func() bool {
		claudeAccountUse.mu.Lock()
		defer claudeAccountUse.mu.Unlock()
		return claudeAccountUse.held[claudeAccountKey("spare")] > 0
	}

	release, err := newDaemonConn(rig.dial).holdClaudeAccount(t.Context(), "spare")
	require.NoError(t, err)
	refused := remove()
	require.Equal(t, http.StatusConflict, refused.Code, refused.Body.String())
	require.Contains(t, refused.Body.String(), string(problems.ClaudeAccountInUse.Code))
	release()
	testwait.For(t, "the finished sign-in to let go of its account", func() bool { return !held() })

	// A terminal that dies mid sign-in drops its connection, which lets go too.
	var conns []net.Conn
	var connsMu sync.Mutex
	crashing := newDaemonConn(func(ctx context.Context) (net.Conn, error) {
		conn, err := rig.dial(ctx)
		if err == nil {
			connsMu.Lock()
			conns = append(conns, conn)
			connsMu.Unlock()
		}
		return conn, err
	})
	_, err = crashing.holdClaudeAccount(t.Context(), "spare")
	require.NoError(t, err)
	require.True(t, held())
	connsMu.Lock()
	for _, conn := range conns {
		require.NoError(t, conn.Close())
	}
	connsMu.Unlock()
	testwait.For(t, "a dropped terminal to let go of its account", func() bool { return !held() })
	removed := remove()
	require.Equal(t, http.StatusNoContent, removed.Code, removed.Body.String())

	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, claudeAccountHoldPath("spare"), nil)
	request.Header.Set("X-PW-User", "someone")
	remote := httptest.NewRecorder()
	rig.server.handler().ServeHTTP(remote, request)
	require.NotEqual(t, http.StatusOK, remote.Code, "only the host's own terminal holds an account")
	require.False(t, held())
}

func TestRemovalSeesAHeldSwitchUntilItLands(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	_, err := claudecode.AccountConfig("spare", true)
	require.NoError(t, err)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet"}, false, false)
	require.NoError(t, err)
	ls.mu.Lock()
	ls.turnActive = true
	ls.mu.Unlock()
	require.True(t, ls.holdForTurn(serverapi.SessionSettingsPatch{ClaudeAccount: new("spare")}))

	// Between leaving the hold and becoming current, the account is in neither place a removal looks at but its claim.
	var switching int
	apply := applyHeldSettings
	applyHeldSettings = func(a *Agent, p serverapi.SessionSettingsPatch) {
		switching++
		require.Nil(t, a.heldTurnSettings().ClaudeAccount)
		require.NotEqual(t, "spare", a.ClaudeAccount())
		_, err := claudeAccountUse.reserve("spare", func() bool { return rig.server.claudeAccountInUse("spare") })
		failure, ok := errors.AsType[*problem.Problem](err)
		require.True(t, ok, "a removal reserved the account mid-switch: %v", err)
		require.Equal(t, problems.ClaudeAccountInUse.Code, failure.Code)
		apply(a, p)
	}
	t.Cleanup(func() { applyHeldSettings = apply })
	ls.mu.Lock()
	ls.turnActive = false
	ls.mu.Unlock()
	ls.lockSettled()
	ls.mu.Unlock()
	require.Equal(t, 1, switching)
	require.Equal(t, "spare", ls.agent.ClaudeAccount())
}

func TestClaimsFoldAccountNameCase(t *testing.T) {
	release, err := claudeAccountUse.claim("Spare")
	require.NoError(t, err)
	_, err = claudeAccountUse.reserve("spare", func() bool { return false })
	failure, ok := errors.AsType[*problem.Problem](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, problems.ClaudeAccountInUse.Code, failure.Code)
	release()
	done, err := claudeAccountUse.reserve("spare", func() bool { return false })
	require.NoError(t, err)
	_, err = claudeAccountUse.claim("SPARE")
	failure, ok = errors.AsType[*problem.Problem](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, problems.ClaudeAccountRemoving.Code, failure.Code)
	done()
	require.True(t, sameClaudeAccount("Work", "work"))
	require.True(t, sameClaudeAccount("", "Default"))
}

func TestRemovingDefaultIsRefusedWithoutReservingIt(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/v1/claude-code/accounts/default", nil)
	response := httptest.NewRecorder()
	rig.server.handler().ServeHTTP(response, request)
	require.Equal(t, http.StatusUnprocessableEntity, response.Code, response.Body.String())
	claudeAccountUse.mu.Lock()
	defer claudeAccountUse.mu.Unlock()
	require.Empty(t, claudeAccountUse.removing)
}
