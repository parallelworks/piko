package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	"github.com/stretchr/testify/require"
)

type greetIn struct {
	Name string `json:"name" jsonschema:"name to greet"`
}

func TestCatalogChangeDuringDiscoveryIsRetained(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "startup", Version: "1"}, nil)
	add := func(name string) {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: name}}}, nil
		})
	}
	add("initial")
	server.AddPrompt(&mcp.Prompt{Name: "review"}, func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	var manager *Manager
	var once sync.Once
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			var request struct {
				Method string `json:"method"`
			}
			if json.Unmarshal(data, &request) == nil && request.Method == "prompts/list" {
				once.Do(func() {
					add("late")
					testwait.For(t, "the catalog notification before discovery completes", func() bool {
						seen := false
						manager.dirty.Range(func(_, _ any) bool { seen = true; return false })
						return seen
					})
				})
			}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(host.Close)
	manager = NewManager(map[string]settings.MCPServerConfig{"startup": {Type: "http", URL: host.URL}}, nil)
	t.Cleanup(func() { manager.Close() })
	result := manager.ConnectServer(t.Context(), "startup")
	require.NoError(t, result.Err)
	require.Len(t, result.Tools, 2)
	require.NotNil(t, toolByName(result.Tools, "mcp__startup__late"))
}

type greetOut struct {
	Message string `json:"message"`
}

// startTestServer wires an in-memory MCP server with a greet tool, a failing
// tool, and a review prompt, returning the connected client-side wrappers.
func startTestServer(t *testing.T) ([]Tool, []Prompt) {
	t.Helper()
	ctx := t.Context()

	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0.0.1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "greet", Description: "Greet someone"},
		func(_ context.Context, _ *mcp.CallToolRequest, in greetIn) (*mcp.CallToolResult, greetOut, error) {
			msg := "Hello, " + in.Name
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: msg}}}, greetOut{Message: msg}, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "boom", Description: "Always fails"},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, struct{}, error) {
			return nil, struct{}{}, errors.New("kaboom")
		})
	srv.AddPrompt(&mcp.Prompt{
		Name:        "pr_review",
		Description: "Review a pull request",
		Arguments:   []*mcp.PromptArgument{{Name: "pr", Required: true}, {Name: "focus"}},
	}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{
			{Role: "user", Content: &mcp.TextContent{Text: "Review PR " + req.Params.Arguments["pr"] + " focus=" + req.Params.Arguments["focus"]}},
		}}, nil
	})

	clientT, serverT := mcp.NewInMemoryTransports()
	serverSession, err := srv.Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })

	m := NewManager(nil, nil)
	session, tools, prompts, err := m.connectTransport(ctx, "example", clientT)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return tools, prompts
}

func startTools(t *testing.T) []Tool {
	t.Helper()
	tools, _ := startTestServer(t)
	return tools
}

func toolByName(tools []Tool, name string) Tool {
	for _, t := range tools {
		if t.Name() == name {
			return t
		}
	}
	return nil
}

func TestDiscoveryAndNamespacing(t *testing.T) {
	tools, _ := startTestServer(t)
	if len(tools) != 2 {
		t.Fatalf("expected 2 tools, got %d", len(tools))
	}
	if toolByName(tools, "mcp__example__greet") == nil {
		t.Errorf("greet tool not namespaced as mcp__example__greet; got %v", names(tools))
	}
	if toolByName(tools, "mcp__example__boom") == nil {
		t.Errorf("boom tool not namespaced as mcp__example__boom; got %v", names(tools))
	}
}

func TestParametersExposeSchema(t *testing.T) {
	greet := toolByName(startTools(t), "mcp__example__greet")
	params := greet.Parameters()
	if params["type"] != "object" {
		t.Fatalf("expected object schema, got %v", params)
	}
	props, ok := params["properties"].(map[string]any)
	if !ok || props["name"] == nil {
		t.Errorf("expected a 'name' property in schema, got %v", params)
	}
}

func TestExecuteReturnsText(t *testing.T) {
	greet := toolByName(startTools(t), "mcp__example__greet")
	out, err := greet.Execute(t.Context(), json.RawMessage(`{"name":"Ada"}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if out != "Hello, Ada" {
		t.Errorf("got %q, want %q", out, "Hello, Ada")
	}
}

func TestExecuteSurfacesToolError(t *testing.T) {
	boom := toolByName(startTools(t), "mcp__example__boom")
	out, err := boom.Execute(t.Context(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("tool errors should be returned as text, not Go errors: %v", err)
	}
	if want := "MCP tool error:"; len(out) < len(want) || out[:len(want)] != want {
		t.Errorf("expected error text prefix %q, got %q", want, out)
	}
}

func TestConnectServerReportsFailure(t *testing.T) {
	m := NewManager(map[string]settings.MCPServerConfig{
		"bad": {Command: "pw-code-nonexistent-binary-xyz"},
	}, nil)
	r := m.ConnectServer(t.Context(), "bad")
	if r.Server != "bad" || r.Err == nil || len(r.Tools) != 0 {
		t.Fatalf("expected a failed result for 'bad' with no tools, got %+v", r)
	}
	if err := m.Close(); err != nil {
		t.Errorf("Close with no live sessions should be a no-op, got %v", err)
	}
}

func TestReconfigureNamesTheServersWhoseConnectionMoves(t *testing.T) {
	stdio := settings.MCPServerConfig{Command: "serve"}
	web := settings.MCPServerConfig{URL: "https://mcp.example.com"}
	m := NewManager(map[string]settings.MCPServerConfig{"stdio": stdio, "web": web, "gone": stdio, "edited": web}, nil)
	m.Dir = "/repo"

	changed := m.Reconfigure(map[string]settings.MCPServerConfig{
		"stdio":  stdio,
		"web":    web,
		"edited": {URL: "https://other.example.com"},
		"added":  web,
	}, "/repo/.agents/worktrees/feature")
	require.Equal(t, []string{"added", "edited", "gone", "stdio"}, changed)
	require.ElementsMatch(t, []string{"stdio", "web", "edited", "added"}, m.Names())

	cfg, dir, ok := m.config("stdio")
	require.True(t, ok)
	require.Equal(t, stdio, cfg)
	require.Equal(t, "/repo/.agents/worktrees/feature", dir)

	require.Empty(t, m.Reconfigure(map[string]settings.MCPServerConfig{"stdio": stdio, "web": web, "edited": {URL: "https://other.example.com"}, "added": web}, "/repo/.agents/worktrees/feature"))
}

func TestConnectTimeoutFor(t *testing.T) {
	// per-server timeout wins over everything
	if d := connectTimeoutFor(settings.MCPServerConfig{Timeout: settings.MCPDuration(5 * time.Second)}); d != 5*time.Second {
		t.Errorf("per-server timeout: got %v, want 5s", d)
	}
	// MCP_TIMEOUT env (bare number = milliseconds) used when per-server is unset
	t.Setenv("MCP_TIMEOUT", "8000")
	if d := connectTimeoutFor(settings.MCPServerConfig{}); d != 8*time.Second {
		t.Errorf("env timeout ms: got %v, want 8s", d)
	}
	// MCP_TIMEOUT also accepts a unit suffix
	t.Setenv("MCP_TIMEOUT", "12s")
	if d := connectTimeoutFor(settings.MCPServerConfig{}); d != 12*time.Second {
		t.Errorf("env timeout suffix: got %v, want 12s", d)
	}
	// per-server still wins over env
	if d := connectTimeoutFor(settings.MCPServerConfig{Timeout: settings.MCPDuration(5 * time.Second)}); d != 5*time.Second {
		t.Errorf("per-server over env: got %v, want 5s", d)
	}
	// default when neither is set
	t.Setenv("MCP_TIMEOUT", "")
	if d := connectTimeoutFor(settings.MCPServerConfig{}); d != defaultConnectTimeout {
		t.Errorf("default timeout: got %v, want %v", d, defaultConnectTimeout)
	}
}

func TestBuildTransport(t *testing.T) {
	cases := []struct {
		name string
		cfg  settings.MCPServerConfig
		want any // expected concrete transport type, or nil to expect an error
	}{
		{"explicit stdio", settings.MCPServerConfig{Type: "stdio", Command: "echo"}, &mcp.CommandTransport{}},
		{"explicit http", settings.MCPServerConfig{Type: "http", URL: "https://x/mcp"}, &mcp.StreamableClientTransport{}},
		{"explicit sse", settings.MCPServerConfig{Type: "sse", URL: "https://x/sse"}, &mcp.SSEClientTransport{}},
		{"inferred stdio", settings.MCPServerConfig{Command: "echo"}, &mcp.CommandTransport{}},
		{"inferred http", settings.MCPServerConfig{URL: "https://x/mcp"}, &mcp.StreamableClientTransport{}},
		{"unknown type", settings.MCPServerConfig{Type: "carrier-pigeon", URL: "x"}, nil},
		{"stdio without command", settings.MCPServerConfig{Type: "stdio"}, nil},
		{"http without url", settings.MCPServerConfig{Type: "http"}, nil},
		{"empty config", settings.MCPServerConfig{}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr, err := buildTransport(t.Context(), tc.cfg, "")
			if tc.want == nil {
				if err == nil {
					t.Fatalf("expected an error, got transport %T", tr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotT, wantT := fmt.Sprintf("%T", tr), fmt.Sprintf("%T", tc.want); gotT != wantT {
				t.Errorf("got %s, want %s", gotT, wantT)
			}
		})
	}
}

func TestToSchemaMap(t *testing.T) {
	if m := toSchemaMap(map[string]any{"type": "object"}); m["type"] != "object" {
		t.Errorf("map passthrough failed: %v", m)
	}
	if m := toSchemaMap(nil); m != nil {
		t.Errorf("nil should map to nil, got %v", m)
	}
	if m := toSchemaMap(json.RawMessage(`{"type":"string"}`)); m["type"] != "string" {
		t.Errorf("round-trip conversion failed: %v", m)
	}
}

func names(tools []Tool) []string {
	out := make([]string, len(tools))
	for i, t := range tools {
		out[i] = t.Name()
	}
	return out
}

func TestConnectAfterCloseDropsSession(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0.0.1"}, nil)
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	defer ts.Close()

	m := NewManager(map[string]settings.MCPServerConfig{"late": {URL: ts.URL}}, nil)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	r := m.ConnectServer(t.Context(), "late")
	if r.Err == nil || !strings.Contains(r.Err.Error(), "closed") {
		t.Fatalf("connect after close = %+v", r)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sessions) != 0 {
		t.Errorf("a session was recorded after Close: %v", m.sessions)
	}
}
