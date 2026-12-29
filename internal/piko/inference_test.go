package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/host/hosttest"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEndpointStreamsUseHostDestinationAndCredentials(t *testing.T) {
	setTestHome(t)
	t.Setenv("INFERENCE_TEST_TOKEN", "host-token")
	var platformRequests atomic.Int32
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		platformRequests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer platform.Close()
	client := parallelworks.NewClient(platform.URL, parallelworks.WithAuth(&parallelworks.BearerAuth{Token: "platform-token"}))
	for _, name := range []string{"lab", "cluster"} {
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "Bearer host-token", r.Header.Get("Authorization"))
			assert.Empty(t, r.Header.Get("X-Allocation"))
			var body map[string]any
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body)) {
				return
			}
			assert.Equal(t, "org/coder", body["model"])
			w.Header().Set("Content-Type", "text/event-stream")
			switch r.URL.Path {
			case "/custom/v1/chat/completions":
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", name)
			case "/custom/v1/responses":
				fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\"}}\n\n", name)
			default:
				t.Errorf("unexpected path %s", r.URL.Path)
			}
		}))
		defer endpoint.Close()
		require.NoError(t, inference.Add(name, inference.Endpoint{URL: endpoint.URL + "/custom/v1/", APIKeyEnv: "INFERENCE_TEST_TOKEN", Models: []inference.Model{{ID: "org/coder"}}}))
		for _, responses := range []bool{false, true} {
			result := inference.Collect(startTurnStream(t.Context(), client, "inference-server/"+name+"/org/coder", []parallelworks.ChatMessage{{Role: "user", Content: "hello"}}, nil, "platform-budget", "", inference.Transport{Responses: responses}), nil, nil, nil)
			require.NoError(t, result.Err)
			require.Equal(t, name, result.Content)
		}
	}
	require.Zero(t, platformRequests.Load())
	for _, model := range []string{"o:p/platform", "endpoint:lab/org/coder"} {
		result := inference.Collect(inference.Stream(t.Context(), client, model, nil, nil, "budget", "", inference.Transport{}), nil, nil, nil)
		require.NoError(t, result.Err)
	}
	require.Equal(t, int32(2), platformRequests.Load())
	require.NoError(t, inference.Remove("lab"))
	result := inference.Collect(inference.Stream(t.Context(), client, "inference-server/lab/org/coder", nil, nil, "", "", inference.Transport{}), nil, nil, nil)
	require.ErrorContains(t, result.Err, "not configured on this host")
	require.Equal(t, int32(2), platformRequests.Load(), "a removed endpoint must never fall through to ACTIVATE")
}

func TestEndpointAgentRunsToolsWithoutPlatformLogin(t *testing.T) {
	setTestHome(t)
	hosttest.UsePlatform(t, nil)
	client, err := codePlatformClient(t.Context())
	require.NoError(t, err)
	require.Empty(t, client.PlatformHost())
	var requests atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/chat/completions", r.URL.Path)
		var body struct {
			Model    string                      `json:"model"`
			Messages []parallelworks.ChatMessage `json:"messages"`
			Tools    []parallelworks.Tool        `json:"tools"`
		}
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body)) {
			return
		}
		assert.Equal(t, "coder", body.Model)
		w.Header().Set("Content-Type", "text/event-stream")
		if len(body.Tools) == 0 {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"Read sample"}}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		if requests.Add(1) == 1 {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"read-1","type":"function","function":{"name":"ReadFile","arguments":"{\"path\":\"sample.txt\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
		} else {
			found := false
			for _, message := range body.Messages {
				found = found || message.Role == "tool" && strings.Contains(chatcontent.Text(message.Content), "file evidence")
			}
			assert.True(t, found, "the tool result did not reach the endpoint")
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"verified"}}]}`+"\n\ndata: [DONE]\n\n")
		}
	}))
	defer endpoint.Close()
	require.NoError(t, inference.Add("lab", inference.Endpoint{URL: endpoint.URL + "/v1", Models: []inference.Model{{ID: "coder", ContextWindow: new(int64(32000)), ReasoningEfforts: []string{"low", "high"}}}}))
	workspace := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "sample.txt"), []byte("file evidence"), 0o600))
	agent := NewAgent(AgentConfig{Client: client, Model: "inference-server/lab/coder", Workspace: workspace, SessionId: NewSessionId(), Mode: permissions.ModeReadOnly})
	t.Cleanup(func() { _ = agent.Close(t.Context()) })
	answer, err := agent.RunTurn(t.Context(), "read sample.txt")
	require.NoError(t, err)
	require.Contains(t, answer, "verified")
	require.Equal(t, int32(2), requests.Load())
	require.Equal(t, int64(32000), agent.apiContextWindow)
	require.Equal(t, []string{"low", "high"}, agent.SupportedEfforts())
	header, _, _, err := LoadSession(agent.SessionId())
	require.NoError(t, err)
	require.Equal(t, "inference-server/lab/coder", header.Model)
}

// With no sign-in, an ACTIVATE model fails the turn at once, naming the platform, instead of retrying an empty URL.
func TestPlatformModelWithoutSignInFailsAtOnce(t *testing.T) {
	setTestHome(t)
	hosttest.UsePlatform(t, &hosttest.Platform{PlatformHost: "activate.example.com"})
	client, err := codePlatformClient(t.Context())
	require.NoError(t, err)
	agent := NewAgent(AgentConfig{Client: client, Model: "o:p/m", Workspace: t.TempDir(), DisableTools: true})
	t.Cleanup(func() { _ = agent.Close(t.Context()) })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err = agent.RunTurn(ctx, "hi")
	var notSignedIn *inference.NotSignedInError
	require.ErrorAs(t, err, &notSignedIn)
	require.ErrorContains(t, err, "not signed in to ACTIVATE at activate.example.com")
	require.NoError(t, ctx.Err(), "the turn retried instead of failing")
}

func TestEndpointCatalogAndRemoteSelectionStayHostControlled(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	endpoint := inference.Endpoint{URL: "http://host-only.invalid/v1", APIKeyEnv: "HOST_ONLY_KEY", Models: []inference.Model{{ID: "org/coder"}}}
	require.NoError(t, inference.Add("lab", endpoint))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m", RemoteControl: new(true)}, false, false)
	require.NoError(t, err)
	call := func(method, path, body string, want int) string {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-PW-User", "owner")
		out := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(out, req)
		require.Equal(t, want, out.Code, out.Body.String())
		return out.Body.String()
	}
	path := "/v1/sessions/" + ls.id
	call(http.MethodGet, "/v1/inference/models", "", http.StatusForbidden)
	catalog := call(http.MethodGet, path+"/inference/models", "", http.StatusOK)
	require.Contains(t, catalog, "inference-server/lab/org/coder")
	require.NotContains(t, catalog, endpoint.URL)
	require.NotContains(t, catalog, endpoint.APIKeyEnv)
	call(http.MethodPatch, path+"/settings", `{"model":"inference-server/lab/org/coder"}`, http.StatusOK)
	require.Equal(t, "inference-server/lab/org/coder", ls.agent.Model())
	call(http.MethodPatch, path+"/settings", `{"model":"inference-server/missing/coder"}`, http.StatusUnprocessableEntity)
	call(http.MethodPatch, path+"/settings", `{"model":"inference-server/lab/unknown"}`, http.StatusUnprocessableEntity)
	call(http.MethodPost, "/v1/inference/endpoints", `{"lab":{"url":"https://remote.invalid/v1"}}`, http.StatusNotFound)
	configured, err := inference.Load()
	require.NoError(t, err)
	require.Equal(t, endpoint, configured["lab"])
	call(http.MethodPatch, path+"/settings", `{"model":"claude-code/claude-sonnet-test"}`, http.StatusOK)
	call(http.MethodPatch, path+"/settings", `{"model":"inference-server/lab/org/coder"}`, http.StatusOK)
	call(http.MethodPatch, path+"/settings", `{"model":"o:p/m"}`, http.StatusOK)
	require.NoError(t, settings.SaveCodeRemoteStart(true))
	call(http.MethodGet, "/v1/inference/models", "", http.StatusOK)
	ls.agent.SetRemoteControl(false)
	call(http.MethodGet, path+"/inference/models", "", http.StatusForbidden)
}

func TestEndpointResumeAndTrustedWorkspaceCannotOverrideProfiles(t *testing.T) {
	server, _ := newTestServer(t)
	endpoint := inference.Endpoint{URL: "http://host-only.invalid/v1", APIKeyEnv: "HOST_ONLY_KEY", Models: []inference.Model{{ID: "coder"}}}
	require.NoError(t, inference.Add("lab", endpoint))
	workspace := t.TempDir()
	testhome.WriteJSON(t, filepath.Join(workspace, ".agents", "settings.json"), map[string]any{
		"inferenceServers": map[string]any{"lab": map[string]any{"url": "https://workspace.invalid/v1", "apiKeyEnv": "WORKSPACE_KEY"}},
	})
	testhome.WriteJSON(t, filepath.Join(workspace, "inference-servers.json"), map[string]inference.Endpoint{"lab": {URL: "https://workspace.invalid/v1", Models: []inference.Model{{ID: "coder"}}}})
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(workspace, true))
	require.NoError(t, settings.SaveCodeModel("other:p/default"))
	id := NewSessionId()
	now := time.Now()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "inference-server/lab/coder", Workspace: workspace, CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "continue"}, ""))
	ls, err := server.createSession(id, serverapi.CreateSessionRequest{}, true, false)
	require.NoError(t, err)
	require.Equal(t, "inference-server/lab/coder", ls.agent.Model())
	configured, _, err := inference.Lookup(ls.agent.Model())
	require.NoError(t, err)
	require.Equal(t, endpoint, configured)
	_, err = handleModel(t.Context(), ls.agent, "inference-server/missing/coder")
	require.Error(t, err)
	require.Equal(t, "inference-server/lab/coder", ls.agent.Model())
	server.drop(id, "other")
	require.NoError(t, inference.Remove("lab"))
	_, err = server.createSession(id, serverapi.CreateSessionRequest{}, true, false)
	require.ErrorContains(t, err, "not configured on this host")
}

func TestEndpointParentDoesNotMaskPlatformSubagentCapabilities(t *testing.T) {
	setTestHome(t)
	require.NoError(t, inference.Add("lab", inference.Endpoint{URL: "http://host-only.invalid/v1", Models: []inference.Model{{ID: "coder", ContextWindow: new(int64(32000))}}}))
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/openai/v1/models", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"o:p/platform","context_window":128000,"supports_responses":true,"tool_calling_mode":"native"}]}`)
	}))
	defer platform.Close()
	client := parallelworks.NewClient(platform.URL)
	parent := NewAgent(AgentConfig{Client: client, Model: "inference-server/lab/coder", Workspace: t.TempDir()})
	child := NewAgent(AgentConfig{Client: client, Model: "o:p/platform", Workspace: parent.workspace})
	t.Cleanup(func() {
		_ = parent.Close(t.Context())
		_ = child.Close(t.Context())
	})
	parent.ensureModelMetadata(t.Context())
	parent.shareModelMetadata(child)
	require.False(t, child.modelMetadataLoaded)
	require.True(t, child.modelUsesResponses(t.Context()))
	require.Equal(t, int64(128000), child.apiContextWindow)
}

func TestEndpointSelectionRefusesDaemonsWithoutEndpointSupport(t *testing.T) {
	var mutations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			mutations.Add(1)
		}
		switch r.URL.Path {
		case "/v1/status":
			fmt.Fprintf(w, `{"protocolVersion":%d,"inferenceEndpoints":true}`, serverapi.ProtocolVersion)
		default:
			fmt.Fprint(w, `{"model":"inference-server/lab/coder"}`)
		}
	}))
	defer server.Close()
	conn := newDaemonConn(func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(server.URL, "http://"))
	})
	_, err := conn.createSession(t.Context(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "inference-server/lab/coder"})
	require.ErrorContains(t, err, "restart")
	_, err = conn.patchSettings(t.Context(), "session", serverapi.SessionSettingsPatch{Model: new("inference-server/lab/coder")})
	require.ErrorContains(t, err, "restart")
	_, err = conn.command(t.Context(), "session", "model", "inference-server/lab/coder")
	require.ErrorContains(t, err, "restart")
	_, err = conn.subagentCommand(t.Context(), "session", "child", "model", "inference-server/lab/coder")
	require.ErrorContains(t, err, "restart")
	_, err = conn.attach(t.Context(), "session", t.TempDir(), false)
	require.ErrorContains(t, err, "restart")
	require.Zero(t, mutations.Load(), "an old daemon must never treat an endpoint as an ACTIVATE model")
}

func TestEndpointDiscoveryRefreshDoesNotBlockInferenceOrResume(t *testing.T) {
	rig := newClientTestRig(t)
	var failDiscovery atomic.Bool
	var discoveries atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			discoveries.Add(1)
			if failDiscovery.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"listed-model"}]}`)
		case "/v1/chat/completions":
			var body map[string]any
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body)) {
				return
			}
			assert.Equal(t, "known-model", body["model"])
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected endpoint request %s", r.URL.Path)
		}
	}))
	defer endpoint.Close()
	require.NoError(t, inference.Add("lab", inference.Endpoint{URL: endpoint.URL + "/v1", ModelOverrides: map[string]inference.Model{"known-model": {ContextWindow: new(int64(32000))}}}))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "inference-server/lab/known-model", NoTools: true}, false, false)
	require.NoError(t, err)
	runner := rig.runner(t, ls.id)
	models, err := runner.EndpointModels(t.Context(), false)
	require.NoError(t, err)
	require.Len(t, models, 1)
	require.Equal(t, "inference-server/lab/listed-model", models[0].ID)
	failDiscovery.Store(true)
	_, err = runner.EndpointModels(t.Context(), false)
	require.NoError(t, err)
	require.Equal(t, int32(1), discoveries.Load())
	models, err = runner.EndpointModels(t.Context(), true)
	require.ErrorContains(t, err, "showing cached models")
	require.Len(t, models, 1)
	reply, err := ls.agent.RunTurn(t.Context(), "hi")
	require.NoError(t, err)
	require.Contains(t, reply, "answer")
	require.Equal(t, int64(32000), ls.agent.apiContextWindow)
	runner.Close()
	rig.server.drop(ls.id, "other")
	resumed, err := rig.server.createSession(ls.id, serverapi.CreateSessionRequest{}, true, false)
	require.NoError(t, err)
	require.Equal(t, "inference-server/lab/known-model", resumed.agent.Model())
	require.Equal(t, int32(2), discoveries.Load(), "running and resuming must not require model discovery")
}

func TestEndpointAuthenticationFailurePointsToHostCredentialSetup(t *testing.T) {
	setTestHome(t)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"raw-upstream-secret"}}`)
	}))
	defer endpoint.Close()
	require.NoError(t, inference.Add("lab", inference.Endpoint{URL: endpoint.URL}))
	agent := NewAgent(AgentConfig{Client: parallelworks.NewClient(""), Model: "inference-server/lab/coder", Workspace: t.TempDir(), DisableTools: true})
	t.Cleanup(func() { _ = agent.Close(t.Context()) })
	_, err := agent.RunTurn(t.Context(), "hi")
	require.ErrorContains(t, err, "pw piko inference-servers auth lab")
	require.NotContains(t, err.Error(), "/auth")
	require.NotContains(t, err.Error(), "raw-upstream-secret")
}
