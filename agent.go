package code

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/cmd/cli/lib"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// Agent orchestrates the agentic coding loop.
type Agent struct {
	client        *parallelworks.Client
	model         string
	allocation    string
	convId        string
	workspace     string
	messages      []parallelworks.ChatMessage
	tools         *ToolRegistry
	engine        *permissions.Engine
	usage         *UsageTracker
	sessionId     string
	iterations    int   // tool call iterations in current turn
	compactAt     int64 // auto-compaction token threshold (0 = default)
	maxTurnTokens int64 // per-turn token budget (0 = unlimited)

	disableTools bool // set to true if model doesn't support tool calling
	interacted   bool // a turn ran or a session was resumed this run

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

	pricingLoaded bool // set once per-model pricing has been resolved from the platform
}

// AgentConfig holds initialization parameters for a new Agent.
type AgentConfig struct {
	Client         *parallelworks.Client
	Model          string
	Allocation     string
	ConvId         string
	Workspace      string
	Mode           permissions.Mode
	AllowedTools   []string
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
		convId:           cfg.ConvId,
		workspace:        cfg.Workspace,
		engine:           permissions.NewEngine(cfg.Mode, permissions.NewAllowlist(cfg.AllowedTools)),
		usage:            &UsageTracker{},
		sessionId:        cfg.SessionId,
		compactAt:        cfg.CompactAt,
		maxTurnTokens:    cfg.MaxTurnTokens,
		disableTools:     cfg.DisableTools,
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

// isToolsUnsupportedError reports whether err is an HTTP 400 from the gateway,
// the signal that the provider rejected the tools payload (no function-calling
// support). Transient errors (429/5xx, network) are not treated as such.
func isToolsUnsupportedError(err error) bool {
	var apiErr *parallelworks.APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusBadRequest
	}
	return false
}

// turnEmitter delivers streaming output from the agentic loop. Any field may be nil.
type turnEmitter struct {
	onChunk     func(string)
	onToolStart func(name, args string)
	onToolEnd   func(name, result string, isError bool)
}

// runTurn appends the user prompt and executes the full agentic loop (tool calls
// and re-submissions) until the model stops, delivering streaming text and tool
// events through emit. Returns the final text response.
func (a *Agent) runTurn(ctx context.Context, userPrompt string, emit turnEmitter) (string, error) {
	a.iterations = 0
	a.ensurePricing(ctx)
	startIn, startOut, _ := a.usage.snapshot()
	turnStartTokens := startIn + startOut

	userMsg := parallelworks.ChatMessage{
		Role:    "user",
		Content: a.expandFileRefs(userPrompt),
	}
	a.messages = append(a.messages, userMsg)
	if a.sessionId != "" {
		_ = AppendMessage(a.sessionId, userMsg)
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
		result := collectStream(startStream(ctx, a.client, a.model, a.messages, toolDefs, a.convId, a.allocation), emit.onChunk)

		if result.Err != nil {
			// A 400 on the first call usually means the model/provider rejected the
			// tools payload (no function-calling support) — retry once without tools.
			// Gate on 400 specifically so a transient 429/5xx or network blip doesn't
			// permanently strip tools for the session. Skip on context cancellation
			// (user interrupt), and only disable tools if the no-tools retry succeeds.
			if a.iterations == 1 && !a.disableTools && len(toolDefs) > 0 && ctx.Err() == nil && isToolsUnsupportedError(result.Err) {
				if emit.onChunk != nil {
					emit.onChunk("*Tool calling failed for this model. Retrying in chat-only mode...*\n\n")
				}
				retry := collectStream(startStream(ctx, a.client, a.model, a.messages, nil, a.convId, a.allocation), emit.onChunk)
				if retry.Err == nil {
					a.disableTools = true
					result = retry
				}
			}
			if result.Err != nil {
				return "", fmt.Errorf("stream error: %w", result.Err)
			}
		}

		if result.ConvId != "" {
			a.convId = result.ConvId
		}
		a.usage.AddUsage(a.model, result.Usage)

		assistantMsg := parallelworks.ChatMessage{
			Role:    "assistant",
			Content: result.Content,
		}
		if len(result.ToolCalls) > 0 {
			assistantMsg.ToolCalls = result.ToolCalls
		}
		a.messages = append(a.messages, assistantMsg)
		if a.sessionId != "" {
			_ = AppendMessage(a.sessionId, assistantMsg)
		}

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
			resultText := toolResult
			if err != nil {
				resultText = fmt.Sprintf("Error: %s", err.Error())
			}

			if emit.onToolEnd != nil {
				emit.onToolEnd(toolName, resultText, isError)
			}

			toolMsg := parallelworks.ChatMessage{
				Role:       "tool",
				Content:    resultText,
				ToolCallID: tc.ID,
			}
			a.messages = append(a.messages, toolMsg)
			if a.sessionId != "" {
				_ = AppendMessage(a.sessionId, toolMsg)
			}
		}
	}
}

// compactAndSave auto-compacts the history when usage crosses the threshold and
// stamps the session's updated-at timestamp.
func (a *Agent) compactAndSave(ctx context.Context) {
	if ShouldCompact(a.usage, a.compactAt) {
		originalCount := len(a.messages)
		compacted, summary, err := CompactMessages(ctx, a.client, a.model, a.messages, a.allocation)
		if err == nil {
			a.messages = compacted
			PersistCompaction(a.sessionId, compacted, summary, originalCount)
		}
	}
	if a.sessionId != "" {
		_ = SaveSession(&Session{
			Id:        a.sessionId,
			UpdatedAt: time.Now(),
			Model:     a.model,
			Workspace: a.workspace,
			ConvId:    a.convId,
		})
	}
}

// RunTurn sends a user prompt and executes the full agentic loop, delivering
// streaming text and tool events through the agent's callbacks. Returns the
// final text response.
func (a *Agent) RunTurn(ctx context.Context, userPrompt string) (string, error) {
	a.interacted = true
	return a.runTurn(ctx, userPrompt, turnEmitter{
		onChunk:     a.onContent,
		onToolStart: a.onToolStart,
		onToolEnd:   a.onToolEnd,
	})
}

// Iterations returns how many streaming iterations the last turn took.
func (a *Agent) Iterations() int {
	return a.iterations
}

// ConvId returns the current conversation ID.
func (a *Agent) ConvId() string {
	return a.convId
}

// SessionId returns the current local session ID, which changes when a different
// session is resumed mid-run.
func (a *Agent) SessionId() string {
	return a.sessionId
}

// Model returns the current model.
func (a *Agent) Model() string {
	return a.model
}

// SetModel updates the model for subsequent turns.
func (a *Agent) SetModel(model string) {
	a.model = model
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

// CyclePermissionMode advances to the next permission mode and returns its name.
// The registry shares the same engine pointer, so no rebuild is needed.
func (a *Agent) CyclePermissionMode() string {
	a.engine.SetMode(a.engine.Mode().Cycle())
	return a.engine.Mode().String()
}

// SetPermissionMode parses a mode name, applies it, and persists it. Returns the
// canonical mode name and whether the name was valid. This is the persisting path
// (the --permission-mode flag is one-off and does not persist).
func (a *Agent) SetPermissionMode(name string) (mode string, ok bool) {
	m, valid := permissions.ParseMode(name)
	if !valid {
		return "", false
	}
	a.engine.SetMode(m)
	SaveLastPermissionMode(m.String())
	return m.String(), true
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

// ensurePricing resolves per-model pricing from the platform so EstimateCost can
// price usage. Org-provider models carry platform-configured rates; custom and
// session providers don't, so they stay absent and contribute no cost. Runs once
// per session (retrying on a later turn if the lookup fails), and is non-fatal —
// an unpriced session just shows no cost estimate.
func (a *Agent) ensurePricing(ctx context.Context) {
	if a.pricingLoaded {
		return
	}
	resp, err := a.client.ListAiChatModels(ctx)
	if err != nil {
		return
	}
	pricing := make(map[string]ModelPricing)
	for _, m := range resp.Data {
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
	a.pricingLoaded = true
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

// RunTurnStreaming runs a turn and sends real-time AgentStreamEvent values
// through the returned channel.
func (a *Agent) RunTurnStreaming(ctx context.Context, userPrompt string) <-chan any {
	a.interacted = true
	ch := make(chan any, 64)

	// Serialize turns: capture the prior turn's done signal and publish this one's.
	// A just-interrupted turn appends an interruption marker as it exits; waiting on
	// prevDone guarantees that marker lands before this turn's prompt. Without it a
	// fast resubmit could interleave them, and the model would resume the abandoned
	// task instead of answering the new prompt.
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
		// Confirm prompts ride the same channel as tool events so the TUI sees
		// them strictly in order. Sending them out-of-band (prog.Send) can race
		// ahead of a buffered tool_start, which then clobbers the confirm menu
		// and leaves this goroutine blocked on an answer that can never come.
		if a.confirmDangerous != nil {
			a.turnConfirm = turnConfirmFunc(ctx, ch, a.ApprovePathsFromCommand)
			defer func() { a.turnConfirm = nil }()
		}
		// Send abandons on context cancellation (e.g. the user pressed Esc and the
		// TUI stopped draining) so a full buffer never parks this goroutine forever.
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
		content, err := a.runTurn(ctx, userPrompt, emit)
		if err != nil {
			// A cancelled context means the user interrupted this turn. Record it in
			// the history so the next prompt starts fresh instead of the model
			// resuming the abandoned task.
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

// recordInterruption marks the conversation when the user aborts a turn, so the
// next prompt is treated as a fresh request rather than a continuation. It first
// closes any tool calls left without a result — an interrupt can land before the
// tool loop records them — so the history stays valid for the next request.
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

// appendMessage adds a message to the in-memory history and persists it to the
// session file when one is active.
func (a *Agent) appendMessage(msg parallelworks.ChatMessage) {
	a.messages = append(a.messages, msg)
	if a.sessionId != "" {
		_ = AppendMessage(a.sessionId, msg)
	}
}

// turnConfirmFunc builds a confirm callback that routes the request through the
// turn's event channel and honors cancellation on both the send and the reply,
// so a lost or abandoned prompt can never block the agent goroutine forever.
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

// ApprovePathsFromCommand extracts target directories from a bash command
// and adds them to the bash tool's approved paths for this session.
func (a *Agent) ApprovePathsFromCommand(command string) {
	for _, t := range a.tools.tools {
		if bash, ok := t.(*BashTool); ok {
			bash.recordApprovedPaths(command)
			return
		}
	}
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

// ResumeSession loads a saved session into the agent so the conversation
// continues with full context. The system prompt is rebuilt (it is not stored
// in the session file).
func (a *Agent) ResumeSession(id string) error {
	session, messages, err := LoadSession(id)
	if err != nil {
		return err
	}
	a.sessionId = session.Id
	a.convId = session.ConvId
	if session.Model != "" {
		a.model = session.Model
	}
	sys := parallelworks.ChatMessage{Role: "system", Content: BuildSystemPrompt(a.workspace, a.engine.Mode(), a.tools)}
	a.messages = append([]parallelworks.ChatMessage{sys}, messages...)
	a.usage = &UsageTracker{}
	a.interacted = true
	return nil
}

// Interacted reports whether this run had a turn or resumed a session, i.e. there
// is a conversation worth resuming.
func (a *Agent) Interacted() bool {
	return a.interacted
}

// ConversationHistory returns the current conversation as display items, used to
// re-render a resumed session into the transcript. The system message is omitted.
func (a *Agent) ConversationHistory() []tui.HistoryItem {
	var items []tui.HistoryItem
	for _, msg := range a.messages {
		switch msg.Role {
		case "user":
			items = append(items, tui.HistoryItem{Kind: "user", Text: contentString(msg.Content)})
		case "assistant":
			if text := contentString(msg.Content); strings.TrimSpace(text) != "" {
				items = append(items, tui.HistoryItem{Kind: "assistant", Text: text})
			}
			for _, tc := range msg.ToolCalls {
				items = append(items, tui.HistoryItem{Kind: "tool_call", ToolName: tc.Function.Name, ToolArgs: tc.Function.Arguments})
			}
		case "tool":
			items = append(items, tui.HistoryItem{Kind: "tool_result", Text: contentString(msg.Content)})
		}
	}
	return items
}

// SearchFiles returns workspace files matching query for the @ file picker. The
// full file list is walked once and cached, then filtered in memory so typing
// stays responsive in large repositories.
func (a *Agent) SearchFiles(query string) []string {
	a.fileListOnce.Do(func() {
		a.fileList = ListWorkspaceFiles(a.workspace)
	})
	return RankFiles(a.fileList, query, 12)
}

// RenameSession assigns a user-facing label to the current session.
func (a *Agent) RenameSession(name string) error {
	if a.sessionId == "" {
		return fmt.Errorf("no active session to rename")
	}
	session, _, err := LoadSession(a.sessionId)
	if err != nil {
		session = &Session{Id: a.sessionId, CreatedAt: time.Now(), Workspace: a.workspace}
	}
	session.Name = name
	session.Model = a.model
	session.ConvId = a.convId
	session.UpdatedAt = time.Now()
	return SaveSession(session)
}

// contentString extracts the text of a message whose Content is a plain string.
func contentString(c any) string {
	if s, ok := c.(string); ok {
		return s
	}
	return ""
}

// expandFileRefs appends the contents of any @path references in the prompt that
// point at readable workspace files, so the model receives the file content.
func (a *Agent) expandFileRefs(prompt string) string {
	var b strings.Builder
	b.WriteString(prompt)
	seen := map[string]bool{}
	for _, field := range strings.Fields(prompt) {
		if !strings.HasPrefix(field, "@") || len(field) == 1 {
			continue
		}
		ref := strings.TrimPrefix(field, "@")
		if seen[ref] {
			continue
		}
		seen[ref] = true
		full := filepath.Join(a.workspace, ref)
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
	return b.String()
}

// ResolveCustomCommand returns the resolved prompt for a user-defined slash
// command, with argument placeholders substituted, or ok=false if name is not a
// custom command.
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
