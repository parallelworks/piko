package piko

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func newRoutesTestServer(t *testing.T) *appServer {
	t.Helper()
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { s.shutdownAll("other") })
	return s
}

func serveLocal(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), method, path, nil))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	return recorder
}

// Every route the daemon serves, with the OpenAPI operation id of each huma operation.
var daemonRoutes = []string{
	"DELETE /v1/antigravity/accounts/{name} delete-v1-antigravity-accounts-by-name",
	"DELETE /v1/antigravity/logins/{loginId} delete-v1-antigravity-logins-by-login-id",
	"DELETE /v1/claude-code/accounts/{name} delete-v1-claude-code-accounts-by-name",
	"DELETE /v1/claude-code/logins/{loginId} delete-v1-claude-code-logins-by-login-id",
	"DELETE /v1/sessions/{id} delete-v1-sessions-by-id",
	"DELETE /v1/sessions/{id}/archive delete-v1-sessions-by-id-archive",
	"DELETE /v1/sessions/{id}/group delete-v1-sessions-by-id-group",
	"DELETE /v1/sessions/{id}/pin delete-v1-sessions-by-id-pin",
	"DELETE /v1/sessions/{id}/queued/{turnId} delete-v1-sessions-by-id-queued-by-turn-id",
	"GET /openapi-3.0.json",
	"GET /openapi-3.0.yaml",
	"GET /openapi.json",
	"GET /openapi.yaml",
	"GET /schemas/{schema}",
	"GET /v1/antigravity/accounts list-v1-antigravity-accounts",
	"GET /v1/antigravity/logins/{loginId} get-v1-antigravity-logins-by-login-id",
	"GET /v1/antigravity/models list-v1-antigravity-models",
	"GET /v1/claude-code/account-names list-v1-claude-code-account-names",
	"GET /v1/claude-code/accounts list-v1-claude-code-accounts",
	"GET /v1/claude-code/logins/{loginId} get-v1-claude-code-logins-by-login-id",
	"GET /v1/claude-code/models list-v1-claude-code-models",
	"GET /v1/directories get-v1-directories",
	"GET /v1/events",
	"GET /v1/inference/models get-v1-inference-models",
	"GET /v1/palette get-v1-palette",
	"GET /v1/remote-policy get-v1-remote-policy",
	"GET /v1/sessions list-v1-sessions",
	"GET /v1/sessions/{id} get-v1-sessions-by-id",
	"GET /v1/sessions/{id}/antigravity/accounts list-v1-sessions-by-id-antigravity-accounts",
	"GET /v1/sessions/{id}/antigravity/models list-v1-sessions-by-id-antigravity-models",
	"GET /v1/sessions/{id}/checkpoints list-v1-sessions-by-id-checkpoints",
	"GET /v1/sessions/{id}/checkpoints/{checkpointId}/files get-v1-sessions-by-id-checkpoints-by-checkpoint-id-files",
	"GET /v1/sessions/{id}/claude-code/accounts list-v1-sessions-by-id-claude-code-accounts",
	"GET /v1/sessions/{id}/diff get-v1-sessions-by-id-diff",
	"GET /v1/sessions/{id}/events",
	"GET /v1/sessions/{id}/file get-v1-sessions-by-id-file",
	"GET /v1/sessions/{id}/files list-v1-sessions-by-id-files",
	"GET /v1/sessions/{id}/github-images/{asset} list-v1-sessions-by-id-github-images-by-asset",
	"GET /v1/sessions/{id}/history get-v1-sessions-by-id-history",
	"GET /v1/sessions/{id}/hooks get-v1-sessions-by-id-hooks",
	"GET /v1/sessions/{id}/images/{ref} list-v1-sessions-by-id-images-by-ref",
	"GET /v1/sessions/{id}/inference/models get-v1-sessions-by-id-inference-models",
	"GET /v1/sessions/{id}/mcp list-v1-sessions-by-id-mcp",
	"GET /v1/sessions/{id}/mcp-prompts/{name} get-v1-sessions-by-id-mcp-prompts-by-name",
	"GET /v1/sessions/{id}/models list-v1-sessions-by-id-models",
	"GET /v1/sessions/{id}/palette get-v1-sessions-by-id-palette",
	"GET /v1/sessions/{id}/permission-rules get-v1-sessions-by-id-permission-rules",
	"GET /v1/sessions/{id}/plan get-v1-sessions-by-id-plan",
	"GET /v1/sessions/{id}/pull-requests get-v1-sessions-by-id-pull-requests",
	"GET /v1/sessions/{id}/review-denials list-v1-sessions-by-id-review-denials",
	"GET /v1/sessions/{id}/search get-v1-sessions-by-id-search",
	"GET /v1/sessions/{id}/shells list-v1-sessions-by-id-shells",
	"GET /v1/sessions/{id}/shells/{shellId}/output get-v1-sessions-by-id-shells-by-shell-id-output",
	"GET /v1/sessions/{id}/skills get-v1-sessions-by-id-skills",
	"GET /v1/sessions/{id}/state get-v1-sessions-by-id-state",
	"GET /v1/sessions/{id}/subagents list-v1-sessions-by-id-subagents",
	"GET /v1/sessions/{id}/subagents/{subId} get-v1-sessions-by-id-subagents-by-sub-id",
	"GET /v1/sessions/{id}/subagents/{subId}/history list-v1-sessions-by-id-subagents-by-sub-id-history",
	"GET /v1/sessions/{id}/subagents/{subId}/history/page get-v1-sessions-by-id-subagents-by-sub-id-history-page",
	"GET /v1/sessions/{id}/subagents/{subId}/search get-v1-sessions-by-id-subagents-by-sub-id-search",
	"GET /v1/sessions/{id}/transcript get-v1-sessions-by-id-transcript",
	"GET /v1/sessions/{id}/workspace-file get-v1-sessions-by-id-workspace-file",
	"GET /v1/sessions/{id}/worktree get-v1-sessions-by-id-worktree",
	"GET /v1/status get-v1-status",
	"PATCH /v1/remote-policy patch-v1-remote-policy",
	"PATCH /v1/sessions/{id}/settings patch-v1-sessions-by-id-settings",
	"POST /v1/antigravity/account post-v1-antigravity-account",
	"POST /v1/antigravity/accounts/{name}/hold",
	"POST /v1/antigravity/accounts/{name}/move post-v1-antigravity-accounts-by-name-move",
	"POST /v1/antigravity/accounts/{name}/rename post-v1-antigravity-accounts-by-name-rename",
	"POST /v1/antigravity/logins post-v1-antigravity-logins",
	"POST /v1/antigravity/logins/{loginId}/input post-v1-antigravity-logins-by-login-id-input",
	"POST /v1/claude-code/account post-v1-claude-code-account",
	"POST /v1/claude-code/accounts/{name}/hold",
	"POST /v1/claude-code/accounts/{name}/move post-v1-claude-code-accounts-by-name-move",
	"POST /v1/claude-code/accounts/{name}/rename post-v1-claude-code-accounts-by-name-rename",
	"POST /v1/claude-code/logins post-v1-claude-code-logins",
	"POST /v1/claude-code/logins/{loginId}/input post-v1-claude-code-logins-by-login-id-input",
	"POST /v1/daemon/successor",
	"POST /v1/images post-v1-images",
	"POST /v1/remote-policy/enable-existing post-v1-remote-policy-enable-existing",
	"POST /v1/sessions post-v1-sessions",
	"POST /v1/sessions/{id}/adopt",
	"POST /v1/sessions/{id}/approvals/{approvalId} post-v1-sessions-by-id-approvals-by-approval-id",
	"POST /v1/sessions/{id}/archive post-v1-sessions-by-id-archive",
	"POST /v1/sessions/{id}/attach post-v1-sessions-by-id-attach",
	"POST /v1/sessions/{id}/attachments post-v1-sessions-by-id-attachments",
	"POST /v1/sessions/{id}/branch post-v1-sessions-by-id-branch",
	"POST /v1/sessions/{id}/clear post-v1-sessions-by-id-clear",
	"POST /v1/sessions/{id}/command-output post-v1-sessions-by-id-command-output",
	"POST /v1/sessions/{id}/commands post-v1-sessions-by-id-commands",
	"POST /v1/sessions/{id}/compact post-v1-sessions-by-id-compact",
	"POST /v1/sessions/{id}/direction post-v1-sessions-by-id-direction",
	"POST /v1/sessions/{id}/direction/now post-v1-sessions-by-id-direction-now",
	"POST /v1/sessions/{id}/direction/withdraw post-v1-sessions-by-id-direction-withdraw",
	"POST /v1/sessions/{id}/directories/check post-v1-sessions-by-id-directories-check",
	"POST /v1/sessions/{id}/draft post-v1-sessions-by-id-draft",
	"POST /v1/sessions/{id}/fork post-v1-sessions-by-id-fork",
	"POST /v1/sessions/{id}/goal post-v1-sessions-by-id-goal",
	"POST /v1/sessions/{id}/handoff",
	"POST /v1/sessions/{id}/idle post-v1-sessions-by-id-idle",
	"POST /v1/sessions/{id}/images post-v1-sessions-by-id-images",
	"POST /v1/sessions/{id}/interrupt post-v1-sessions-by-id-interrupt",
	"POST /v1/sessions/{id}/mcp/{name}/enabled post-v1-sessions-by-id-mcp-by-name-enabled",
	"POST /v1/sessions/{id}/mcp/{name}/reconnect post-v1-sessions-by-id-mcp-by-name-reconnect",
	"POST /v1/sessions/{id}/messages post-v1-sessions-by-id-messages",
	"POST /v1/sessions/{id}/pin post-v1-sessions-by-id-pin",
	"POST /v1/sessions/{id}/plan post-v1-sessions-by-id-plan",
	"POST /v1/sessions/{id}/prompt-check post-v1-sessions-by-id-prompt-check",
	"POST /v1/sessions/{id}/reauthenticate post-v1-sessions-by-id-reauthenticate",
	"POST /v1/sessions/{id}/recap post-v1-sessions-by-id-recap",
	"POST /v1/sessions/{id}/rename post-v1-sessions-by-id-rename",
	"POST /v1/sessions/{id}/review-denials/{denialId}/approve post-v1-sessions-by-id-review-denials-by-denial-id-approve",
	"POST /v1/sessions/{id}/rewind post-v1-sessions-by-id-rewind",
	"POST /v1/sessions/{id}/shell post-v1-sessions-by-id-shell",
	"POST /v1/sessions/{id}/shell/background post-v1-sessions-by-id-shell-background",
	"POST /v1/sessions/{id}/shell/detach post-v1-sessions-by-id-shell-detach",
	"POST /v1/sessions/{id}/shells/{shellId}/stop post-v1-sessions-by-id-shells-by-shell-id-stop",
	"POST /v1/sessions/{id}/stop post-v1-sessions-by-id-stop",
	"POST /v1/sessions/{id}/subagents/clear post-v1-sessions-by-id-subagents-clear",
	"POST /v1/sessions/{id}/subagents/stop-all post-v1-sessions-by-id-subagents-stop-all",
	"POST /v1/sessions/{id}/subagents/{subId}/commands post-v1-sessions-by-id-subagents-by-sub-id-commands",
	"POST /v1/sessions/{id}/subagents/{subId}/direction post-v1-sessions-by-id-subagents-by-sub-id-direction",
	"POST /v1/sessions/{id}/subagents/{subId}/direction/now post-v1-sessions-by-id-subagents-by-sub-id-direction-now",
	"POST /v1/sessions/{id}/subagents/{subId}/direction/withdraw post-v1-sessions-by-id-subagents-by-sub-id-direction-withdraw",
	"POST /v1/sessions/{id}/subagents/{subId}/dismiss post-v1-sessions-by-id-subagents-by-sub-id-dismiss",
	"POST /v1/sessions/{id}/subagents/{subId}/messages post-v1-sessions-by-id-subagents-by-sub-id-messages",
	"POST /v1/sessions/{id}/subagents/{subId}/stop post-v1-sessions-by-id-subagents-by-sub-id-stop",
	"POST /v1/sessions/{id}/texts post-v1-sessions-by-id-texts",
	"POST /v1/sessions/{id}/worktree/exit post-v1-sessions-by-id-worktree-exit",
	"POST /v1/shutdown post-v1-shutdown",
	"POST /v1/upgrade post-v1-upgrade",
	"PUT /v1/sessions/{id}/group put-v1-sessions-by-id-group",
}

func TestDaemonRoutes(t *testing.T) {
	handler := newRoutesTestServer(t).handler()
	var spec struct {
		Paths map[string]map[string]struct {
			OperationId string `json:"operationId"`
		} `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(serveLocal(t, handler, http.MethodGet, "/openapi.json").Body.Bytes(), &spec))
	operations := map[string]string{}
	for path, methods := range spec.Paths {
		for method, op := range methods {
			operations[strings.ToUpper(method)+" "+path] = op.OperationId
		}
	}

	var got []string
	require.NoError(t, chi.Walk(handler.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		key := method + " " + route
		if id, ok := operations[key]; ok {
			delete(operations, key)
			key += " " + id
		}
		got = append(got, key)
		return nil
	}))
	slices.Sort(got)
	require.Empty(t, operations, "operations the router does not serve")
	require.Equal(t, daemonRoutes, got)
}

func TestDaemonStatusClaudeFields(t *testing.T) {
	for _, tc := range []struct {
		name               string
		installed, allowed bool
	}{
		{name: "claude missing and allowed", installed: false, allowed: true},
		{name: "claude installed and turned off here", installed: true, allowed: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newRoutesTestServer(t)
			bin := t.TempDir()
			if tc.installed {
				require.NoError(t, os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0700))
			}
			t.Setenv("PATH", bin)
			if !tc.allowed {
				path, err := settings.FilePath()
				require.NoError(t, err)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
				require.NoError(t, os.WriteFile(path, []byte(`{"disableClaudeCode":true}`), 0600))
			}
			require.Equal(t, tc.installed, claudecode.Installed())
			require.Equal(t, tc.allowed, !claudeCodeLocallyDisabled())

			var status map[string]any
			require.NoError(t, json.Unmarshal(serveLocal(t, s.handler(), http.MethodGet, "/v1/status").Body.Bytes(), &status))
			got := map[string]any{}
			for _, key := range []string{"claudeAccounts", "claudeLogin", "claudeAccountRemove", "claudeInstalled", "claudeCodeAllowed"} {
				if value, ok := status[key]; ok {
					got[key] = value
				}
			}
			want := map[string]any{"claudeAccounts": true, "claudeAccountRemove": true, "claudeCodeAllowed": tc.allowed}
			if tc.installed {
				want["claudeInstalled"] = true
			}
			if claudecode.LoginTerminalSupported() {
				want["claudeLogin"] = true
			}
			require.Equal(t, want, got)
		})
	}
}
