package code

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/cmd/cli/internal/env"
	"github.com/parallelworks/core/cmd/cli/lib"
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
	stripImages     bool // current model rejected image parts; downgrade at send until the model changes
	interacted      bool // a turn ran or a session was resumed this run

	customCommands map[string]CustomCommand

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

	pricingLoaded   bool            // set once per-model pricing has been resolved from the platform
	responsesModels map[string]bool // model IDs the gateway serves via the native Responses API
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

	a.tools = NewToolRegistry(ToolRegistryConfig{
		Workspace:        cfg.Workspace,
		Engine:           a.engine,
		ConfirmDangerous: cfg.ConfirmDangerous,
		AskUser:          cfg.AskUser,
		AddDirs:          cfg.AddDirs,
	})

	return a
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

const maxIterationsPerTurn = 50

// isBadRequestError reports whether the provider rejected the request payload
// outright, as opposed to a transient failure.
func isBadRequestError(err error) bool {
	var apiErr *parallelworks.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest
}

// retryDowngrades handles a 400 that may mean the model can't accept tools or
// images: it retries progressively reduced request shapes (no tools, no
// images, neither) and latches the capability flags of the shape that worked,
// so later turns send that shape pre-flight. Image removal is wire-only —
// history keeps its images for a later vision model.
func (a *Agent) retryDowngrades(ctx context.Context, failed StreamResult, outgoing []parallelworks.ChatMessage, toolDefs []parallelworks.Tool, emit turnEmitter) StreamResult {
	stripped, hadImages := withoutImageParts(a.messages)
	dropTools := a.iterations == 1 && !a.disableTools && len(toolDefs) > 0
	dropImages := hadImages && !a.stripImages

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
	// failure (reasoning + tools/images) is still salvageable.
	if a.modelUsesResponses(ctx) && hasResponsesOutput(outgoing) {
		attempts = append(attempts, attempt{withoutResponsesOutput(outgoing), toolDefs,
			"*Retrying without cached reasoning...*\n\n",
			func() { a.clearResponsesOutput() }})
		outgoing = withoutResponsesOutput(outgoing)
		stripped = withoutResponsesOutput(stripped)
	}
	if dropTools {
		attempts = append(attempts, attempt{outgoing, nil,
			"*Tool calling failed for this model. Retrying in chat-only mode...*\n\n",
			func() { a.disableTools = true }})
	}
	if dropImages {
		attempts = append(attempts, attempt{stripped, toolDefs,
			"*This model rejected image input. Retrying without images...*\n\n",
			func() { a.stripImages = true }})
	}
	if dropTools && dropImages {
		attempts = append(attempts, attempt{stripped, nil,
			"*Retrying without images or tools...*\n\n",
			func() { a.disableTools = true; a.stripImages = true }})
	}

	for _, at := range attempts {
		if ctx.Err() != nil {
			break
		}
		if emit.onChunk != nil {
			emit.onChunk(at.notice)
		}
		retry := collectStream(startTurnStream(ctx, a.client, a.model, at.msgs, at.tools, a.allocation, a.modelUsesResponses(ctx)), emit.onChunk)
		if retry.Err == nil {
			at.latch()
			return retry
		}
	}
	return failed
}

// withoutImageParts returns a copy of messages with image parts downgraded to
// their text, and whether any were removed.
func withoutImageParts(messages []parallelworks.ChatMessage) ([]parallelworks.ChatMessage, bool) {
	stripped := false
	out := slices.Clone(messages)
	for i := range out {
		if hasImagePart(out[i].Content) {
			out[i].Content = contentText(out[i].Content)
			stripped = true
		}
	}
	return out, stripped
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
	a.iterations = 0
	a.ensurePricing(ctx)
	startIn, startOut, _ := a.usage.snapshot()
	turnStartTokens := startIn + startOut

	expanded, refImages := a.resolveFileRefs(userPrompt)
	images = append(images, refImages...)
	userMsg := parallelworks.ChatMessage{
		Role:    "user",
		Content: multimodalContent(expanded, images),
	}
	a.appendMessage(userMsg)

	if a.stripImages && emit.onChunk != nil {
		if _, withheld := withoutImageParts(a.messages); withheld {
			emit.onChunk("*Images in this conversation are withheld — this model doesn't accept image input.*\n\n")
		}
	}

	for {
		a.iterations++
		if a.iterations > maxIterationsPerTurn {
			return "", fmt.Errorf("exceeded maximum iterations (%d) per turn — possible infinite loop", maxIterationsPerTurn)
		}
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
		if a.stripImages {
			outgoing, _ = withoutImageParts(a.messages)
		}
		result := collectStream(startTurnStream(ctx, a.client, a.model, outgoing, toolDefs, a.allocation, a.modelUsesResponses(ctx)), emit.onChunk)

		if result.Err != nil {
			if ctx.Err() == nil && isBadRequestError(result.Err) {
				result = a.retryDowngrades(ctx, result, outgoing, toolDefs, emit)
			}
			if result.Err != nil {
				return "", fmt.Errorf("stream error: %w", result.Err)
			}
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
		compacted, summary, err := CompactMessages(ctx, a.client, a.model, a.messages, a.allocation, a.modelUsesResponses(ctx))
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
	// A different model may accept the tools or images the previous one rejected.
	a.disableTools = a.disableToolsCfg
	a.stripImages = false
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

	// Re-create the tool registry with the new callbacks, reusing the same
	// engine so the current mode and allowlist are preserved.
	a.tools = NewToolRegistry(ToolRegistryConfig{
		Workspace:        a.workspace,
		Engine:           a.engine,
		ConfirmDangerous: a.confirm,
		AskUser:          ask,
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

// ensurePricing resolves per-model pricing once per session; non-fatal — models without a rate contribute no cost.
func (a *Agent) ensurePricing(ctx context.Context) {
	if a.pricingLoaded {
		return
	}
	resp, err := a.client.ListAiChatModels(ctx)
	if err != nil {
		return
	}
	pricing := make(map[string]ModelPricing)
	responsesModels := make(map[string]bool)
	for _, m := range resp.Data {
		if m.SupportsResponses != nil && *m.SupportsResponses {
			responsesModels[m.ID] = true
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
	a.responsesModels = responsesModels
	a.pricingLoaded = true
}

// modelUsesResponses reports whether the active model should be reached over
// the native Responses API. Unknown models (or a failed models fetch) fall
// back to chat completions.
func (a *Agent) modelUsesResponses(ctx context.Context) bool {
	a.ensurePricing(ctx)
	return a.responsesModels[a.model]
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
		title := s.Name
		if title == "" {
			title = s.Preview
		}
		if title == "" {
			title = "(empty session)"
		}
		out = append(out, tui.SessionInfo{
			Id:       s.Id,
			Title:    title,
			Subtitle: fmt.Sprintf("%s · %d msgs · %s", s.Model, s.Messages, lib.RelativeTime(s.UpdatedAt)),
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
	a.stripImages = false
	a.interacted = true
}

func (a *Agent) Interacted() bool {
	return a.interacted
}

// ConversationHistory returns the current conversation as display items, omitting the system message.
func (a *Agent) ConversationHistory() []tui.HistoryItem {
	var items []tui.HistoryItem
	for _, msg := range a.messages {
		switch msg.Role {
		case "user":
			items = append(items, tui.HistoryItem{Kind: "user", Text: contentText(msg.Content)})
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
		fmt.Fprintf(&b, "\n\n--- Contents of @%s ---\n%s", ref, string(data))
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
	if !ok {
		return fmt.Sprintf("Unknown command: /%s. Type /help for available commands.", name), nil
	}
	return handler.Handler(ctx, a, args)
}
