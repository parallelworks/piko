package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/parallelworks/core/internal/env"
)

// defaultConnectTimeout bounds a server's connect+list when neither the
// per-server timeout nor MCP_TIMEOUT is set.
const defaultConnectTimeout = 30 * time.Second

// connectTimeoutFor resolves a server's connect timeout: per-server timeout,
// then the MCP_TIMEOUT env var, then the default. Both accept a bare number of
// milliseconds (Claude spec) or a unit-suffixed string like "60s".
func connectTimeoutFor(cfg settings.MCPServerConfig) time.Duration {
	if cfg.Timeout > 0 {
		return time.Duration(cfg.Timeout)
	}
	if d, ok := settings.ParseMCPTimeout(env.MCPTimeout()); ok {
		return d
	}
	return defaultConnectTimeout
}

// Manager connects to configured MCP servers and holds their sessions open for
// the agent's lifetime.
type Manager struct {
	servers map[string]settings.MCPServerConfig
	logf    func(format string, args ...any)
	// Dir is the working directory stdio servers spawn in. The process cwd is
	// wrong for them under the daemon, whose cwd is wherever `daemon start`
	// ran; empty falls back to the process cwd.
	Dir string

	mu       sync.Mutex // guards sessions
	sessions map[string]*mcp.ClientSession
	closed   bool
}

// ServerResult reports the outcome of connecting to one MCP server.
type ServerResult struct {
	Server  string
	Tools   []Tool
	Prompts []Prompt
	Err     error
}

// NewManager returns a Manager for the given servers. logf receives non-fatal
// connection warnings; a nil logf discards them.
func NewManager(servers map[string]settings.MCPServerConfig, logf func(format string, args ...any)) *Manager {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Manager{servers: servers, logf: logf, sessions: map[string]*mcp.ClientSession{}}
}

// Names returns the configured server names.
func (m *Manager) Names() []string {
	names := make([]string, 0, len(m.servers))
	for name := range m.servers {
		names = append(names, name)
	}
	return names
}

// ConnectServer connects to one named server, recording the session on success.
// Failures are logged and returned, not fatal; used for the initial round and retries.
func (m *Manager) ConnectServer(ctx context.Context, name string) ServerResult {
	cfg, ok := m.servers[name]
	if !ok {
		return ServerResult{Server: name, Err: fmt.Errorf("unknown MCP server %q", name)}
	}
	session, tools, prompts, err := m.connectOne(ctx, name, cfg)
	if err != nil {
		m.logf("mcp: server %q unavailable: %v", name, err)
		return ServerResult{Server: name, Err: err}
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = session.Close()
		return ServerResult{Server: name, Err: errors.New("mcp manager closed")}
	}
	if old := m.sessions[name]; old != nil {
		_ = old.Close() // replace any prior session (e.g. on reconnect)
	}
	m.sessions[name] = session
	m.mu.Unlock()
	return ServerResult{Server: name, Tools: tools, Prompts: prompts}
}

// CloseServer closes and forgets one server's session; used by disable/reconnect.
func (m *Manager) CloseServer(name string) error {
	m.mu.Lock()
	s := m.sessions[name]
	delete(m.sessions, name)
	m.mu.Unlock()
	if s != nil {
		return s.Close()
	}
	return nil
}

func (m *Manager) connectOne(ctx context.Context, name string, cfg settings.MCPServerConfig) (*mcp.ClientSession, []Tool, []Prompt, error) {
	transport, err := buildTransport(ctx, cfg, m.Dir)
	if err != nil {
		return nil, nil, nil, err
	}
	// Bound connect+list; the session keeps running after this returns, so
	// cancelling the timeout does not close it.
	ctx, cancel := context.WithTimeout(ctx, connectTimeoutFor(cfg))
	defer cancel()
	return m.connectTransport(ctx, name, transport)
}

// connectTransport connects to one server, then lists and wraps its tools and prompts.
func (m *Manager) connectTransport(ctx context.Context, name string, transport mcp.Transport) (*mcp.ClientSession, []Tool, []Prompt, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "pw-code", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("connect: %w", err)
	}
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		_ = session.Close()
		return nil, nil, nil, fmt.Errorf("list tools: %w", err)
	}

	tools := make([]Tool, 0, len(list.Tools))
	for _, t := range list.Tools {
		tools = append(tools, &mcpTool{
			session:  session,
			server:   name,
			toolName: t.Name,
			desc:     t.Description,
			schema:   toSchemaMap(t.InputSchema),
		})
	}
	return session, tools, listPrompts(ctx, session, name), nil
}

// Close shuts down every open session; safe to call when nothing connected.
func (m *Manager) Close() error {
	m.mu.Lock()
	sessions := m.sessions
	m.sessions = map[string]*mcp.ClientSession{}
	m.closed = true
	m.mu.Unlock()

	var errs []error
	for _, s := range sessions {
		if err := s.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func buildTransport(ctx context.Context, cfg settings.MCPServerConfig, dir string) (mcp.Transport, error) {
	switch cfg.EffectiveType() {
	case "stdio":
		return stdioTransport(ctx, cfg, dir)
	case "http":
		return httpTransport(cfg)
	case "sse":
		return sseTransport(cfg)
	case "":
		return nil, errors.New("server config has neither command nor url")
	default:
		return nil, fmt.Errorf("unsupported MCP server type %q (want stdio, http, or sse)", cfg.Type)
	}
}

func stdioTransport(ctx context.Context, cfg settings.MCPServerConfig, dir string) (mcp.Transport, error) {
	if cfg.Command == "" {
		return nil, errors.New("stdio MCP server requires a command")
	}
	cmd := exec.CommandContext(ctx, cfg.Command, cfg.Args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), envSlice(cfg.Env)...)
	return &mcp.CommandTransport{Command: cmd}, nil
}

func httpTransport(cfg settings.MCPServerConfig) (mcp.Transport, error) {
	if cfg.URL == "" {
		return nil, errors.New("http MCP server requires a url")
	}
	return &mcp.StreamableClientTransport{
		Endpoint:   cfg.URL,
		HTTPClient: &http.Client{Transport: newHeaderRoundTripper(cfg.Headers)},
	}, nil
}

func sseTransport(cfg settings.MCPServerConfig) (mcp.Transport, error) {
	if cfg.URL == "" {
		return nil, errors.New("sse MCP server requires a url")
	}
	return &mcp.SSEClientTransport{
		Endpoint:   cfg.URL,
		HTTPClient: &http.Client{Transport: newHeaderRoundTripper(cfg.Headers)},
	}, nil
}

// envRefRe matches only the documented ${VAR} form; a bare $ in a value (e.g.
// inside a credential) must pass through literally, so os.ExpandEnv is unusable.
var envRefRe = regexp.MustCompile(`\$\{(\w+)\}`)

func expandEnvRefs(s string) string {
	return envRefRe.ReplaceAllStringFunc(s, func(m string) string {
		v, _ := env.Lookup(m[2 : len(m)-1])
		return v
	})
}

// envSlice renders env vars as KEY=VALUE, expanding ${VAR} from the environment.
func envSlice(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+expandEnvRefs(v))
	}
	return out
}

// headerRoundTripper injects static headers (with ${VAR} expanded) on each request.
type headerRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
}

func newHeaderRoundTripper(headers map[string]string) http.RoundTripper {
	return &headerRoundTripper{base: http.DefaultTransport, headers: headers}
}

func (h *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if len(h.headers) > 0 {
		req = req.Clone(req.Context())
		for k, v := range h.headers {
			req.Header.Set(k, expandEnvRefs(v))
		}
	}
	return h.base.RoundTrip(req)
}
