package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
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
	// ran; empty falls back to the process cwd. Set it before connecting;
	// Reconfigure moves it after.
	Dir      string
	OnChange func(ServerResult)

	mu        sync.Mutex // guards sessions, and servers and Dir once connecting starts
	sessions  map[string]*mcp.ClientSession
	closed    bool
	refreshMu map[*mcp.ClientSession]*sync.Mutex
	dirty     sync.Map
}

// ServerResult reports the outcome of connecting to one MCP server.
type ServerResult struct {
	Server  string
	Tools   []Tool
	Prompts []Prompt
	Err     error
	session *mcp.ClientSession
}

// NewManager returns a Manager for the given servers. logf receives non-fatal
// connection warnings; a nil logf discards them.
func NewManager(servers map[string]settings.MCPServerConfig, logf func(format string, args ...any)) *Manager {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Manager{servers: servers, logf: logf, sessions: map[string]*mcp.ClientSession{}, refreshMu: map[*mcp.ClientSession]*sync.Mutex{}}
}

// Names returns the configured server names.
func (m *Manager) Names() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, 0, len(m.servers))
	for name := range m.servers {
		names = append(names, name)
	}
	return names
}

func (m *Manager) config(name string) (settings.MCPServerConfig, string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, ok := m.servers[name]
	return cfg, m.Dir, ok
}

// Reconfigure takes servers in place of those configured, stdio ones spawning in dir from now on, and names the
// servers whose connection no longer matches: added, removed or changed, and stdio ones that spawn somewhere else.
// It closes nothing; the caller reconnects or closes each.
func (m *Manager) Reconfigure(servers map[string]settings.MCPServerConfig, dir string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var changed []string
	for name, cfg := range servers {
		old, ok := m.servers[name]
		if !ok || !reflect.DeepEqual(old, cfg) || (dir != m.Dir && cfg.EffectiveType() == "stdio") {
			changed = append(changed, name)
		}
	}
	for name := range m.servers {
		if _, ok := servers[name]; !ok {
			changed = append(changed, name)
		}
	}
	m.servers, m.Dir = servers, dir
	slices.Sort(changed)
	return changed
}

// ConnectServer connects to one named server, recording the session on success.
// Failures are logged and returned, not fatal; used for the initial round and retries.
func (m *Manager) ConnectServer(ctx context.Context, name string) ServerResult {
	cfg, dir, ok := m.config(name)
	if !ok {
		return ServerResult{Server: name, Err: fmt.Errorf("unknown MCP server %q", name)}
	}
	transport, err := buildTransport(ctx, cfg, dir)
	if err != nil {
		return ServerResult{Server: name, Err: err}
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeoutFor(cfg))
	defer cancel()
	session, tools, prompts, err := m.connectTransport(ctx, name, transport)
	if err != nil {
		m.logf("mcp: server %q unavailable: %v", name, err)
		return ServerResult{Server: name, Err: err}
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = session.Close()
		m.dirty.Delete(session)
		return ServerResult{Server: name, Err: errors.New("mcp manager closed")}
	}
	old := m.sessions[name]
	delete(m.refreshMu, old)
	m.sessions[name] = session
	lock := new(sync.Mutex)
	m.refreshMu[session] = lock
	m.mu.Unlock()
	if old != nil {
		_ = old.Close()
		m.dirty.Delete(old)
	}
	lock.Lock()
	if _, changed := m.dirty.LoadAndDelete(session); changed {
		tools, err = listTools(ctx, session, name)
		if err == nil {
			prompts = listPrompts(ctx, session, name)
		}
	}
	lock.Unlock()
	if err != nil {
		m.mu.Lock()
		if m.sessions[name] == session {
			delete(m.sessions, name)
			delete(m.refreshMu, session)
		}
		m.mu.Unlock()
		_ = session.Close()
		m.dirty.Delete(session)
		return ServerResult{Server: name, Err: err}
	}
	return ServerResult{Server: name, Tools: tools, Prompts: prompts, session: session}
}

// CloseServer closes and forgets one server's session; used by disable/reconnect.
func (m *Manager) CloseServer(name string) error {
	m.mu.Lock()
	s := m.sessions[name]
	delete(m.sessions, name)
	delete(m.refreshMu, s)
	m.mu.Unlock()
	if s != nil {
		err := s.Close()
		m.dirty.Delete(s)
		return err
	}
	return nil
}

// connectTransport connects to one server, then lists and wraps its tools and prompts.
func (m *Manager) connectTransport(ctx context.Context, name string, transport mcp.Transport) (*mcp.ClientSession, []Tool, []Prompt, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "pw-code", Version: "1.0.0"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(ctx context.Context, request *mcp.ToolListChangedRequest) {
			m.catalogChanged(ctx, name, request.Session)
		},
		PromptListChangedHandler: func(ctx context.Context, request *mcp.PromptListChangedRequest) {
			m.catalogChanged(ctx, name, request.Session)
		},
	})
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("connect: %w", err)
	}
	tools, err := listTools(ctx, session, name)
	if err != nil {
		_ = session.Close()
		m.dirty.Delete(session)
		return nil, nil, nil, err
	}
	return session, tools, listPrompts(ctx, session, name), nil
}

func listTools(ctx context.Context, session *mcp.ClientSession, name string) ([]Tool, error) {
	var tools []Tool
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("list tools: %w", err)
		}
		tools = append(tools, &mcpTool{
			session: session, server: name, toolName: tool.Name,
			desc: tool.Description, schema: toSchemaMap(tool.InputSchema),
			readOnly: tool.Annotations != nil && tool.Annotations.ReadOnlyHint,
		})
	}
	return tools, nil
}

func (m *Manager) Current(result ServerResult) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.closed && result.session != nil && m.sessions[result.Server] == result.session
}

func (result ServerResult) SameConnection(other ServerResult) bool {
	return result.session != nil && result.session == other.session
}

func (m *Manager) catalogChanged(ctx context.Context, name string, session *mcp.ClientSession) {
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return
	}
	m.dirty.Store(session, true)
	// The SDK handles a session's notifications one at a time, so listing inline would hold back everything the server sends next.
	go m.refresh(context.WithoutCancel(ctx), name, session)
}

func (m *Manager) refresh(ctx context.Context, name string, session *mcp.ClientSession) {
	m.mu.Lock()
	lock := m.refreshMu[session]
	m.mu.Unlock()
	if lock == nil {
		return
	}
	lock.Lock()
	defer lock.Unlock()
	if _, changed := m.dirty.LoadAndDelete(session); !changed {
		return // an earlier refresh or ConnectServer already listed after this notification
	}
	result := ServerResult{Server: name, session: session}
	if !m.Current(result) {
		return
	}
	cfg, _, _ := m.config(name)
	ctx, cancel := context.WithTimeout(ctx, connectTimeoutFor(cfg))
	defer cancel()
	result.Tools, result.Err = listTools(ctx, session, name)
	if result.Err == nil {
		result.Prompts = listPrompts(ctx, session, name)
	}
	if m.OnChange != nil && m.Current(result) {
		m.OnChange(result)
	}
}

// Close shuts down every open session; safe to call when nothing connected.
func (m *Manager) Close() error {
	m.mu.Lock()
	sessions := m.sessions
	m.sessions = map[string]*mcp.ClientSession{}
	m.refreshMu = map[*mcp.ClientSession]*sync.Mutex{}
	m.closed = true
	m.mu.Unlock()

	var errs []error
	for _, s := range sessions {
		if err := s.Close(); err != nil {
			errs = append(errs, err)
		}
		m.dirty.Delete(s)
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
