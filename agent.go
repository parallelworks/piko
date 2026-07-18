package code

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/mcpclient"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/cmd/cli/internal/env"
	"github.com/parallelworks/core/cmd/cli/lib"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/parallelworks/core/internal/apierror"
	"github.com/parallelworks/core/internal/paths"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// Agent orchestrates the agentic coding loop.
type Agent struct {
	client        *parallelworks.Client
	model         string
	allocation    string
	workspace     string
	addDirs       []string
	messages      []parallelworks.ChatMessage
	tools         *ToolRegistry
	engine        *permissions.Engine
	usage         *UsageTracker
	sessionId     string
	session       *Session // in-memory header state; see sessionHeader
	headerSaved   bool     // the session file is known to exist on disk
	iterations    int      // tool call iterations in current turn
	compactAt     int64    // auto-compaction token threshold (0 = default)
	maxTurnTokens int64    // per-turn token budget (0 = unlimited)

	disableTools    bool // set to true if model doesn't support tool calling
	disableToolsCfg bool // chat-only mode requested at startup; survives model switches
	interacted      bool // a turn ran or a session was resumed this run

	customCommands map[string]CustomCommand

	mcpManager   *mcpclient.Manager            // nil when no MCP servers are configured
	mcpMu        sync.Mutex                    // guards mcpTools, mcpPrompts, mcpStatus, and the tools-registry swap
	mcpTools     []ToolImpl                    // tools discovered from MCP servers, reused across registry rebuilds
	mcpPrompts   map[string][]mcpclient.Prompt // prompts discovered from MCP servers, invocable as slash commands
	mcpStatus    map[string]*tui.MCPServerInfo // per-server connection state for /mcp
	mcpGen       map[string]int                // per-server action counter; a stale reconnect won't override a newer action
	mcpConnMu    map[string]*sync.Mutex        // per-server dial+apply lock (guarded by mcpMu); a stale path can only close its own session
	mcpInitDone  chan struct{}                 // closed when the initial MCP connect round finishes; nil when no servers
	mcpReadyOnce sync.Once                     // guards closing mcpInitDone exactly once

	fileList     []string  // cached workspace file list for the @ picker
	fileListOnce sync.Once // guards the one-time workspace walk

	onContent        func(string) // callback for streaming text display
	onToolStart      func(name string, args string)
	onToolEnd        func(name string, result string, isError bool)
	confirmDangerous func(command, reason string) (allowed bool, feedback string)
	turnConfirm      func(command, reason string) (allowed bool, feedback string)
	askUser          AskUserFunc

	turnMu   sync.Mutex
	turnDone chan struct{} // closed when the active turn goroutine exits; gates the next turn

	clientMu sync.Mutex // guards a.client swaps during re-authentication

	modelMetadataLoaded bool
	responsesModels     map[string]bool // model IDs the gateway serves via the native Responses API
	providerUsageModels map[string]providerUsageTarget
	modelMetadataMu     sync.RWMutex
}

type providerUsageTarget struct {
	owner string
	name  string
}

// AgentConfig holds initialization parameters for a new Agent.
type AgentConfig struct {
	Client         *parallelworks.Client
	Model          string
	Allocation     string
	Workspace      string
	Mode           permissions.Mode
	AllowedTools   []string
	AddDirs        []string // extra directories approved for outside-workspace reads
	SessionId      string
	DisableTools   bool  // chat-only mode, no function calling
	CompactAt      int64 // auto-compaction token threshold (0 = default)
	MaxTurnTokens  int64 // per-turn token budget (0 = unlimited)
	CustomCommands map[string]CustomCommand
	MCPServers     map[string]settings.MCPServerConfig
	MCPConfigPath  string // settings file the MCP servers came from (for /mcp display)

	OnContent        func(string)
	OnToolStart      func(name string, args string)
	OnToolEnd        func(name string, result string, isError bool)
	ConfirmDangerous func(command, reason string) (allowed bool, feedback string)
	AskUser          AskUserFunc
}

// NewAgent creates an Agent with the given configuration.
func NewAgent(cfg AgentConfig) *Agent {
	a := &Agent{
		client:           cfg.Client,
		model:            cfg.Model,
		allocation:       cfg.Allocation,
		workspace:        cfg.Workspace,
		addDirs:          cfg.AddDirs,
		engine:           permissions.NewEngine(cfg.Mode, permissions.NewAllowlist(cfg.AllowedTools)),
		usage:            &UsageTracker{},
		sessionId:        cfg.SessionId,
		compactAt:        cfg.CompactAt,
		maxTurnTokens:    cfg.MaxTurnTokens,
		disableTools:     cfg.DisableTools,
		disableToolsCfg:  cfg.DisableTools,
		customCommands:   cfg.CustomCommands,
		onContent:        cfg.OnContent,
		onToolStart:      cfg.OnToolStart,
		onToolEnd:        cfg.OnToolEnd,
		confirmDangerous: cfg.ConfirmDangerous,
		askUser:          cfg.AskUser,
	}

	// Servers connect later via ConnectMCP so startup never blocks; failures
	// surface via the status callback and /mcp, never to the TUI-corrupting stderr.
	if len(cfg.MCPServers) > 0 {
		a.mcpManager = mcpclient.NewManager(cfg.MCPServers, nil)
		a.mcpInitDone = make(chan struct{})
		a.mcpGen = make(map[string]int, len(cfg.MCPServers))
		a.mcpConnMu = make(map[string]*sync.Mutex, len(cfg.MCPServers))
		a.mcpPrompts = make(map[string][]mcpclient.Prompt, len(cfg.MCPServers))
		a.mcpStatus = make(map[string]*tui.MCPServerInfo, len(cfg.MCPServers))
		for name, sc := range cfg.MCPServers {
			a.mcpStatus[name] = &tui.MCPServerInfo{
				Name:       name,
				Transport:  sc.EffectiveType(),
				Command:    sc.Command,
				Args:       sc.Args,
				URL:        sc.URL,
				ConfigPath: cfg.MCPConfigPath,
			}
		}
	}

	a.tools = NewToolRegistry(ToolRegistryConfig{
		Workspace:        cfg.Workspace,
		Engine:           a.engine,
		ConfirmDangerous: cfg.ConfirmDangerous,
		AskUser:          cfg.AskUser,
		AddDirs:          cfg.AddDirs,
	})

	return a
}

// mcpStatusFunc is called once per server as it resolves, with its tool and
// prompt counts and any error.
type mcpStatusFunc func(server string, toolCount, promptCount int, err error)

// mcpTurnReadyWait bounds how long the first turn waits for the initial MCP
// connect round so a slow/dead server can't stall a prompt for long.
const mcpTurnReadyWait = 3 * time.Second

// ConnectMCP connects to the configured MCP servers synchronously (initial
// round only) and registers their tools. Used by one-shot mode, whose single
// turn needs the tools ready before it runs.
func (a *Agent) ConnectMCP(ctx context.Context, onStatus mcpStatusFunc) {
	a.connectMCPOnce(ctx, onStatus)
}

// ConnectMCPBackground connects without blocking: it runs the initial round and
// then retries any failed servers with backoff, registering tools and reporting
// status as servers come online.
func (a *Agent) ConnectMCPBackground(ctx context.Context, onStatus mcpStatusFunc) {
	if a.mcpManager == nil {
		a.markMCPReady()
		return
	}
	go func() {
		failed := a.connectMCPOnce(ctx, onStatus)
		a.retryMCP(ctx, failed, onStatus)
	}()
}

// connectMCPOnce runs one guarded connect attempt per server concurrently,
// registers the tools of those that succeed, and returns the names that failed.
func (a *Agent) connectMCPOnce(ctx context.Context, onStatus mcpStatusFunc) []string {
	defer a.markMCPReady()
	if a.mcpManager == nil {
		return nil
	}
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex // serializes onStatus and guards failed
		failed []string
	)
	report := func(server string, toolCount, promptCount int, err error) {
		mu.Lock()
		defer mu.Unlock()
		if onStatus != nil {
			onStatus(server, toolCount, promptCount, err)
		}
	}
	for _, name := range a.mcpManager.Names() {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			r, applied := a.connectServerGuarded(ctx, name, a.currentMCPGen(name), report)
			if applied && r.Err != nil {
				mu.Lock()
				failed = append(failed, name)
				mu.Unlock()
			}
		}(name)
	}
	wg.Wait()
	return failed
}

// retryMCP re-attempts the given servers with increasing backoff until they
// connect or the schedule is exhausted, reporting status only on success.
func (a *Agent) retryMCP(ctx context.Context, servers []string, onStatus mcpStatusFunc) {
	reportSuccess := func(server string, toolCount, promptCount int, err error) {
		if err == nil && onStatus != nil {
			onStatus(server, toolCount, promptCount, err)
		}
	}
	pending := servers
	for _, delay := range []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second} {
		if len(pending) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		var stillFailed []string
		for _, name := range pending {
			// A superseding user action (reconnect/disable) drops the server from the schedule.
			r, applied := a.connectServerGuarded(ctx, name, a.currentMCPGen(name), reportSuccess)
			if applied && r.Err != nil {
				stillFailed = append(stillFailed, name)
			}
		}
		pending = stillFailed
	}
}

// serverConnMu returns the per-server connect lock, creating it on first use.
func (a *Agent) serverConnMu(name string) *sync.Mutex {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	mu := a.mcpConnMu[name]
	if mu == nil {
		mu = &sync.Mutex{}
		a.mcpConnMu[name] = mu
	}
	return mu
}

// connectServerGuarded dials and applies one server under its connect lock, so
// a superseded attempt only ever closes the session it opened. onStatus fires
// only when the result was applied.
func (a *Agent) connectServerGuarded(ctx context.Context, name string, gen int, onStatus mcpStatusFunc) (r mcpclient.ServerResult, applied bool) {
	mu := a.serverConnMu(name)
	mu.Lock()
	defer mu.Unlock()

	if a.currentMCPGen(name) != gen {
		return mcpclient.ServerResult{Server: name}, false // superseded before dialing
	}
	r = a.mcpManager.ConnectServer(ctx, name)

	a.mcpMu.Lock()
	stale := a.mcpGen[name] != gen
	if info := a.mcpStatus[name]; !stale && info != nil && info.Disabled {
		stale = true // disabled while dialing; don't silently re-enable
	}
	if !stale {
		a.applyMCPResultLocked(name, r)
	}
	a.mcpMu.Unlock()

	if stale {
		if r.Err == nil {
			_ = a.mcpManager.CloseServer(name) // with the lock held this can only be our own session
		}
		return r, false
	}
	if onStatus != nil {
		onStatus(name, len(r.Tools), len(r.Prompts), r.Err)
	}
	return r, true
}

// MCPServers returns the state of every configured MCP server, sorted by name, for the /mcp browser.
func (a *Agent) MCPServers() []tui.MCPServerInfo {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	out := make([]tui.MCPServerInfo, 0, len(a.mcpStatus))
	for _, s := range a.mcpStatus {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b tui.MCPServerInfo) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// applyMCPResultLocked records a connect result and registers its tools. Caller holds mcpMu.
func (a *Agent) applyMCPResultLocked(name string, r mcpclient.ServerResult) {
	info := a.mcpStatus[name]
	if info == nil {
		info = &tui.MCPServerInfo{Name: name}
		a.mcpStatus[name] = info
	}
	info.Connecting = false
	if r.Err == nil {
		// Replace any prior registration for this server; appending would leave
		// duplicates (and possibly closed-session tools) after a connect race.
		prefix := permissions.MCPToolPrefix + name + "__"
		var stale []string
		kept := a.mcpTools[:0]
		for _, t := range a.mcpTools {
			if strings.HasPrefix(t.Name(), prefix) {
				stale = append(stale, t.Name())
			} else {
				kept = append(kept, t)
			}
		}
		a.mcpTools = kept
		a.tools.RemoveTools(stale)

		impls := make([]ToolImpl, len(r.Tools))
		infos := make([]tui.MCPToolInfo, len(r.Tools))
		for i, t := range r.Tools {
			impls[i] = t
			full := t.Name()
			infos[i] = tui.MCPToolInfo{
				Name:        strings.TrimPrefix(full, "mcp__"+name+"__"),
				FullName:    full,
				Description: t.Description(),
				Parameters:  t.Parameters(),
			}
		}
		a.mcpTools = append(a.mcpTools, impls...)
		a.tools.AddTools(impls)
		a.mcpPrompts[name] = r.Prompts
		pinfos := make([]tui.MCPPromptInfo, len(r.Prompts))
		for i, p := range r.Prompts {
			args := make([]string, len(p.Arguments))
			for j, arg := range p.Arguments {
				args[j] = arg.Name
			}
			pinfos[i] = tui.MCPPromptInfo{
				Name:        p.Name,
				FullName:    "mcp__" + name + "__" + p.Name,
				Description: p.Description,
				Args:        args,
			}
		}
		info.Connected, info.Disabled, info.Err, info.Tools, info.Prompts = true, false, "", infos, pinfos
	} else {
		delete(a.mcpPrompts, name)
		info.Connected, info.Err, info.Tools, info.Prompts = false, r.Err.Error(), nil, nil
	}
}

// nextMCPGen bumps and returns a server's action generation, superseding any in-flight action.
func (a *Agent) nextMCPGen(name string) int {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	a.mcpGen[name]++
	return a.mcpGen[name]
}

func (a *Agent) currentMCPGen(name string) int {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	return a.mcpGen[name]
}

// ReconnectMCPServer re-attempts the connection to one server, replacing its
// tools (blocking). A newer superseding action discards the result and closes
// the freshly opened session.
func (a *Agent) ReconnectMCPServer(name string) {
	if a.mcpManager == nil {
		return
	}
	gen := a.nextMCPGen(name)
	a.removeMCPServerTools(name)
	a.mcpMu.Lock()
	if info := a.mcpStatus[name]; info != nil && a.mcpGen[name] == gen {
		info.Connecting, info.Connected, info.Disabled, info.Err, info.Tools = true, false, false, "", nil
	}
	a.mcpMu.Unlock()

	a.connectServerGuarded(context.Background(), name, gen, nil)
}

// SetMCPServerEnabled disables a server (closing its session and removing its
// tools) or re-enables it (reconnecting).
func (a *Agent) SetMCPServerEnabled(name string, enabled bool) {
	if a.mcpManager == nil {
		return
	}
	if enabled {
		a.ReconnectMCPServer(name)
		return
	}
	a.nextMCPGen(name) // supersede any in-flight reconnect
	_ = a.mcpManager.CloseServer(name)
	a.removeMCPServerTools(name)
	a.mcpMu.Lock()
	if info := a.mcpStatus[name]; info != nil {
		info.Connecting, info.Connected, info.Disabled, info.Err, info.Tools, info.Prompts = false, false, true, "", nil, nil
	}
	a.mcpMu.Unlock()
}

// removeMCPServerTools unregisters all of one server's tools and prompts.
func (a *Agent) removeMCPServerTools(name string) {
	prefix := permissions.MCPToolPrefix + name + "__"
	a.mcpMu.Lock()
	var names []string
	kept := a.mcpTools[:0]
	for _, t := range a.mcpTools {
		if strings.HasPrefix(t.Name(), prefix) {
			names = append(names, t.Name())
		} else {
			kept = append(kept, t)
		}
	}
	a.mcpTools = kept
	delete(a.mcpPrompts, name)
	a.mcpMu.Unlock()
	a.tools.RemoveTools(names)
}

// markMCPReady signals that the initial connect round has finished.
func (a *Agent) markMCPReady() {
	if a.mcpInitDone != nil {
		a.mcpReadyOnce.Do(func() { close(a.mcpInitDone) })
	}
}

// waitMCPReady briefly blocks until the initial MCP connect round finishes, so
// the first turn can use tools from servers that connect quickly.
func (a *Agent) waitMCPReady(ctx context.Context) {
	if a.mcpInitDone == nil {
		return
	}
	select {
	case <-a.mcpInitDone:
	case <-ctx.Done():
	case <-time.After(mcpTurnReadyWait):
	}
}

// Close releases resources held by the agent, including any MCP server sessions.
func (a *Agent) Close() error {
	if a.mcpManager != nil {
		return a.mcpManager.Close()
	}
	return nil
}

// SetSystemPrompt prepends a system message to the conversation.
func (a *Agent) SetSystemPrompt(prompt string) {
	sys := parallelworks.ChatMessage{
		Role:    "system",
		Content: prompt,
	}
	a.messages = append([]parallelworks.ChatMessage{sys}, a.messages...)
}

// InjectInstructions adds project instruction content as a user message.
// This is separate from the system prompt to avoid provider limitations.
func (a *Agent) InjectInstructions(content string) {
	if content == "" {
		return
	}
	a.messages = append(a.messages, parallelworks.ChatMessage{
		Role:    "user",
		Content: content,
	})
	// Add a brief assistant acknowledgment so the conversation flow is natural.
	a.messages = append(a.messages, parallelworks.ChatMessage{
		Role:    "assistant",
		Content: "I've read the project instructions and will follow them.",
	})
}

// SetMessages replaces the message history (used for session resume).
func (a *Agent) SetMessages(messages []parallelworks.ChatMessage) {
	a.messages = messages
}

// Messages returns the current message history.
func (a *Agent) Messages() []parallelworks.ChatMessage {
	return a.messages
}

// Usage returns the usage tracker.
func (a *Agent) Usage() *UsageTracker {
	return a.usage
}

// isBadRequestError reports whether the provider rejected the request payload
// outright, as opposed to a transient failure.
func isBadRequestError(err error) bool {
	var apiErr *parallelworks.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest
}

// imageTurnRejected reports whether a failed turn that carried image parts was
// rejected because the model can't accept images. The rejection reaches us in
// three shapes: a clean HTTP 400 (typed APIError), an upstream 400 forwarded
// mid-stream as an SSE error string (HTTP 200 + a data:{"error":...} event, so
// there is no status code to match on), or a message that names the modality.
// Callers gate this on having actually sent images, so a plain "bad request" is
// enough to treat as an image rejection.
func imageTurnRejected(err error) bool {
	if err == nil {
		return false
	}
	if isBadRequestError(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, s := range []string{"bad request", "image", "vision", "multimodal"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

func isUnauthorizedError(err error) bool {
	var apiErr *parallelworks.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized
}

// ApiErrorMessage extracts the user-facing message from a failed request:
// platform-shaped errors arrive pre-parsed as the SDK's ErrorResponse, the AI
// endpoints' OpenAI-style {"error":{"message"}} envelope is parsed here.
func ApiErrorMessage(err error) string {
	if resp, ok := errors.AsType[*parallelworks.ErrorResponse](err); ok {
		if resp.Detail.Message != apierror.UnknownErrorMessage {
			return resp.Detail.Message
		}
		return ""
	}
	apiErr, ok := errors.AsType[*parallelworks.APIError](err)
	if !ok || len(apiErr.Body) == 0 {
		return ""
	}
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(apiErr.Body, &envelope) != nil {
		return ""
	}
	return envelope.Error.Message
}

// currentClient returns the active SDK client under the client lock.
func (a *Agent) currentClient() *parallelworks.Client {
	a.clientMu.Lock()
	defer a.clientMu.Unlock()
	return a.client
}

// CurrentClient exposes the active SDK client to the TUI.
func (a *Agent) CurrentClient() *parallelworks.Client {
	return a.currentClient()
}

// Reauthenticate prompts for a fresh token/API key using the shared CLI secret
// prompt, persists it, then swaps in a rebuilt SDK client so subsequent turns
// use the new credential.
func (a *Agent) Reauthenticate() (string, error) {
	subject, err := lib.PromptAndAuthenticateCredential("")
	return a.finishReauthentication(subject, err)
}

// ReauthenticateWithCredential applies a credential obtained from the secure
// prompt subprocess. It exists so the TUI can use Bubble Tea's ExecProcess
// path, preserving normal Ctrl-C behavior during password entry.
func (a *Agent) ReauthenticateWithCredential(credential string) (string, error) {
	subject, err := lib.AuthenticateWithCredential(credential, "")
	return a.finishReauthentication(subject, err)
}

func (a *Agent) finishReauthentication(subject string, err error) (string, error) {
	if errors.Is(err, lib.ErrNoCredentialProvided) {
		return "Re-authentication cancelled.", nil
	}
	if err != nil {
		return "", fmt.Errorf("authentication failed: %w", err)
	}

	newClient, err := lib.GetSDKClient()
	if err != nil {
		return "", fmt.Errorf("failed to rebuild client after re-authentication: %w", err)
	}
	a.clientMu.Lock()
	a.client = newClient
	a.clientMu.Unlock()

	// Clear cached pricing/transport flags so they re-resolve for the new account.
	a.modelMetadataMu.Lock()
	a.modelMetadataLoaded = false
	a.responsesModels = nil
	a.providerUsageModels = nil
	a.modelMetadataMu.Unlock()

	if subject == "" {
		return "Re-authenticated successfully. You can continue chatting.", nil
	}
	return fmt.Sprintf("Re-authenticated as %s. You can continue chatting.", subject), nil
}

// retryDowngrades handles a 400 that may mean the model can't accept tools or
// tools: it retries progressively reduced request shapes (no cached reasoning,
// no tools) and latches the capability flags of the shape that worked, so later
// turns send that shape pre-flight. Image rejection is handled in runTurn, not
// here.
func (a *Agent) retryDowngrades(ctx context.Context, failed StreamResult, outgoing []parallelworks.ChatMessage, toolDefs []parallelworks.Tool, emit turnEmitter) StreamResult {
	dropTools := a.iterations == 1 && !a.disableTools && len(toolDefs) > 0

	type attempt struct {
		msgs   []parallelworks.ChatMessage
		tools  []parallelworks.Tool
		notice string
		latch  func()
	}
	var attempts []attempt
	// On the Responses transport, replayed reasoning items are the most likely
	// 400 cause (e.g. items produced by a different model); retry without them
	// first, and keep them stripped in the later fallbacks so a combined
	// failure (reasoning + tools) is still salvageable.
	if a.modelUsesResponses(ctx) && hasResponsesOutput(outgoing) {
		attempts = append(attempts, attempt{withoutResponsesOutput(outgoing), toolDefs,
			"*Retrying without cached reasoning...*\n\n",
			func() { a.clearResponsesOutput() }})
		outgoing = withoutResponsesOutput(outgoing)
	}
	if dropTools {
		attempts = append(attempts, attempt{outgoing, nil,
			"*Tool calling failed for this model. Retrying in chat-only mode...*\n\n",
			func() { a.disableTools = true }})
	}

	for _, at := range attempts {
		if ctx.Err() != nil {
			break
		}
		if emit.onChunk != nil {
			emit.onChunk(at.notice)
		}
		retry := collectStream(startTurnStream(ctx, a.currentClient(), a.model, at.msgs, at.tools, a.allocation, a.modelUsesResponses(ctx)), emit.onChunk)
		if retry.Err == nil {
			at.latch()
			return retry
		}
	}
	return failed
}

func messagesHaveImages(msgs []parallelworks.ChatMessage) bool {
	for i := range msgs {
		if hasImagePart(msgs[i].Content) {
			return true
		}
	}
	return false
}

func hasImagePart(c any) bool {
	switch v := c.(type) {
	case []contentPart:
		for _, p := range v {
			if p.Type == "image_url" {
				return true
			}
		}
	case []any:
		for _, part := range v {
			if pm, ok := part.(map[string]any); ok && pm["type"] == "image_url" {
				return true
			}
		}
	}
	return false
}

type turnEmitter struct {
	onChunk     func(string)
	onToolStart func(name, args string)
	onToolEnd   func(name, result string, isError bool)
}

func (a *Agent) runTurn(ctx context.Context, userPrompt string, emit turnEmitter, images []tui.ImageAttachment) (string, error) {
	a.waitMCPReady(ctx) // let fast MCP servers register before the first turn builds its tool list
	a.iterations = 0
	a.ensureModelMetadata(ctx)
	startIn, startOut, _ := a.usage.snapshot()
	turnStartTokens := startIn + startOut

	expanded, refImages := a.resolveFileRefs(userPrompt)
	images = append(images, refImages...)
	userMsg := parallelworks.ChatMessage{
		Role:    "user",
		Content: multimodalContent(expanded, images),
	}
	// Held in memory but not written to the session file until the model accepts
	// it, so a model that rejects the image leaves no orphaned message behind.
	a.messages = append(a.messages, userMsg)
	userMsgSaved := false

	for {
		a.iterations++
		if a.maxTurnTokens > 0 {
			curIn, curOut, _ := a.usage.snapshot()
			if (curIn+curOut)-turnStartTokens > a.maxTurnTokens {
				msg := fmt.Sprintf("Turn stopped: per-turn token budget of %d reached.", a.maxTurnTokens)
				if emit.onChunk != nil {
					emit.onChunk("\n*" + msg + "*\n")
				}
				a.compactAndSave(ctx)
				return msg, nil
			}
		}

		toolDefs := a.tools.Definitions()
		if a.disableTools {
			toolDefs = nil
		}
		outgoing := a.messages
		sentImages := messagesHaveImages(a.messages)
		result := collectStream(startTurnStream(ctx, a.currentClient(), a.model, outgoing, toolDefs, a.allocation, a.modelUsesResponses(ctx)), emit.onChunk)

		if result.Err != nil {
			if ctx.Err() == nil && sentImages && imageTurnRejected(result.Err) {
				// A model that got images and rejected the request almost always
				// can't take images (a clean 400, an upstream 400 forwarded as a
				// mid-stream SSE error string, or a message that names the modality).
				// Roll the unsent message back so the chat isn't wedged; the user can
				// resend without the image or switch to a vision model.
				if !userMsgSaved {
					a.messages = a.messages[:len(a.messages)-1]
				}
				if emit.onChunk != nil {
					emit.onChunk("\n⚠️ This model doesn't support image input. Remove the image and resend, or switch to a vision model with `/model`.\n")
				}
				return "", nil
			}
			if ctx.Err() == nil && isBadRequestError(result.Err) {
				result = a.retryDowngrades(ctx, result, outgoing, toolDefs, emit)
			}
			if result.Err != nil {
				// 401 means expired/invalid credentials; the SDK won't retry, so nudge /auth.
				if ctx.Err() == nil && isUnauthorizedError(result.Err) {
					if emit.onChunk != nil {
						emit.onChunk("\n⚠️ Authentication failed: your token or API key is expired or invalid.\nRun `/auth` to re-authenticate without leaving this session.\n")
					}
					return "", fmt.Errorf("authentication expired or invalid (run /auth to re-authenticate): %w", result.Err)
				}
				if msg := ApiErrorMessage(result.Err); msg != "" {
					return "", errors.New(msg)
				}
				return "", fmt.Errorf("stream error: %w", result.Err)
			}
		}

		if !userMsgSaved {
			a.persistUserMessage(userMsg)
			userMsgSaved = true
		}

		a.usage.AddUsage(a.model, result.Usage)

		assistantMsg := parallelworks.ChatMessage{
			Role:    "assistant",
			Content: result.Content,
		}
		if len(result.ToolCalls) > 0 {
			assistantMsg.ToolCalls = result.ToolCalls
		}
		if len(result.ResponsesOutput) > 0 {
			assistantMsg.ResponsesOutput = result.ResponsesOutput
		}
		a.appendMessage(assistantMsg)

		if len(result.ToolCalls) == 0 {
			a.compactAndSave(ctx)
			return result.Content, nil
		}

		for _, tc := range result.ToolCalls {
			toolName := tc.Function.Name
			toolArgs := tc.Function.Arguments

			if emit.onToolStart != nil {
				emit.onToolStart(toolName, toolArgs)
			}

			toolResult, err := a.tools.Execute(ctx, tc)
			isError := err != nil
			resultText := toolResult.Text
			if err != nil {
				resultText = fmt.Sprintf("Error: %s", err.Error())
			}

			if emit.onToolEnd != nil {
				emit.onToolEnd(toolName, resultText, isError)
			}

			toolMsg := parallelworks.ChatMessage{
				Role:       "tool",
				Content:    multimodalContent(resultText, toolResult.Images),
				ToolCallID: tc.ID,
			}
			a.appendMessage(toolMsg)
		}
	}
}

func (a *Agent) compactAndSave(ctx context.Context) {
	if ShouldCompact(a.usage, a.compactAt) {
		originalCount := len(a.messages)
		compacted, summary, err := CompactMessages(ctx, a.currentClient(), a.model, a.messages, a.allocation, a.modelUsesResponses(ctx))
		if err == nil {
			a.messages = compacted
			PersistCompaction(a.sessionId, compacted, summary, originalCount)
		}
	}
	if a.sessionId != "" {
		_ = a.saveHeader()
	}
}

func (a *Agent) RunTurn(ctx context.Context, userPrompt string, images ...tui.ImageAttachment) (string, error) {
	a.interacted = true
	return a.runTurn(ctx, userPrompt, turnEmitter{
		onChunk:     a.onContent,
		onToolStart: a.onToolStart,
		onToolEnd:   a.onToolEnd,
	}, images)
}

// Iterations returns how many streaming iterations the last turn took.
func (a *Agent) Iterations() int {
	return a.iterations
}

// SessionId returns the current local session ID, which changes when a different
// session is resumed mid-run.
func (a *Agent) SessionId() string {
	return a.sessionId
}

// SaveImageAttachment writes a pasted image into the session's cache folder so
// the transcript placeholder can link to it.
func (a *Agent) SaveImageAttachment(seq int, data []byte, mime string) (string, error) {
	ext := "png"
	if s, ok := strings.CutPrefix(mime, "image/"); ok && s != "" {
		if s == "jpeg" {
			s = "jpg"
		}
		ext = s
	}
	session := a.sessionId
	if session == "" {
		session = "unsaved"
	}
	path, err := paths.CacheFile("code-images", session, fmt.Sprintf("image-%d.%s", seq, ext))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// Model returns the current model.
func (a *Agent) Model() string {
	return a.model
}

// SetModel updates the model for subsequent turns.
func (a *Agent) SetModel(model string) {
	if model != a.model {
		// Encrypted reasoning items are scoped to the provider/model that
		// produced them; a different model must get plain chat-shaped history.
		a.clearResponsesOutput()
	}
	a.model = model
	// A different model may accept the tools the previous one rejected.
	a.disableTools = a.disableToolsCfg
}

// clearResponsesOutput drops cached Responses output items from the in-memory
// history, down-converting it to plain chat shape.
func (a *Agent) clearResponsesOutput() {
	for i := range a.messages {
		a.messages[i].ResponsesOutput = nil
	}
}

// SaveModelPreference persists the model choice to user config.
func (a *Agent) SaveModelPreference(model string) {
	SaveLastModel(model)
}

// Allocation returns the current budget allocation name.
func (a *Agent) Allocation() string {
	return a.allocation
}

// SetAllocation updates the allocation for subsequent turns.
func (a *Agent) SetAllocation(allocation string) {
	a.allocation = allocation
}

// SaveAllocationPreference persists the allocation choice to user config.
func (a *Agent) SaveAllocationPreference(allocation string) {
	SaveLastAllocation(allocation)
}

// PermissionModeString returns the current permission mode as a string.
func (a *Agent) PermissionModeString() string {
	return a.engine.Mode().String()
}

// CyclePermissionMode advances to the next permission mode, persists it as the
// last-chosen mode, and returns its name. The registry shares the same engine
// pointer, so no rebuild is needed.
func (a *Agent) CyclePermissionMode() string {
	a.engine.SetMode(a.engine.Mode().Cycle())
	mode := a.engine.Mode().String()
	SaveLastPermissionMode(mode)
	return mode
}

// AllowedRules returns the allow rules in effect for this session.
func (a *Agent) AllowedRules() []string {
	return a.engine.Allowlist().Entries()
}

// AddAllowedRule applies an allow rule to the session and persists it to user
// settings.
func (a *Agent) AddAllowedRule(rule string) error {
	rule = strings.TrimSpace(rule)
	if _, err := permissions.ParseEntry(rule); err != nil {
		return err
	}
	rules := a.AllowedRules()
	if slices.Contains(rules, rule) {
		return fmt.Errorf("rule already in the allowlist: %s", rule)
	}
	a.engine.SetAllowlist(permissions.NewAllowlist(append(rules, rule)))
	AddSavedAllowRule(rule)
	return nil
}

// RemoveAllowedRule drops an allow rule from the session and user settings,
// reporting whether it was present.
func (a *Agent) RemoveAllowedRule(rule string) bool {
	rules := a.AllowedRules()
	i := slices.Index(rules, rule)
	if i < 0 {
		return false
	}
	a.engine.SetAllowlist(permissions.NewAllowlist(slices.Delete(rules, i, i+1)))
	RemoveSavedAllowRule(rule)
	return true
}

// AttributionEnabled reports whether pw code appends its co-authored-by trailer.
func (a *Agent) AttributionEnabled() bool {
	return LoadSettings(a.workspace).AttributionEnabled()
}

// SetAttribution persists the co-authored-by preference and rebuilds the system
// prompt so the change applies to the current session, not just the next launch.
func (a *Agent) SetAttribution(enabled bool) {
	SaveLastIncludeCoAuthoredBy(enabled)
	a.rebuildSystemPrompt()
}

// AutoScrollEnabled reports whether the full-screen transcript follows new
// output. It defaults to true when unset.
func (a *Agent) AutoScrollEnabled() bool {
	return LoadSettings(a.workspace).AutoScrollEnabled()
}

// SetAutoScroll persists the auto-scroll (follow) preference.
func (a *Agent) SetAutoScroll(enabled bool) {
	SaveLastAutoScroll(enabled)
}

// ReduceMotionEnabled reports whether spinner animation is suppressed. It
// defaults to false when unset.
func (a *Agent) ReduceMotionEnabled() bool {
	return LoadSettings(a.workspace).ReduceMotionEnabled()
}

// SetReduceMotion persists the reduce-motion preference.
func (a *Agent) SetReduceMotion(enabled bool) {
	SaveLastReduceMotion(enabled)
}

// rebuildSystemPrompt regenerates the system prompt from current settings,
// replacing the existing system message in place (or prepending one if absent).
func (a *Agent) rebuildSystemPrompt() {
	prompt := BuildSystemPrompt(a.workspace, a.engine.Mode(), a.tools)
	if len(a.messages) > 0 && a.messages[0].Role == "system" {
		a.messages[0].Content = prompt
		return
	}
	a.SetSystemPrompt(prompt)
}

// Tools returns the tool registry.
func (a *Agent) Tools() *ToolRegistry {
	return a.tools
}

// AgentCallbacks holds callback functions for agent events.
type AgentCallbacks struct {
	OnContent   func(string)
	OnToolStart func(name string, args string)
	OnToolEnd   func(name string, result string, isError bool)
}

// SetCallbacks updates the agent's event callbacks.
func (a *Agent) SetCallbacks(cb AgentCallbacks) {
	a.onContent = cb.OnContent
	a.onToolStart = cb.OnToolStart
	a.onToolEnd = cb.OnToolEnd
}

// SetInteractiveCallbacks sets the confirmation and user-input callbacks.
// These are set separately because they may reference the agent itself.
func (a *Agent) SetInteractiveCallbacks(confirm func(command, reason string) (allowed bool, feedback string), ask AskUserFunc) {
	a.confirmDangerous = confirm
	a.askUser = ask

	// Rebuild the registry with the new callbacks, reusing the engine to keep
	// mode/allowlist and re-seeding MCP tools; the lock guards against a
	// concurrent background ConnectMCP.
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	a.tools = NewToolRegistry(ToolRegistryConfig{
		Workspace:        a.workspace,
		Engine:           a.engine,
		ConfirmDangerous: a.confirm,
		AskUser:          ask,
		ExtraTools:       append([]ToolImpl(nil), a.mcpTools...),
		AddDirs:          a.addDirs,
	})
}

// confirm dispatches a permission request to the active streaming turn's
// confirm path when one is installed, falling back to the direct callback.
func (a *Agent) confirm(command, reason string) (bool, string) {
	if a.turnConfirm != nil {
		return a.turnConfirm(command, reason)
	}
	if a.confirmDangerous != nil {
		return a.confirmDangerous(command, reason)
	}
	return false, ""
}

// UsageStatusLine returns a compact usage summary for the status bar.
func (a *Agent) UsageStatusLine() string {
	return a.usage.StatusLine()
}

// UsageTokens returns cumulative input and output token counts.
func (a *Agent) UsageTokens() (int64, int64) {
	in, out, _ := a.usage.snapshot()
	return in, out
}

func (a *Agent) ensureModelMetadata(ctx context.Context) {
	a.modelMetadataMu.RLock()
	loaded := a.modelMetadataLoaded
	a.modelMetadataMu.RUnlock()
	if loaded {
		return
	}
	resp, err := a.currentClient().ListAiChatModels(ctx)
	if err != nil {
		return
	}
	a.SetModelCatalog(resp.Data)
}

// SetModelCatalog records model capabilities and pricing returned by the platform.
func (a *Agent) SetModelCatalog(models []parallelworks.ModelEntry) {
	pricing := make(map[string]ModelPricing)
	responsesModels := make(map[string]bool)
	providerUsageModels := make(map[string]providerUsageTarget)
	for _, m := range models {
		if m.SupportsResponses != nil && *m.SupportsResponses {
			responsesModels[m.ID] = true
		}
		if m.SupportsUsage != nil && *m.SupportsUsage &&
			m.ProviderName != nil && *m.ProviderName != "" {
			owner := ""
			if m.ProviderOwner != nil {
				owner = *m.ProviderOwner
			}
			if owner != "" || strings.HasPrefix(m.ID, "org:") {
				providerUsageModels[m.ID] = providerUsageTarget{owner: owner, name: *m.ProviderName}
			}
		}
		if m.UsageNotSupported != nil && *m.UsageNotSupported {
			continue
		}
		var in, out float64
		if m.InputRate != nil {
			in = *m.InputRate
		}
		if m.OutputRate != nil {
			out = *m.OutputRate
		}
		if in > 0 || out > 0 {
			pricing[m.ID] = ModelPricing{InputPerToken: in, OutputPerToken: out}
		}
	}
	a.usage.SetPricing(pricing)
	a.modelMetadataMu.Lock()
	a.responsesModels = responsesModels
	a.providerUsageModels = providerUsageModels
	a.modelMetadataLoaded = true
	a.modelMetadataMu.Unlock()
}

// modelUsesResponses reports whether the active model should be reached over
// the native Responses API. Unknown models (or a failed models fetch) fall
// back to chat completions.
func (a *Agent) modelUsesResponses(ctx context.Context) bool {
	a.ensureModelMetadata(ctx)
	a.modelMetadataMu.RLock()
	defer a.modelMetadataMu.RUnlock()
	return a.responsesModels[a.model]
}

// ProviderUsageAvailable reports whether the active model's provider exposes usage information.
func (a *Agent) ProviderUsageAvailable() bool {
	a.modelMetadataMu.RLock()
	defer a.modelMetadataMu.RUnlock()
	_, ok := a.providerUsageModels[a.model]
	return ok
}

func (a *Agent) providerUsageTarget(ctx context.Context) (providerUsageTarget, bool) {
	a.ensureModelMetadata(ctx)
	a.modelMetadataMu.RLock()
	defer a.modelMetadataMu.RUnlock()
	target, ok := a.providerUsageModels[a.model]
	return target, ok
}

// AgentStreamEvent is an event emitted during a streaming agent turn.
// Matches tui.AgentEvent shape for interface compatibility.
type AgentStreamEvent struct {
	Type    string // "chunk", "tool_start", "tool_end", "done", "error"
	Content string
	Name    string
	Args    string
	Result  string
	IsError bool
	Iters   int
}

func (a *Agent) RunTurnStreaming(ctx context.Context, userPrompt string, images ...tui.ImageAttachment) <-chan any {
	a.interacted = true
	ch := make(chan any, 64)

	// Wait for any prior turn's done signal so its interruption marker lands before this prompt;
	// without it a fast resubmit could interleave turns and resume the abandoned task.
	a.turnMu.Lock()
	prevDone := a.turnDone
	done := make(chan struct{})
	a.turnDone = done
	a.turnMu.Unlock()

	go func() {
		defer close(ch)
		defer close(done)
		if prevDone != nil {
			<-prevDone
		}
		// Confirm prompts ride the same channel as tool events so the TUI sees them strictly in order;
		// out-of-band delivery can race ahead of a buffered tool_start and leave the goroutine blocked.
		if a.confirmDangerous != nil {
			a.turnConfirm = turnConfirmFunc(ctx, ch, a.ApprovePathsFromCommand)
			defer func() { a.turnConfirm = nil }()
		}
		// Abandon sends on context cancellation so a full buffer never parks this goroutine.
		send := func(ev AgentStreamEvent) {
			select {
			case ch <- ev:
			case <-ctx.Done():
			}
		}
		emit := turnEmitter{
			onChunk: func(chunk string) {
				send(AgentStreamEvent{Type: "chunk", Content: chunk})
			},
			onToolStart: func(name, args string) {
				send(AgentStreamEvent{Type: "tool_start", Name: name, Args: args})
			},
			onToolEnd: func(name, result string, isError bool) {
				send(AgentStreamEvent{Type: "tool_end", Name: name, Result: result, IsError: isError})
			},
		}
		content, err := a.runTurn(ctx, userPrompt, emit, images)
		if err != nil {
			// Record an interruption marker so the next prompt starts fresh.
			if ctx.Err() != nil {
				a.recordInterruption()
			}
			send(AgentStreamEvent{Type: "error", Content: err.Error()})
			return
		}
		send(AgentStreamEvent{Type: "done", Content: content, Iters: a.iterations})
	}()

	return ch
}

// recordInterruption closes dangling tool calls (interrupt can land before the tool loop records results) then appends the interruption marker.
func (a *Agent) recordInterruption() {
	if n := len(a.messages); n > 0 {
		if last := a.messages[n-1]; last.Role == "assistant" && len(last.ToolCalls) > 0 {
			for _, tc := range last.ToolCalls {
				a.appendMessage(parallelworks.ChatMessage{
					Role:       "tool",
					Content:    "Tool execution was interrupted by the user.",
					ToolCallID: tc.ID,
				})
			}
		}
	}
	a.appendMessage(parallelworks.ChatMessage{
		Role:    "assistant",
		Content: "[Request interrupted by the user.]",
	})
}

func (a *Agent) appendMessage(msg parallelworks.ChatMessage) {
	a.messages = append(a.messages, msg)
	if a.sessionId != "" {
		a.ensureSessionHeader()
		_ = AppendMessage(a.sessionId, msg)
	}
}

// persistUserMessage writes a user message that is already in a.messages to the
// session file. runTurn holds the message out of the file until the model
// accepts it (so a rejected image leaves nothing behind), then calls this.
func (a *Agent) persistUserMessage(msg parallelworks.ChatMessage) {
	if a.sessionId != "" {
		a.ensureSessionHeader()
		_ = AppendMessage(a.sessionId, msg)
	}
}

// turnConfirmFunc routes confirm requests through the turn channel with cancellation on both send and reply.
func turnConfirmFunc(ctx context.Context, events chan<- any, approveDirs func(command string)) func(command, reason string) (bool, string) {
	return func(command, reason string) (bool, string) {
		resp := make(chan tui.ConfirmResult, 1)
		select {
		case events <- tui.ConfirmRequestMsg{Command: command, Reason: reason, Result: resp}:
		case <-ctx.Done():
			return false, "interrupted by user"
		}
		select {
		case r := <-resp:
			if r.Allowed && r.AllowDir && approveDirs != nil {
				approveDirs(command)
			}
			return r.Allowed, r.DenyMessage
		case <-ctx.Done():
			return false, "interrupted by user"
		}
	}
}

func (e AgentStreamEvent) GetType() string    { return e.Type }
func (e AgentStreamEvent) GetContent() string { return e.Content }
func (e AgentStreamEvent) GetName() string    { return e.Name }
func (e AgentStreamEvent) GetArgs() string    { return e.Args }
func (e AgentStreamEvent) GetResult() string  { return e.Result }
func (e AgentStreamEvent) GetIsError() bool   { return e.IsError }
func (e AgentStreamEvent) GetIters() int      { return e.Iters }

func (a *Agent) ApprovePathsFromCommand(command string) {
	// An outside-workspace read approval must not become a Bash write approval.
	if path, ok := strings.CutPrefix(command, readFileConfirmPrefix); ok {
		for _, t := range a.tools.tools {
			if rf, ok := t.(*ReadFileTool); ok {
				rf.approveDir(filepath.Dir(path))
				return
			}
		}
		return
	}
	for _, t := range a.tools.tools {
		if bash, ok := t.(*BashTool); ok {
			bash.recordApprovedPaths(command)
			return
		}
	}
}

// ensureSessionHeader creates the session file before its first entry; nothing
// is persisted at startup so launches where nothing is sent leave no session behind.
func (a *Agent) ensureSessionHeader() {
	if a.headerSaved {
		return
	}
	exists, err := sessionFileExists(a.sessionId)
	if err != nil {
		return
	}
	if exists {
		a.headerSaved = true
		return
	}
	_ = a.saveHeader()
}

// saveHeader persists the current header and records that the file now exists.
func (a *Agent) saveHeader() error {
	if err := SaveSession(a.sessionHeader()); err != nil {
		return err
	}
	a.headerSaved = true
	return nil
}

// sessionHeader is the single source for header writes: headers are append-only
// and last-write-wins on load, so every save must carry all fields or it would
// clobber Name/CreatedAt written by an earlier one.
func (a *Agent) sessionHeader() *Session {
	if a.session == nil {
		if s, _, err := LoadSession(a.sessionId); err == nil {
			a.session = s
		} else {
			a.session = &Session{Id: a.sessionId}
		}
	}
	a.session.Id = a.sessionId
	a.session.Model = a.model
	a.session.Workspace = a.workspace
	if a.session.CreatedAt.IsZero() {
		a.session.CreatedAt = time.Now()
	}
	a.session.UpdatedAt = time.Now()
	return a.session
}

// SeedSessionHeader adopts an already-loaded header so later saves don't re-read
// it from disk; the file is known to exist, so the header is marked saved.
func (a *Agent) SeedSessionHeader(session *Session) {
	a.session = session
	a.headerSaved = true
}

// HasSavedSession reports whether the current session has a file on disk.
func (a *Agent) HasSavedSession() bool {
	if a.sessionId == "" {
		return false
	}
	exists, _ := sessionFileExists(a.sessionId)
	return exists
}

// ResumableSessions lists saved sessions for the resume picker, newest first.
func (a *Agent) ResumableSessions() []tui.SessionInfo {
	summaries, err := ListSessions()
	if err != nil {
		return nil
	}
	out := make([]tui.SessionInfo, 0, len(summaries))
	for _, s := range summaries {
		out = append(out, tui.SessionInfo{
			Id:        s.Id,
			Name:      s.Name,
			Preview:   s.Preview,
			Workspace: s.Workspace,
			Model:     s.Model,
			Messages:  s.Messages,
			CreatedAt: s.CreatedAt,
			UpdatedAt: s.UpdatedAt,
		})
	}
	return out
}

// WaitForTurn blocks until any in-flight turn goroutine has finished. A slash
// command that mutates session state must call this first: after an interrupt
// the TUI returns to ready while the turn goroutine is still draining, and its
// trailing writes (the interruption marker) would otherwise land in whatever
// session the command switched to.
func (a *Agent) WaitForTurn() {
	a.turnMu.Lock()
	done := a.turnDone
	a.turnMu.Unlock()
	if done != nil {
		<-done
	}
}

// ResumeSession loads a saved session into the agent; the system prompt is rebuilt rather than stored.
func (a *Agent) ResumeSession(id string) error {
	session, messages, err := LoadSession(id)
	if err != nil {
		return err
	}
	a.ResumeLoadedSession(session, messages)
	return nil
}

// ResumeLoadedSession adopts an already-loaded session and its messages, so a
// caller that just read the file (e.g. the resume path) doesn't parse it twice.
func (a *Agent) ResumeLoadedSession(session *Session, messages []parallelworks.ChatMessage) {
	a.WaitForTurn()
	a.sessionId = session.Id
	a.SeedSessionHeader(session)
	if session.Model != "" {
		a.model = session.Model
	}
	sys := parallelworks.ChatMessage{Role: "system", Content: BuildSystemPrompt(a.workspace, a.engine.Mode(), a.tools)}
	a.messages = append([]parallelworks.ChatMessage{sys}, messages...)
	a.usage = &UsageTracker{}
	a.disableTools = a.disableToolsCfg
	a.interacted = true
}

func (a *Agent) Interacted() bool {
	return a.interacted
}

// ConversationHistory returns the current conversation as display items, omitting the system message.
func (a *Agent) ConversationHistory() []tui.HistoryItem {
	return messagesToHistory(a.messages)
}

// SessionHistory returns a saved session's conversation as display items,
// read-only — it does not adopt the session the way ResumeSession does.
func (a *Agent) SessionHistory(id string) ([]tui.HistoryItem, error) {
	_, messages, err := LoadSession(id)
	if err != nil {
		return nil, err
	}
	return messagesToHistory(messages), nil
}

// messagesToHistory maps chat messages to display items; the system message has
// no case and is dropped.
func messagesToHistory(messages []parallelworks.ChatMessage) []tui.HistoryItem {
	var items []tui.HistoryItem
	for _, msg := range messages {
		switch msg.Role {
		case "user":
			items = append(items, tui.HistoryItem{Kind: "user", Text: stripFileRefContents(contentText(msg.Content))})
		case "assistant":
			if text := contentText(msg.Content); strings.TrimSpace(text) != "" {
				items = append(items, tui.HistoryItem{Kind: "assistant", Text: text})
			}
			for _, tc := range msg.ToolCalls {
				items = append(items, tui.HistoryItem{Kind: "tool_call", ToolName: tc.Function.Name, ToolArgs: tc.Function.Arguments})
			}
		case "tool":
			items = append(items, tui.HistoryItem{Kind: "tool_result", Text: contentText(msg.Content)})
		}
	}
	return items
}

// stripFileRefContents collapses the @file bodies that resolveFileRefs inlines
// into a prompt back to the bare @ref the user typed, for transcript display.
// The model still receives the full contents; a.messages is unchanged.
func stripFileRefContents(text string) string {
	before, _, _ := strings.Cut(text, fileRefContentsMarker)
	return before
}

// LoadInputHistory returns prompts previously submitted in this workspace.
func (a *Agent) LoadInputHistory() []string {
	return LoadInputHistory(a.workspace)
}

// AppendInputHistory persists a submitted prompt for this workspace.
func (a *Agent) AppendInputHistory(text string) {
	_ = AppendInputHistory(a.workspace, text)
}

// shellShortcutTimeout bounds a `!` shell command; a hung command is killed
// rather than freezing the session indefinitely.
const shellShortcutTimeout = 2 * time.Minute

// userShell is the shell a `!` shortcut runs the user's command in — their login
// shell ($SHELL, e.g. zsh), falling back to bash when it's unset.
func userShell() string {
	if sh := env.Shell(); sh != "" {
		return sh
	}
	return "bash"
}

// RunShellCommand runs a user-invoked `!` shell command directly in the user's
// login shell in the workspace, bypassing the model and the permission engine
// (the user typed it, so there's nothing to approve). The command and its output
// are recorded as a user message so the model sees them on the next turn. It
// returns the output for the TUI to display.
func (a *Agent) RunShellCommand(ctx context.Context, command string) (string, error) {
	// Join the turn-serialization protocol: appendMessage is not concurrency-safe,
	// so a later turn or /clear must wait for this command's write, and this
	// command must wait for any prior turn (it can outlive a UI interrupt).
	a.turnMu.Lock()
	prevDone := a.turnDone
	done := make(chan struct{})
	a.turnDone = done
	a.turnMu.Unlock()
	defer close(done)
	if prevDone != nil {
		<-prevDone
	}

	output, err := runShellCommand(ctx, a.workspace, userShell(), command, shellShortcutTimeout)

	// An interrupted command is dropped from the display; keep the transcript
	// consistent by not recording it either.
	if ctx.Err() != nil {
		return output, err
	}
	a.interacted = true
	a.appendMessage(parallelworks.ChatMessage{
		Role:    "user",
		Content: fmt.Sprintf("<shell-input>%s</shell-input>\n<shell-stdout>%s</shell-stdout>", command, output),
	})
	return output, err
}

// RecordCommandOutput records an informational slash command and its output as a
// user message so the model can reference it on the next turn. Commands not
// marked Record, and empty output, are ignored. Runs synchronously from the TUI
// event loop while no turn is active, so it appends directly.
func (a *Agent) RecordCommandOutput(name, args, output string) {
	if !SlashCommands()[name].Record || strings.TrimSpace(output) == "" {
		return
	}
	cmd := "/" + name
	if args != "" {
		cmd += " " + args
	}
	a.interacted = true
	a.appendMessage(parallelworks.ChatMessage{
		Role:    "user",
		Content: fmt.Sprintf("<command-input>%s</command-input>\n<command-stdout>%s</command-stdout>", cmd, output),
	})
}

// SearchFiles returns matches for the @ picker. A path-like query (~, /, ./,
// ../) browses the filesystem so out-of-workspace paths like @~/Downloads are
// discoverable; anything else fuzzy-matches the workspace file list, which is
// walked once and cached to keep typing responsive.
func (a *Agent) SearchFiles(query string) []string {
	if isPathLikeQuery(query) {
		return listPathCompletions(query, a.workspace)
	}
	a.fileListOnce.Do(func() {
		a.fileList = ListWorkspaceFiles(a.workspace)
	})
	return RankFiles(a.fileList, query, 12)
}

func isPathLikeQuery(q string) bool {
	return q == ".." ||
		strings.HasPrefix(q, "~") ||
		strings.HasPrefix(q, "/") ||
		strings.HasPrefix(q, "./") ||
		strings.HasPrefix(q, "../")
}

// listPathCompletions lists the directory named by a path-like @ query, filtered
// by the partial basename, so the picker can browse the filesystem. The returned
// paths keep the query's typed form (~ unexpanded) so submit-time resolution
// re-expands them; directories get a trailing slash so selecting one keeps
// browsing inward.
func listPathCompletions(query, workspace string) []string {
	var dirPrefix, partial string
	if slash := strings.LastIndex(query, "/"); slash >= 0 {
		dirPrefix = query[:slash+1]
		partial = query[slash+1:]
	} else {
		dirPrefix = query + "/"
	}

	realDir := "/"
	if trimmed := strings.TrimSuffix(dirPrefix, "/"); trimmed != "" {
		realDir = resolveWorkspacePath(workspace, trimmed)
	}
	entries, err := os.ReadDir(realDir)
	if err != nil {
		return nil
	}
	lowerPartial := strings.ToLower(partial)
	var out []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(partial, ".") {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(name), lowerPartial) {
			continue
		}
		entry := dirPrefix + name
		if e.IsDir() {
			entry += "/"
		}
		out = append(out, entry)
	}
	slices.SortStableFunc(out, func(a, b string) int {
		ad, bd := strings.HasSuffix(a, "/"), strings.HasSuffix(b, "/")
		if ad != bd {
			if ad {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	if len(out) > 50 {
		out = out[:50]
	}
	return out
}

// RenameSession assigns a user-facing label to the current session.
func (a *Agent) RenameSession(name string) error {
	if a.sessionId == "" {
		return errors.New("no active session to rename")
	}
	a.WaitForTurn()
	a.sessionHeader().Name = name
	return a.saveHeader()
}

// contentText extracts the concatenated text parts of a message Content, which
// may be a plain string, []contentPart, or the []any shape after JSONL reload.
func contentText(c any) string {
	switch v := c.(type) {
	case string:
		return v
	case []contentPart:
		var b strings.Builder
		for _, p := range v {
			if p.Type == "text" {
				b.WriteString(p.Text)
			}
		}
		return b.String()
	case []any:
		var b strings.Builder
		for _, part := range v {
			pm, ok := part.(map[string]any)
			if !ok || pm["type"] != "text" {
				continue
			}
			if s, ok := pm["text"].(string); ok {
				b.WriteString(s)
			}
		}
		return b.String()
	}
	return ""
}

const (
	maxRefImageReadBytes = 25 << 20 // refuse to slurp an absurd file for an @image ref
	maxRefImageBytes     = 5 << 20  // per-image budget sent to the model (mirrors the paste path)
	maxRefImageDim       = 8000
)

var imageRefExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
}

// fileRefContentsMarker prefixes each @file body that resolveFileRefs inlines
// into a prompt. The transcript strips from this marker on so a resumed session
// shows the @ref the user typed, not the whole file (stripFileRefContents).
const fileRefContentsMarker = "\n\n--- Contents of @"

// resolveFileRefs handles @path references in the prompt. Image files are read,
// size-fitted, and returned as attachments so the model receives them as images;
// other readable workspace files have their contents inlined as text. Image refs
// may point outside the workspace (e.g. @../shot.png or @~/Downloads/shot.png)
// because the user is explicitly attaching a file, whereas text refs stay
// workspace-bounded.
func (a *Agent) resolveFileRefs(prompt string) (string, []tui.ImageAttachment) {
	var b strings.Builder
	b.WriteString(prompt)
	var images []tui.ImageAttachment
	seen := map[string]bool{}
	for field := range strings.FieldsSeq(prompt) {
		if !strings.HasPrefix(field, "@") || len(field) == 1 {
			continue
		}
		// Trim trailing prose punctuation so "look at @a.png, @b.png." resolves
		// both refs; the picker inserts clean paths, so only hand-typed refs hit this.
		ref := strings.TrimRight(strings.TrimPrefix(field, "@"), ",.;:!?)]}")
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true

		if imageRefExts[strings.ToLower(filepath.Ext(ref))] {
			if img, ok := a.loadImageRef(ref); ok {
				images = append(images, img)
			}
			continue
		}

		full := resolveWorkspacePath(a.workspace, ref)
		if rel, err := filepath.Rel(a.workspace, full); err != nil || strings.HasPrefix(rel, "..") {
			continue // outside the workspace
		}
		data, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		const maxRefBytes = 50 * 1024
		if len(data) > maxRefBytes {
			data = data[:maxRefBytes]
		}
		fmt.Fprintf(&b, fileRefContentsMarker+"%s ---\n%s", ref, string(data))
	}
	return b.String(), images
}

// loadImageRef reads an @path image reference and fits it to the model's budget.
// The mime is taken from the fitted bytes since FitImage re-encodes oversized
// images to PNG.
func (a *Agent) loadImageRef(ref string) (tui.ImageAttachment, bool) {
	img, ok := readFittedImage(resolveWorkspacePath(a.workspace, ref))
	if !ok {
		return tui.ImageAttachment{}, false
	}
	img.Placeholder = "@" + ref
	return img, true
}

// readFittedImage reads an image file at an absolute path and fits it to the
// model's budget, returning ok=false if it is not a readable image. The mime is
// taken from the fitted bytes since FitImage re-encodes oversized images to PNG.
func readFittedImage(path string) (tui.ImageAttachment, bool) {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() || fi.Size() > maxRefImageReadBytes {
		return tui.ImageAttachment{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(http.DetectContentType(data), "image/") {
		return tui.ImageAttachment{}, false
	}
	fitted, err := lib.FitImage(data, maxRefImageBytes, maxRefImageDim)
	if err != nil {
		return tui.ImageAttachment{}, false
	}
	return tui.ImageAttachment{Path: path, Mime: http.DetectContentType(fitted), Data: fitted}, true
}

// multimodalContent builds a ChatMessage Content value: a plain string when
// there are no images, else an OpenAI-style parts array with the text followed
// by image_url data URLs. Used for both user messages and image-bearing tool
// results.
func multimodalContent(text string, images []tui.ImageAttachment) any {
	if len(images) == 0 {
		return text
	}
	parts := []contentPart{{Type: "text", Text: text}}
	for _, img := range images {
		parts = append(parts, contentPart{
			Type:     "image_url",
			ImageURL: &imageURLPart{URL: "data:" + img.Mime + ";base64," + base64.StdEncoding.EncodeToString(img.Data)},
		})
	}
	return parts
}

// expandTilde resolves a leading ~ or ~/ to the user's home directory so an
// image ref like @~/Downloads/shot.png works.
func expandTilde(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if p == "~" {
		return home
	}
	return filepath.Join(home, p[2:])
}

// resolveWorkspacePath expands a leading ~ and resolves a still-relative path
// against the workspace root.
func resolveWorkspacePath(workspace, p string) string {
	p = expandTilde(p)
	if !filepath.IsAbs(p) {
		p = filepath.Join(workspace, p)
	}
	return p
}

func (a *Agent) ResolveCustomCommand(name, args string) (string, bool) {
	cmd, ok := a.customCommands[name]
	if !ok {
		return "", false
	}
	return ResolveCommandTemplate(cmd.Body, args), true
}

// HandleSlashCommand executes a slash command and returns the output.
func (a *Agent) HandleSlashCommand(ctx context.Context, name, args string) (string, error) {
	cmds := SlashCommands()
	handler, ok := cmds[name]
	if name == "usage" {
		_, ok = a.providerUsageTarget(ctx)
	}
	if !ok {
		return fmt.Sprintf("Unknown command: /%s. Type /help for available commands.", name), nil
	}
	return handler.Handler(ctx, a, args)
}
