package code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/build"
	"github.com/parallelworks/core/cmd/cli/cmd/ai/chats"
	"github.com/parallelworks/core/cmd/cli/cmd/code/mcp"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/cmd/cli/lib"
	"github.com/parallelworks/core/cmd/cli/lib/templates"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/parallelworks/core/internal/banner"
	parallelworks "github.com/parallelworks/sdk/go/v7" //nolint:revive // needed for ChatMessage type
	"github.com/spf13/cobra"
)

var (
	flagModel          string
	flagAllocation     string
	flagPrompt         string
	flagWorkspace      string
	flagPermissionMode string
	flagAllowedTools   []string
	flagAddDirs        []string
	flagOutputFormat   string
	flagResume         string // local session resume
	flagNoTools        bool
)

// Cmd is the top-level `pw code` command.
var Cmd = &cobra.Command{
	Use:   "code [model]",
	Short: "AI coding agent",
	Long: templates.LongDesc(`
		Start an AI coding agent that can read, write, and edit files in your
		workspace. The agent uses tool-calling to execute tasks autonomously.

		If no model is specified, you'll be prompted to choose one.
		Run 'pw ai models ls' to list the model IDs available to you.
	`),
	Example: templates.Examples(`
		# Pick a model interactively
		pw code

		# Start with a specific model (see 'pw ai models ls')
		pw code alice:openai/gpt-5.2

		# One-shot prompt
		pw code -p "find all TODO comments" alice:openai/gpt-5.2

		# JSON output for automation
		pw code -p "list Go files" -o json alice:openai/gpt-5.2

		# Resume a local session
		pw code -r latest alice:openai/gpt-5.2

		# Read-only mode
		pw code --permission-mode read-only alice:openai/gpt-5.2

		# Use an org provider with a budget allocation
		pw code --allocation my-allocation org:openai/gpt-5.2
	`),
	Args: cobra.MaximumNArgs(2),
	RunE: run,
}

func init() {
	Cmd.AddCommand(mcp.Cmd)
	Cmd.Flags().StringVarP(&flagModel, "model", "m", "", "Model ID, e.g. alice:openai/gpt-5.2 or org:openai/gpt-5.2 (run 'pw ai models ls' to list)")
	Cmd.Flags().StringVar(&flagAllocation, "allocation", "", "Budget allocation name (required for org provider models)")
	Cmd.Flags().StringVarP(&flagPrompt, "prompt", "p", "", "One-shot prompt (non-interactive)")
	Cmd.Flags().StringVarP(&flagWorkspace, "workspace", "w", "", "Workspace root directory (default: current directory)")
	Cmd.Flags().StringVar(&flagPermissionMode, "permission-mode", "", "Permission mode: read-only, accept-edits, bypass-permissions, plan")
	Cmd.Flags().StringSliceVar(&flagAllowedTools, "allowedTools", nil, "Tools pre-approved without prompting, e.g. ReadFile, 'Bash(git status:*)', or 'ReadFile(/data/**)' to allow reads outside the workspace")
	Cmd.Flags().StringSliceVar(&flagAddDirs, "add-dir", nil, "Directories outside the workspace the agent may read without prompting (repeatable)")
	Cmd.Flags().StringVarP(&flagOutputFormat, "output", "o", "text", "Output format: text, json")
	Cmd.Flags().StringVarP(&flagResume, "resume", "r", "", "Resume a local session: pass a session ID or 'latest', or use --resume alone to pick from a list")
	// Allow `--resume` with no value to open the interactive session picker.
	Cmd.Flags().Lookup("resume").NoOptDefVal = resumePickSentinel
	Cmd.Flags().BoolVar(&flagNoTools, "no-tools", false, "Disable tool calling (chat-only mode)")
}

// resumePickSentinel is the value of --resume when given without an argument.
const resumePickSentinel = "\x00pick"

// sessionIdPattern matches the NewSessionId format; suffix width is a range so older IDs still parse.
var sessionIdPattern = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-fA-F]{4,8}$`)

// isSessionRef reports whether s looks like a session reference (a session id or
// "latest") rather than a model id.
func isSessionRef(s string) bool {
	return s == "latest" || sessionIdPattern.MatchString(s)
}

func resolveWorkspace(flag string) (string, error) {
	ws := flag
	if ws == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("failed to get current directory: %w", err)
		}
		ws = cwd
	}
	if abs, err := filepath.Abs(ws); err == nil {
		ws = abs
	}
	info, err := os.Stat(ws)
	if err != nil {
		return "", fmt.Errorf("workspace %q is not accessible: %w", ws, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workspace %q is not a directory", ws)
	}
	// Canonicalize symlinks so the sandbox boundary check (which canonicalizes
	// requested paths) compares against a fully-resolved workspace root.
	if real, err := filepath.EvalSymlinks(ws); err == nil {
		ws = real
	}
	return ws, nil
}

func run(cmd *cobra.Command, args []string) error {
	// `--resume` with NoOptDefVal causes a space-separated id to land as a positional; reclaim it before treating remaining args as the model.
	if flagResume == resumePickSentinel && len(args) > 0 && isSessionRef(args[0]) {
		flagResume = args[0]
		args = args[1:]
	}

	// At most one positional remains after the resume reclaim — the model id.
	if len(args) > 1 {
		return fmt.Errorf("too many arguments: expected at most a model id, got %d", len(args))
	}

	// Resolve model from positional arg or flag.
	if len(args) > 0 {
		flagModel = args[0]
	}

	// Resolve and validate the workspace (defaults to the current directory).
	ws, err := resolveWorkspace(flagWorkspace)
	if err != nil {
		return err
	}

	// Load config files.
	settings := LoadSettings(ws)

	// Apply config defaults for unset flags.
	if flagModel == "" && settings.Model != "" {
		flagModel = settings.Model
	}
	if flagAllocation == "" && settings.Allocation != "" {
		flagAllocation = settings.Allocation
	}
	if flagPermissionMode == "" {
		if settings.PermissionMode != "" {
			flagPermissionMode = settings.PermissionMode
		} else {
			flagPermissionMode = "accept-edits"
		}
	}

	if flagModel != "" && !strings.Contains(flagModel, "/") {
		return fmt.Errorf("invalid model format %q. Expected 'owner:provider/model-name'", flagModel)
	}

	mode, ok := permissions.ParseMode(flagPermissionMode)
	if !ok {
		return fmt.Errorf("invalid permission mode %q. Must be: read-only, accept-edits, bypass-permissions, plan", flagPermissionMode)
	}

	if flagOutputFormat != "text" && flagOutputFormat != "json" {
		return fmt.Errorf("invalid output format %q. Must be: text, json", flagOutputFormat)
	}

	allowedTools := append(append([]string{}, settings.AllowedTools...), flagAllowedTools...)

	// Get authenticated SDK client.
	sdkClient, err := lib.GetSDKClient()
	if err != nil {
		return err
	}

	// --resume with no argument opens the interactive session picker.
	resumePicker := flagResume == resumePickSentinel

	// Handle local session resume by ID or 'latest' (the picker is in the TUI).
	var resumeSessionId string
	var resumeMessages []ChatMessageAlias
	var resumeSession *Session
	if flagResume != "" && !resumePicker {
		sessionId := flagResume
		if sessionId == "latest" {
			sessionId = LatestSessionId()
			if sessionId == "" {
				return errors.New("no saved sessions found")
			}
		}
		session, msgs, err := LoadSession(sessionId)
		if err != nil {
			return err
		}
		resumeSessionId = session.Id
		resumeSession = session
		resumeMessages = msgs
		if flagModel == "" {
			flagModel = session.Model
		}
		fmt.Printf("Resuming session %s (%d messages)\n", resumeSessionId, len(resumeMessages))
	}

	sessionId := resumeSessionId
	if sessionId == "" {
		sessionId = NewSessionId()
	}

	// One-shot mode with prompt flag.
	if flagPrompt != "" {
		// One-shot mode has no TUI key handling, so Ctrl+C should cancel the
		// in-flight request directly.
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if flagModel == "" {
			return errors.New("model is required for one-shot mode. Specify as positional arg or --model flag.")
		}
		if chats.IsOrgModel(flagModel) && flagAllocation == "" {
			return fmt.Errorf("an allocation is required for org provider models. Use --allocation to specify one. Run '%s code' without --prompt to browse available allocations interactively.", lib.ProgramName())
		}
		return runOneShot(ctx, sdkClient, ws, mode, allowedTools, settings.CompactAt, settings.MaxTurnTokens, sessionId, resumeSession, resumeMessages, settings.MCPServers)
	}

	// Interactive TUI mode.
	// The TUI handles Ctrl+C as a key while it owns the terminal. The outer
	// context only listens for termination signals so Ctrl+C in a released
	// terminal prompt can cancel that prompt without tearing down the session.
	ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM)
	defer stop()
	return runInteractive(ctx, sdkClient, ws, mode, allowedTools, settings.CompactAt, settings.MaxTurnTokens, sessionId, resumeSession, resumeMessages, resumePicker, settings.MCPServers)
}

// ChatMessageAlias is re-exported for session loading.
type ChatMessageAlias = parallelworks.ChatMessage

// slashCommandInfos returns the built-in slash commands as TUI palette entries,
// sorted by name.
func slashCommandInfos(custom map[string]CustomCommand) []tui.SlashCommandInfo {
	cmds := SlashCommands()
	names := make([]string, 0, len(cmds))
	for name := range cmds {
		names = append(names, name)
	}
	sort.Strings(names)
	infos := make([]tui.SlashCommandInfo, 0, len(names)+len(custom))
	for _, name := range names {
		c := cmds[name]
		infos = append(infos, tui.SlashCommandInfo{
			Name:        c.Name,
			Usage:       c.Usage,
			Description: c.Description,
		})
	}

	customNames := make([]string, 0, len(custom))
	for name := range custom {
		customNames = append(customNames, name)
	}
	sort.Strings(customNames)
	for _, name := range customNames {
		c := custom[name]
		usage := "/" + name
		if c.ArgumentHint != "" {
			usage += " " + c.ArgumentHint
		}
		infos = append(infos, tui.SlashCommandInfo{Name: name, Usage: usage, Description: c.Description})
	}
	return infos
}

func runOneShot(ctx context.Context, sdkClient *parallelworks.Client, ws string, mode permissions.Mode, allowedTools []string, compactAt, maxTurnTokens int64, sessionId string, resumeSession *Session, resumeMessages []ChatMessageAlias, mcpServers map[string]settings.MCPServerConfig) error {
	agent := NewAgent(AgentConfig{
		Client:        sdkClient,
		Model:         flagModel,
		Allocation:    flagAllocation,
		Workspace:     ws,
		Mode:          mode,
		AllowedTools:  allowedTools,
		AddDirs:       flagAddDirs,
		SessionId:     sessionId,
		CompactAt:     compactAt,
		MaxTurnTokens: maxTurnTokens,
		DisableTools:  flagNoTools,
		MCPServers:    mcpServers,
		MCPConfigPath: MCPConfigPath(ws),
		OnContent: func(chunk string) {
			if flagOutputFormat == "text" {
				fmt.Print(chunk)
			}
		},
		OnToolStart: func(name, args string) {
			if flagOutputFormat == "text" {
				fmt.Printf("\n⚡ %s\n", name)
			}
		},
		OnToolEnd: func(name, result string, isError bool) {
			if flagOutputFormat == "text" {
				display := result
				if len(display) > 500 {
					display = display[:500] + "..."
				}
				if isError {
					fmt.Printf("  ✗ %s\n", display)
				} else {
					fmt.Printf("  ✓ %s\n", display)
				}
			}
		},
	})
	defer agent.Close()

	// Restore before prepending the system prompt: SetMessages replaces the whole history and the prompt is not persisted.
	if len(resumeMessages) > 0 {
		agent.SetMessages(resumeMessages)
	}
	// Seed the loaded header so the turn-end write reuses it rather than
	// re-reading the whole transcript from disk.
	if resumeSession != nil {
		agent.SeedSessionHeader(resumeSession)
	}
	// One-shot has a single turn, so connect MCP servers synchronously — otherwise their tools wouldn't be ready in time.
	// No TUI here, so report failures to stderr.
	agent.ConnectMCP(ctx, func(server string, _, _ int, err error) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "MCP server %q failed: %v\n", server, err)
		}
	})
	sysPrompt := BuildSystemPrompt(ws, mode, agent.Tools())
	agent.SetSystemPrompt(sysPrompt)

	content, err := agent.RunTurn(ctx, flagPrompt)
	if err != nil {
		return err
	}

	if flagOutputFormat == "json" {
		printJSONOutput(agent, content)
	} else {
		fmt.Println()
		fmt.Printf("\n%s\n", agent.Usage().StatusLine())
		fmt.Printf("Session: %s\n", sessionId)
		fmt.Printf("Resume:  %s code -r %s -m %s\n", lib.ProgramName(), sessionId, flagModel)
	}
	return nil
}

func runInteractive(ctx context.Context, sdkClient *parallelworks.Client, ws string, mode permissions.Mode, allowedTools []string, compactAt, maxTurnTokens int64, sessionId string, resumeSession *Session, resumeMessages []ChatMessageAlias, resumePicker bool, mcpServers map[string]settings.MCPServerConfig) error {
	var prog *tea.Program

	customCmds := LoadCustomCommands(ws)

	agent := NewAgent(AgentConfig{
		Client:         sdkClient,
		Model:          flagModel,
		Allocation:     flagAllocation,
		Workspace:      ws,
		Mode:           mode,
		AllowedTools:   allowedTools,
		AddDirs:        flagAddDirs,
		SessionId:      sessionId,
		CompactAt:      compactAt,
		MaxTurnTokens:  maxTurnTokens,
		DisableTools:   flagNoTools,
		CustomCommands: customCmds,
		MCPServers:     mcpServers,
		MCPConfigPath:  MCPConfigPath(ws),
	})
	defer agent.Close()

	// Set callbacks after agent creation (they reference both agent and prog).
	agent.SetCallbacks(AgentCallbacks{})
	agent.SetInteractiveCallbacks(
		func(command, reason string) (bool, string) {
			if prog == nil {
				return false, ""
			}
			ch := make(chan tui.ConfirmResult, 1)
			prog.Send(tui.ConfirmRequestMsg{
				Command: command,
				Reason:  reason,
				Result:  ch,
			})
			result := <-ch
			if result.Allowed && result.AllowDir {
				agent.ApprovePathsFromCommand(command)
			}
			return result.Allowed, result.DenyMessage
		},
		func(ctx context.Context, question, header string, multiSelect bool, options []tui.AskOption) (tui.AskAnswer, error) {
			if prog == nil {
				return tui.AskAnswer{}, errors.New("interactive input not available")
			}
			ch := make(chan tui.AskAnswer, 1)
			prog.Send(tui.AskUserRequestMsg{
				Question:    question,
				Header:      header,
				MultiSelect: multiSelect,
				Options:     options,
				Response:    ch,
			})
			// Unblock on turn cancellation (interrupt/shutdown) so the agent
			// goroutine never parks on an answer that will never come.
			select {
			case ans := <-ch:
				return ans, nil
			case <-ctx.Done():
				return tui.AskAnswer{}, ctx.Err()
			}
		},
	)

	sysPrompt := BuildSystemPrompt(ws, mode, agent.Tools())
	agent.SetSystemPrompt(sysPrompt)

	resumedHistory := false
	if resumeSession != nil {
		// Reuse the header/messages run() already loaded rather than parsing the
		// transcript a second time; this also restores the model and rebuilds the
		// system prompt, which a bare SetMessages would lose.
		agent.ResumeLoadedSession(resumeSession, resumeMessages)
		resumedHistory = true
	}

	// Render the banner once, both to print at startup and to re-show on /clear.
	var bannerBuf bytes.Buffer
	banner.Print(&bannerBuf, previewServiceName(), build.Version)
	if repoLine := gitRepoBanner(ws); repoLine != "" {
		fmt.Fprintln(&bannerBuf, repoLine)
	}
	bannerStr := strings.TrimRight(bannerBuf.String(), "\n")

	cfg := tui.Config{
		Ctx:           ctx,
		Client:        sdkClient,
		Agent:         agent,
		Commands:      slashCommandInfos(customCmds),
		ResumePicker:  resumePicker,
		ResumeHistory: resumedHistory,
		Banner:        bannerStr,
		Workspace:     ws,
	}

	// The alt-screen renderer seeds the banner into the transcript itself (via
	// cfg.Banner) rather than printing to stdout, which the alt-screen would wipe.
	m := tui.NewFullscreenModel(cfg)

	prog = tea.NewProgram(m, tea.WithContext(ctx))

	// Connect MCP servers in the background (with retry) so startup isn't
	// blocked; each server's tools appear and its status is announced as it resolves.
	agent.ConnectMCPBackground(ctx, func(server string, toolCount, promptCount int, err error) {
		prog.Send(tui.MCPStatusMsg{Server: server, ToolCount: toolCount, PromptCount: promptCount, Err: err})
	})

	if _, err := prog.Run(); err != nil {
		return err
	}

	// On exit, tell the user how to pick this conversation back up — whenever a
	// turn ran or a session was resumed this run. After /clear the fresh session
	// has no file until a message is sent, so there is nothing to resume.
	if agent.Interacted() && agent.HasSavedSession() {
		fmt.Printf("\nResume this conversation:  %s code -r %s\n", lib.ProgramName(), agent.SessionId())
	}
	return nil
}

// JSONOutput is the structured output for --output json mode.
type JSONOutput struct {
	Message    string    `json:"message"`
	Model      string    `json:"model"`
	SessionId  string    `json:"session_id"`
	Iterations int       `json:"iterations"`
	Usage      JSONUsage `json:"usage"`
	Cost       string    `json:"estimated_cost"`
}

// JSONUsage holds token counts.
type JSONUsage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	TotalTokens  int64 `json:"total_tokens"`
}

func printJSONOutput(agent *Agent, content string) {
	u := agent.Usage()
	output := JSONOutput{
		Message:    content,
		Model:      agent.Model(),
		SessionId:  agent.sessionId,
		Iterations: agent.Iterations(),
		Usage: JSONUsage{
			InputTokens:  u.TotalInputTokens,
			OutputTokens: u.TotalOutputTokens,
			TotalTokens:  u.TotalInputTokens + u.TotalOutputTokens,
		},
		Cost: fmt.Sprintf("$%.4f", u.EstimateCost()),
	}

	data, _ := json.MarshalIndent(output, "", "  ")
	fmt.Println(string(data))
}
