package code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/internal/paths"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/spf13/cobra"
)

const claudeModelPrefix = "claude-code/"
const claudePlanTool = claudecode.ToolPrefix + "ExitPlanMode"
const claudeToolInstructions = "PW tools are exposed with the " + claudecode.ToolPrefix + " prefix. When PW instructions refer to a tool by its short name, call the corresponding " + claudecode.ToolPrefix + " tool using its advertised input schema."

func isClaudeModel(model string) bool { return strings.HasPrefix(model, claudeModelPrefix) }

func checkSessionBackend(requested, model string) error {
	actual := "native"
	if isClaudeModel(model) {
		actual = "claude-code"
	}
	if requested != "" && requested != actual {
		return fmt.Errorf("this session uses the %s backend, but --backend=%s was requested", actual, requested)
	}
	return nil
}

func backendModel(backend, model string, resume bool) (string, error) {
	switch backend {
	case "", "native":
		if backend == "native" && isClaudeModel(model) {
			return "", errors.New("a Claude model requires the claude-code backend")
		}
		return model, nil
	case "claude-code":
		if runtime.GOOS == "windows" {
			return "", claudeUnsupported("Windows")
		}
		if model == "" {
			if resume {
				return "", nil
			}
			return claudeModelPrefix + "default", nil
		}
		if isClaudeModel(model) {
			if strings.TrimPrefix(model, claudeModelPrefix) == "" {
				return "", errors.New("a Claude model or 'default' is required")
			}
			return model, nil
		}
		if strings.Contains(model, "/") {
			return "", errors.New("use a Claude model name such as sonnet with --backend claude-code")
		}
		return claudeModelPrefix + model, nil
	default:
		return "", fmt.Errorf("unknown backend %q; expected native or claude-code", backend)
	}
}

func claudeUnsupported(feature string) error {
	return invalid(problems.CommandUnavailable, "%s is not supported in Claude subscription sessions yet", feature)
}

func claudeCommandSupported(name string) bool {
	switch name {
	case "claude-code", "help", "status", "recap", "diff", "version", "settings", "agents", "hooks", "mcp", "tasks", "skills", "cost", "usage", "context", "model", "effort", "permissions", "plan", "approve", "clear", "compact", "goal", "resume", "rename", "rc", "remote-control", "auth", "quit", "exit":
		return true
	}
	return false
}

func (e turnEmitter) chunk(s string) {
	if e.onChunk != nil {
		e.onChunk(s)
	}
}
func (e turnEmitter) reasoning(s string) {
	if e.onReasoning != nil {
		e.onReasoning(s)
	}
}
func (e turnEmitter) toolStart(name, args, id string) {
	if e.onToolStart != nil {
		e.onToolStart(name, args, id)
	}
}
func (e turnEmitter) toolEnd(name, args, result string, failed bool) {
	if e.onToolEnd != nil {
		e.onToolEnd(name, args, result, failed)
	}
}

func newClaudeHookCommand() *cobra.Command {
	return &cobra.Command{Use: "claude-hook", Hidden: true, Args: cobra.NoArgs, Annotations: map[string]string{"skipUpdateCheck": "true"}, Run: func(cmd *cobra.Command, _ []string) {
		if err := claudecode.ForwardHook(cmd.Context(), os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}}
}

func claudeToolName(name string) string {
	if native, bridged := strings.CutPrefix(name, claudecode.ToolPrefix); bridged {
		return native
	}
	switch name {
	case "Read":
		return "ReadFile"
	case "Write":
		return "WriteFile"
	case "Edit":
		return "EditFile"
	case "Glob":
		return "GlobSearch"
	case "Grep":
		return "GrepSearch"
	}
	return name
}

func claudeToolInput(name string, input json.RawMessage) json.RawMessage {
	if name != "Read" && name != "Write" && name != "Edit" {
		return input
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(input, &args) != nil {
		return input
	}
	if path, ok := args["file_path"]; ok {
		args["path"] = path
		delete(args, "file_path")
	}
	data, err := json.Marshal(args)
	if err != nil {
		return input
	}
	return data
}

func (a *Agent) claudePermission(ctx context.Context, request claudecode.ToolRequest) (claudecode.Decision, error) {
	if err := ctx.Err(); err != nil {
		return claudecode.Decision{}, err
	}
	if a.ToolsEffectivelyDisabled() {
		return claudecode.Decision{Behavior: "deny", Message: "Tools are disabled in this session"}, nil
	}
	name, bridged := strings.CutPrefix(request.Name, claudecode.ToolPrefix)
	if !bridged || a.currentTools().tool(name) == nil {
		return claudecode.Decision{Behavior: "deny", Message: "This tool is not available in this session"}, nil
	}
	// PW's registry performs policy and hooks when the bound MCP call executes.
	return claudecode.Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
}

func (a *Agent) claudeModeInstructions() string {
	text := modeNoticeText(a.engine.Mode())
	if a.engine.Mode() == permissions.ModePlan {
		planTool := ""
		if a.currentTools().tool("ExitPlanMode") != nil {
			planTool = claudePlanTool
		}
		text += "\n\n" + planInstructions(a.planPathForPrompt(), planTool)
	}
	return text
}

func (a *Agent) claudeConfig(ctx context.Context) claudecode.Config {
	return a.claudeConfigWithTools(ctx, nil)
}

func (a *Agent) claudeConfigWithTools(ctx context.Context, observed func(claudecode.ToolRequest, toolCallOutcome)) claudecode.Config {
	cfg := claudecode.Config{Binary: "claude", Workspace: a.workspace, Model: strings.TrimPrefix(a.Model(), claudeModelPrefix), Effort: a.Effort(), AddDirs: a.addDirs,
		SystemPrompt: a.fixedSystemPrompt, MaxTurns: a.maxTurns, Tools: []string{}}
	if a.fixedSystemPrompt == "" {
		cfg.Instructions = a.projectInstructions(ctx, a.workspace) + "\n\n" + a.claudeModeInstructions()
	}
	if a.ToolsEffectivelyDisabled() {
		return cfg
	}
	registry := a.currentTools()
	tools := registry.snapshot()
	if len(tools) > 0 {
		if cfg.Instructions != "" {
			cfg.Instructions += "\n\n"
		}
		cfg.Instructions += claudeToolInstructions
	}
	slices.SortFunc(tools, func(a, b ToolImpl) int { return strings.Compare(a.Name(), b.Name()) })
	var sequential sync.Mutex
	for _, tool := range tools {
		name := tool.Name()
		cfg.MCPTools = append(cfg.MCPTools, claudecode.Tool{Name: name, Description: tool.Description(), Parameters: tool.Parameters(), Execute: func(ctx context.Context, request claudecode.ToolRequest) (claudecode.ToolResult, error) {
			if name != "Task" {
				sequential.Lock()
				defer sequential.Unlock()
			}
			call := parallelworks.ToolCall{ID: new(request.ID), Function: parallelworks.FunctionCall{Name: name, Arguments: string(request.Input)}}
			outcome := a.executeToolCall(withSendNowSlot(ctx, a), call)
			if observed != nil {
				observed(request, outcome)
			}
			result := claudecode.ToolResult{Text: outcome.text, IsError: outcome.isError, EndTurn: outcome.endTurn || outcome.stopsTurn, EndReason: outcome.endReason}
			for _, image := range outcome.images {
				result.Images = append(result.Images, claudecode.ToolImage{Data: image.Data, MIME: image.Mime})
			}
			return result, nil
		}})
	}
	return cfg
}

func (a *Agent) runClaudeTurn(ctx context.Context, prompt string, pastes []pasteRecord, emit turnEmitter, images []ImageAttachment) (string, error) {
	if err := requireClaudeCode(ctx, a.currentClient()); err != nil {
		return "", err
	}
	defer a.engine.ResetSkillAllowedTools()
	a.promptDropped = prompt != "" || len(images) > 0
	a.iterations = 0
	a.reviewDenials.reset()
	a.wake()
	if a.parentRoot != nil {
		if note, started := a.connectOwnMCP(ctx); started && note != "" {
			emit.notice(note)
		}
	}
	a.waitMCPReady(ctx)
	if a.parentRoot != nil {
		a.rebuildTools()
	}
	if a.notebook != nil {
		return "", claudeUnsupported("notebooks")
	}
	if claudeSlashCommand(prompt) {
		return "", claudeUnsupported("Claude CLI slash commands")
	}
	for _, n := range a.drainHookNotices() {
		emit.notice("*" + n + "*\n")
	}
	continuation := prompt == "" && len(images) == 0
	delivered := a.deliverPendingSubagentResults() + a.deliverPendingUserNotes(emit)
	if a.unsentShellRecord.Swap(false) {
		delivered++
	}
	if continuation && delivered == 0 {
		return "", errors.New("there is no pending work to continue")
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	messages := a.snapshotMessages()
	mirrored := messages
	userMessage := parallelworks.ChatMessage{Role: "user", Content: prompt}
	if continuation {
		if len(messages) == 0 {
			return "", errors.New("there is no pending conversation context to continue")
		}
		last := messages[len(messages)-1]
		var text bool
		prompt, text = last.Content.(string)
		if last.Role != "user" || !text || prompt == "" {
			return "", errors.New("pending Claude continuation requires a text message")
		}
		if claudeSlashCommand(prompt) {
			return "", claudeUnsupported("Claude CLI slash commands")
		}
		// The pending message is already persisted; send it as input without importing or recording it twice.
		messages = messages[:len(messages)-1]
		userMessage = last
	} else {
		if a.depth == 0 {
			a.checkpoints.startTurn(emit, displayText(prompt, pastes), len(messages), a.skillRuntime.ActiveRecords(), a.retained.nextOrder())
			defer a.checkpoints.end()
		}
		expanded, referenced := a.resolveTurnFileRefs(prompt, displayText(prompt, pastes), SessionSkillActivation{}, false)
		images = append(images, referenced...)
		userMessage.Content = multimodalContent(expanded, images)
		if a.parentRoot == nil {
			markMessageId(&userMessage)
		}
		markPasteRecords(&userMessage, pastes)
	}
	input, err := claudeHistoryContent(userMessage.Content)
	if err != nil {
		return "", err
	}
	appendMessage := func(message parallelworks.ChatMessage) {
		mirrored = append(mirrored, message)
		a.appendMessage(message)
	}
	digest := claudeHistoryDigest(messages)
	a.headerMu.Lock()
	resume := a.session != nil && a.session.ClaudeSessionID != ""
	if resume && a.session.ClaudeHistoryDigest != "" && a.session.ClaudeHistoryDigest != digest {
		resume = false
	}
	claudeID := ""
	if resume {
		claudeID = a.session.ClaudeSessionID
	} else {
		claudeID = uuid.NewString()
	}
	a.headerMu.Unlock()
	var mu sync.Mutex
	started := map[string]bool{}
	toolNames := map[string]string{}
	decisions := map[string]claudecode.Decision{}
	outcomes := map[string]toolCallOutcome{}
	var stop *toolCallOutcome
	// Subagent events render a Task call at a root with a surface, as in dispatchToolCalls.
	taskToolEmit := a.parentRoot != nil || !a.hasSubagentEventSurface()
	emitsTool := func(name string) bool { return taskToolEmit || name != "Task" }
	startTool := func(id, name, args string) {
		mu.Lock()
		defer mu.Unlock()
		toolNames[id] = claudeToolName(name)
		if !started[id] {
			started[id] = true
			if emitsTool(toolNames[id]) {
				emit.toolStart(toolNames[id], string(claudeToolInput(name, json.RawMessage(args))), id)
			}
		}
	}
	var output strings.Builder
	var pendingText strings.Builder
	partial := false
	kept := false
	initialized := false
	acceptPrompt := func() {
		if kept {
			return
		}
		kept = true
		a.promptDropped = false
		if !continuation {
			appendMessage(userMessage)
			a.noteUserWords(userMessage)
			emit.promptRead()
		}
		a.recordProjectInstructions()
	}
	if !continuation {
		a.namePlanFile(ctx, displayText(prompt, pastes))
	}
	cfg := a.claudeConfigWithTools(ctx, func(request claudecode.ToolRequest, outcome toolCallOutcome) {
		mu.Lock()
		outcomes[request.ID] = outcome
		if outcome.stopsTurn && stop == nil {
			stop = &outcome
		}
		mu.Unlock()
	})
	accountCfg, accountErr := claudecode.AccountConfig(a.ClaudeAccount(), false)
	if accountErr != nil {
		return "", accountErr
	}
	cfg.Env = accountCfg.Env
	a.headerMu.Lock()
	transcript := a.sessionHeaderLocked().ClaudeTranscriptPath
	a.headerMu.Unlock()
	if !resume {
		transcript = ""
	}
	if resume && transcript == "" {
		var transcriptErr error
		transcript, transcriptErr = claudecode.FindTranscript(accountCfg, claudeID)
		if transcriptErr != nil {
			return "", transcriptErr
		}
	}
	if !resume {
		history, err := claudeHistory(messages)
		if err != nil {
			return "", err
		}
		if len(history) > 0 {
			transcript, err = paths.CachePath("code-claude", a.SessionId(), claudeID+".jsonl")
			if err != nil {
				return "", err
			}
			cfg.SessionID = claudeID
			if err := claudecode.WriteHistory(transcript, cfg, history); err != nil {
				return "", err
			}
			resume = true
		}
	}
	cfg.TranscriptPath = transcript
	var transcriptMu sync.Mutex
	cfg.SessionStarted = func(_ string, path string) {
		transcriptMu.Lock()
		defer transcriptMu.Unlock()
		transcript = claudecode.TranscriptPath(cfg, path)
	}
	cfg.SessionID, cfg.Resume = claudeID, resume
	cfg.HookCommand = "'" + strings.ReplaceAll(executable, "'", "'\\''") + "' code claude-hook"
	cfg.Authorize = func(ctx context.Context, request claudecode.ToolRequest) (claudecode.Decision, error) {
		startTool(request.ID, request.Name, string(request.Input))
		key := request.ID + "\x00" + request.Name + "\x00" + string(request.Input)
		mu.Lock()
		d, ok := decisions[key]
		stopped := stop
		mu.Unlock()
		if ok {
			return d, nil
		}
		// Claude Code still runs the rest of a batch after a stop; the native loop skips those calls.
		if stopped != nil {
			return claudecode.Decision{Behavior: "deny", Message: stopped.text, Stop: true}, nil
		}
		d, err := a.claudePermission(ctx, request)
		if a.drainModeNotice() != "" {
			d.Context = a.claudeModeInstructions()
		}
		if err == nil && request.ID != "" {
			mu.Lock()
			decisions[key] = d
			mu.Unlock()
		}
		return d, err
	}
	err = claudecode.Run(ctx, cfg, input, func(event claudecode.Event) error {
		if emit.onProgress != nil {
			emit.onProgress()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if event.Type == "system" && event.Subtype == "init" {
			if event.SessionID != claudeID {
				return errors.New("Claude Code returned an unexpected session identity")
			}
			initialized = true
			a.headerMu.Lock()
			a.sessionHeaderLocked().ClaudeSessionID = claudeID
			// Never matches until the turn settles, so a crash cannot resume a transcript holding input PW did not keep.
			a.session.ClaudeHistoryDigest = "pending:" + digest
			transcriptMu.Lock()
			a.session.ClaudeTranscriptPath = transcript
			transcriptMu.Unlock()
			a.headerMu.Unlock()
			if err := a.saveClaudeHeader(); err != nil {
				return err
			}
		}
		if event.ParentToolUseID != nil {
			return nil
		}
		if event.APIFailure() {
			return nil
		}
		switch event.Type {
		case "stream_event":
			if event.Event.Type == "content_block_delta" {
				acceptPrompt()
				switch event.Event.Delta.Type {
				case "text_delta":
					partial = true
					output.WriteString(event.Event.Delta.Text)
					pendingText.WriteString(event.Event.Delta.Text)
					emit.chunk(event.Event.Delta.Text)
				case "thinking_delta":
					emit.reasoning(event.Event.Delta.Thinking)
				}
			}
		case "assistant":
			acceptPrompt()
			a.iterations++
			var text strings.Builder
			var calls []parallelworks.ToolCall
			for _, block := range event.Message.Content {
				switch block.Type {
				case "text":
					text.WriteString(block.Text)
				case "tool_use":
					startTool(block.ID, block.Name, string(block.Input))
					calls = append(calls, parallelworks.ToolCall{ID: new(block.ID), Type: new("function"), Function: parallelworks.FunctionCall{Name: claudeToolName(block.Name), Arguments: string(claudeToolInput(block.Name, block.Input))}})
				}
			}
			if !partial && text.Len() > 0 {
				output.WriteString(text.String())
				emit.chunk(text.String())
			}
			partial = false
			pendingText.Reset()
			if text.Len() > 0 || len(calls) > 0 {
				appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: text.String(), ToolCalls: calls})
			}
		case "user":
			for _, block := range event.Message.Content {
				if block.Type != "tool_result" {
					continue
				}
				result := claudeResultText(block.Content)
				mu.Lock()
				name := toolNames[block.ToolUseID]
				outcome, observed := outcomes[block.ToolUseID]
				mu.Unlock()
				if observed {
					for _, notice := range outcome.hookNotices {
						emit.notice("\n*" + notice + "*\n")
					}
					for _, warning := range outcome.warnings {
						emit.warning(warning)
					}
				}
				if emitsTool(name) {
					emit.toolEnd(name, "", result, block.IsError)
				}
				message := parallelworks.ChatMessage{Role: "tool", Content: claudeResultContent(block.Content), ToolCallID: new(block.ToolUseID)}
				if activation := outcome.skillActivation; activation != nil {
					markSkillActivationMessage(&message, activation.Marker)
					markSkillActivationName(&message, activation.Name)
				}
				if block.IsError {
					setMessageProperty(&message, "claude_tool_error", true)
				}
				appendMessage(message)
				if observed && outcome.endTurn && outcome.endReason != "" {
					emit.notice(outcome.endReason)
				}
			}
			for _, n := range a.drainHookNotices() {
				emit.notice("\n*" + n + "*\n")
			}
		case "result":
			if !event.IsError {
				acceptPrompt()
			}
			if usage := claudeUsage(event); usage != nil {
				a.usageRecorder(ctx, "conversation").record(a.Model(), StreamResult{Usage: usage}, nil, nil)
			}
			if output.Len() == 0 && event.Result != "" && !event.IsError {
				output.WriteString(event.Result)
				emit.chunk(event.Result)
				appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: event.Result})
			}
		}
		return nil
	})
	if err != nil && pendingText.Len() > 0 {
		text := pendingText.String()
		if ctx.Err() == nil {
			text = interruptedAssistantContent(StreamResult{Content: text})
		}
		appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: text})
	}
	if kept || initialized || resume && err != nil {
		digest = claudeHistoryDigest(mirrored)
		a.headerMu.Lock()
		session := a.sessionHeaderLocked()
		if err != nil {
			// An interrupted process may have written native messages PW never received.
			session.ClaudeSessionID = ""
			session.ClaudeTranscriptPath = ""
		}
		session.ClaudeHistoryDigest = digest
		a.headerMu.Unlock()
		err = errors.Join(err, a.saveClaudeHeader())
	}
	return output.String(), err
}

// saveClaudeHeader persists the native session identity only for a saved session; a reviewer or hook verifier has none.
func (a *Agent) saveClaudeHeader() error {
	if a.sessionId == "" {
		return nil
	}
	return a.saveHeader()
}

func claudeSlashCommand(prompt string) bool {
	command, _, _ := strings.Cut(strings.TrimSpace(prompt), " ")
	return strings.HasPrefix(command, "/") && plausibleSlashName(strings.TrimPrefix(command, "/"))
}

func claudeUsage(event claudecode.Event) *parallelworks.Usage {
	input := event.Usage.Input + event.Usage.CacheRead + event.Usage.CacheCreate
	if input+event.Usage.Output == 0 {
		return nil
	}
	return &parallelworks.Usage{PromptTokens: input, CompletionTokens: event.Usage.Output, TotalTokens: input + event.Usage.Output}
}

func claudeResultText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var blocks []claudecode.Block
	if json.Unmarshal(content, &blocks) == nil {
		var out strings.Builder
		for _, b := range blocks {
			out.WriteString(b.Text)
		}
		return out.String()
	}
	return string(content)
}
