package code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/internal/paths"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/spf13/cobra"
)

const claudeModelPrefix = "claude-code/"
const claudePlanTool = "mcp__pw__ExitPlanMode"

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
	case "claude-code", "help", "cost", "usage", "context", "model", "effort", "permissions", "plan", "approve", "clear", "resume", "rename", "rc", "remote-control", "auth", "quit", "exit":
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
	case claudePlanTool:
		return "ExitPlanMode"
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
	ctx = withToolCall(ctx, request.ID)
	if err := ctx.Err(); err != nil {
		return claudecode.Decision{}, err
	}
	deny := func(message string) (claudecode.Decision, error) {
		return claudecode.Decision{Behavior: "deny", Message: message}, nil
	}
	if a.ToolsEffectivelyDisabled() {
		return deny("Tools are disabled in this session")
	}
	name := claudeToolName(request.Name)
	registry := a.currentTools()
	if registry.tool(name) == nil {
		return deny("This tool is not available in this session")
	}
	if request.Name == claudePlanTool {
		d := a.engine.Decide(name, request.Input)
		if !d.Allow {
			return deny(d.Reason)
		}
		return claudecode.Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
	}
	if request.Name == "AskUserQuestion" {
		var input struct {
			Questions []struct {
				Question    string                `json:"question"`
				Header      string                `json:"header"`
				MultiSelect bool                  `json:"multiSelect"`
				Options     []serverapi.AskOption `json:"options"`
			} `json:"questions"`
		}
		if err := json.Unmarshal(request.Input, &input); err != nil {
			return claudecode.Decision{}, err
		}
		if len(input.Questions) == 0 || a.askUser == nil {
			return deny("No question approval surface is available")
		}
		answers := map[string]string{}
		for _, q := range input.Questions {
			answer, err := a.askUser(ctx, q.Question, q.Header, q.MultiSelect, q.Options)
			if err != nil {
				return claudecode.Decision{}, err
			}
			if answer.Text == "" || answer.Chat {
				return deny("The user did not answer this question")
			}
			answers[q.Question] = answer.Text
		}
		var updated map[string]json.RawMessage
		if err := json.Unmarshal(request.Input, &updated); err != nil {
			return claudecode.Decision{}, err
		}
		encoded, err := json.Marshal(answers)
		if err != nil {
			return claudecode.Decision{}, err
		}
		updated["answers"] = encoded
		data, err := json.Marshal(updated)
		return claudecode.Decision{Behavior: "allow", UpdatedInput: data}, err
	}
	if name == request.Name && name != "Bash" {
		return deny("This tool is not supported in Claude subscription sessions")
	}
	var input struct {
		Path       string `json:"file_path"`
		SearchPath string `json:"path"`
		Command    string `json:"command"`
		Background bool   `json:"run_in_background"`
	}
	if err := json.Unmarshal(request.Input, &input); err != nil {
		return claudecode.Decision{}, err
	}
	if input.Background {
		return deny("Background commands are not supported in Claude subscription sessions")
	}
	d := a.engine.Decide(name, claudeToolInput(request.Name, request.Input))
	preview := string(claudeToolInput(request.Name, request.Input))
	if name == "Bash" {
		preview = input.Command
		verdict, reason := checkShellCommand(a.engine, input.Command, a.workspace, a.engine.RemoteTurn(), a.engine.RemoteCeiling(), false)
		if verdict == shellBlocked {
			return deny(reason)
		}
		if verdict != shellAllowed {
			d.NeedsConfirm = true
			d.Reason = reason
		}
	} else if d.Allow {
		path := input.Path
		if path == "" {
			path = input.SearchPath
		}
		if path == "" {
			path = a.workspace
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(a.workspace, path)
		}
		path = canonicalizeAncestor(path)
		access := *a.currentTools().access
		access.confirm = a.confirm
		var denied string
		var scopeErr error
		if name == "WriteFile" || name == "EditFile" {
			var escaped error
			if !pathWithin(canonicalizeAncestor(a.workspace), path) {
				escaped = errors.New("outside the workspace")
			}
			denied, scopeErr = access.authorizeFileWrite(ctx, name, claudeToolInput(request.Name, request.Input), a.workspace, path, escaped)
		} else if !pathWithin(canonicalizeAncestor(a.workspace), path) {
			denied, scopeErr = access.authorize(ctx, name, claudeToolInput(request.Name, request.Input), path, accessRead)
		}
		if scopeErr != nil {
			if ctx.Err() != nil {
				return claudecode.Decision{}, ctx.Err()
			}
			return a.claudeRejection(request, scopeErr), nil
		}
		if denied != "" {
			return deny(denied)
		}
	}
	if !d.Allow {
		return deny(d.Reason)
	}
	if err := ctx.Err(); err != nil {
		return claudecode.Decision{}, err
	}
	if d.NeedsConfirm {
		if registry.review.applies(d.Reason) {
			if err := registry.review.settle(ctx, name, claudeToolInput(request.Name, request.Input), d.Reason); err != nil {
				return a.claudeRejection(request, err), nil
			}
			return claudecode.Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
		}
		confirm := a.turnConfirm
		if confirm == nil {
			confirm = a.confirmDangerous
		}
		if confirm == nil {
			return deny("This action requires approval")
		}
		answer := confirm(ctx, name, preview, d.Reason)
		if rej := refusal(answer, preview, d.Reason); rej != nil {
			return a.claudeRejection(request, rej), nil
		}
	}
	return claudecode.Decision{Behavior: "allow", UpdatedInput: request.Input}, nil
}

func (a *Agent) claudeRejection(request claudecode.ToolRequest, err error) claudecode.Decision {
	rej, ok := errors.AsType[*rejection](err)
	if !ok {
		return claudecode.Decision{Behavior: "deny", Message: err.Error()}
	}
	r := a.currentTools()
	name, args := claudeToolName(request.Name), claudeToolInput(request.Name, request.Input)
	var result ToolResult
	if rej.review != nil {
		result = r.reviewDenied(name, request.ID, args, rej.review)
	} else {
		result = r.rejected(name, request.ID, args, rej)
	}
	return claudecode.Decision{Behavior: "deny", Message: result.Text, Warning: strings.Join(result.warnings, "\n"), Stop: result.stopsTurn}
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
	cfg := claudecode.Config{Binary: "claude", Workspace: a.workspace, Model: strings.TrimPrefix(a.Model(), claudeModelPrefix), Effort: a.Effort(), AddDirs: a.addDirs,
		SystemPrompt: a.fixedSystemPrompt, MaxTurns: a.maxTurns, Tools: []string{}}
	if a.fixedSystemPrompt == "" {
		cfg.Instructions = a.projectInstructions(ctx, a.workspace) + "\n\n" + a.claudeModeInstructions()
	}
	if a.ToolsEffectivelyDisabled() {
		return cfg
	}
	registry := a.currentTools()
	for _, native := range []string{"Read", "Write", "Edit", "Glob", "Grep", "Bash", "AskUserQuestion"} {
		if registry.tool(claudeToolName(native)) != nil {
			cfg.Tools = append(cfg.Tools, native)
		}
	}
	if tool := registry.tool("ExitPlanMode"); tool != nil {
		cfg.MCPTools = []claudecode.Tool{{Name: tool.Name(), Description: tool.Description(), Parameters: tool.Parameters(), Execute: func(ctx context.Context, args json.RawMessage) (string, error) {
			result, err := a.currentTools().Execute(ctx, parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "ExitPlanMode", Arguments: string(args)}})
			return result.Text, err
		}}}
	}
	return cfg
}

func (a *Agent) runClaudeTurn(ctx context.Context, prompt string, pastes []pasteRecord, emit turnEmitter, images []ImageAttachment) (string, error) {
	a.promptDropped = true
	a.iterations = 0
	a.reviewDenials.reset()
	if a.notebook != nil {
		return "", claudeUnsupported("notebooks")
	}
	if len(images) > 0 {
		return "", errors.New("image attachments are not supported in Claude subscription sessions yet")
	}
	if prompt == "" {
		return "", errors.New("Claude subscription sessions require a prompt")
	}
	if command, _, _ := strings.Cut(strings.TrimSpace(prompt), " "); strings.HasPrefix(command, "/") && plausibleSlashName(strings.TrimPrefix(command, "/")) {
		return "", claudeUnsupported("Claude CLI slash commands")
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	messages := a.snapshotMessages()
	mirrored := messages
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
	startTool := func(id, name, args string) {
		mu.Lock()
		defer mu.Unlock()
		toolNames[id] = claudeToolName(name)
		if !started[id] {
			started[id] = true
			emit.toolStart(claudeToolName(name), string(claudeToolInput(name, json.RawMessage(args))), id)
		}
	}
	var output strings.Builder
	partial := false
	kept := false
	a.namePlanFile(ctx, displayText(prompt, pastes))
	cfg := a.claudeConfig(ctx)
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
		mu.Unlock()
		if ok {
			return d, nil
		}
		d, err := a.claudePermission(ctx, request)
		if d.Warning != "" {
			emit.warning(d.Warning)
		}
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
	err = claudecode.Run(ctx, cfg, prompt, func(event claudecode.Event) error {
		if event.Type == "system" && event.Subtype == "init" {
			if event.SessionID != claudeID {
				return errors.New("Claude Code returned an unexpected session identity")
			}
			a.headerMu.Lock()
			a.sessionHeaderLocked().ClaudeSessionID = claudeID
			a.session.ClaudeHistoryDigest = digest
			transcriptMu.Lock()
			a.session.ClaudeTranscriptPath = transcript
			transcriptMu.Unlock()
			a.headerMu.Unlock()
			if err := a.saveHeader(); err != nil {
				return err
			}
			if !kept {
				kept = true
				a.promptDropped = false
				appendMessage(parallelworks.ChatMessage{Role: "user", Content: prompt})
				a.recordProjectInstructions()
				emit.promptRead()
			}
		}
		if event.ParentToolUseID != nil {
			return nil
		}
		switch event.Type {
		case "stream_event":
			if event.Event.Type == "content_block_delta" {
				switch event.Event.Delta.Type {
				case "text_delta":
					partial = true
					output.WriteString(event.Event.Delta.Text)
					emit.chunk(event.Event.Delta.Text)
				case "thinking_delta":
					emit.reasoning(event.Event.Delta.Thinking)
				}
			}
		case "assistant":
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
				mu.Unlock()
				emit.toolEnd(name, "", result, block.IsError)
				message := parallelworks.ChatMessage{Role: "tool", Content: claudeResultContent(block.Content), ToolCallID: new(block.ToolUseID)}
				if block.IsError {
					setMessageProperty(&message, "claude_tool_error", true)
				}
				appendMessage(message)
			}
		case "result":
			input := event.Usage.Input + event.Usage.CacheRead + event.Usage.CacheCreate
			if input+event.Usage.Output > 0 {
				a.usageRecorder(ctx, "conversation").record(a.Model(), StreamResult{Usage: &parallelworks.Usage{PromptTokens: input, CompletionTokens: event.Usage.Output, TotalTokens: input + event.Usage.Output}}, nil, nil)
			}
			if output.Len() == 0 && event.Result != "" && !event.IsError {
				output.WriteString(event.Result)
				emit.chunk(event.Result)
				appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: event.Result})
			}
		}
		return nil
	})
	if kept {
		digest = claudeHistoryDigest(mirrored)
		a.headerMu.Lock()
		if err != nil {
			// An interrupted process may have written native messages PW never received.
			a.session.ClaudeSessionID = ""
			a.session.ClaudeTranscriptPath = ""
		}
		a.session.ClaudeHistoryDigest = digest
		a.headerMu.Unlock()
		err = errors.Join(err, a.saveHeader())
	}
	return output.String(), err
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
