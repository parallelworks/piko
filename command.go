package code

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/parallelworks/core/cmd/cli/build"
	"github.com/parallelworks/core/cmd/cli/cmd/ai/chats"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/cmd/cli/lib"
	"github.com/parallelworks/core/cmd/cli/lib/templates"
	"github.com/parallelworks/core/internal/banner"
	parallelworks "github.com/parallelworks/sdk/go/v7" //nolint:revive // needed for ChatMessage type
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

var (
	flagModel          string
	flagAllocation     string
	flagPrompt         string
	flagWorkspace      string
	flagPermissionMode string
	flagAllowedTools   []string
	flagContinue       string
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

		# Continue a server-side conversation
		pw code -c <conversation-id> alice:openai/gpt-5.2

		# Resume a local session
		pw code --resume latest alice:openai/gpt-5.2

		# Read-only mode
		pw code --permission-mode read-only alice:openai/gpt-5.2

		# Use an org provider with a budget allocation
		pw code --allocation my-allocation org:openai/gpt-5.2
	`),
	// Up to two positionals: `--resume <id> <model>` lands the id and the model
	// as separate args (--resume uses NoOptDefVal, so pflag never consumes its
	// value). run() reclaims the id and then enforces a single remaining model.
	Args: cobra.MaximumNArgs(2),
	Run:  run,
}

func init() {
	Cmd.Flags().StringVarP(&flagModel, "model", "m", "", "Model ID, e.g. alice:openai/gpt-5.2 or org:openai/gpt-5.2 (run 'pw ai models ls' to list)")
	Cmd.Flags().StringVar(&flagAllocation, "allocation", "", "Budget allocation name (required for org provider models)")
	Cmd.Flags().StringVarP(&flagPrompt, "prompt", "p", "", "One-shot prompt (non-interactive)")
	Cmd.Flags().StringVarP(&flagWorkspace, "workspace", "w", "", "Workspace root directory (default: current directory)")
	Cmd.Flags().StringVar(&flagPermissionMode, "permission-mode", "", "Permission mode: read-only, accept-edits, bypass-permissions, plan")
	Cmd.Flags().StringSliceVar(&flagAllowedTools, "allowedTools", nil, "Tools pre-approved without prompting, e.g. ReadFile or 'Bash(git status:*)'")
	Cmd.Flags().StringVarP(&flagContinue, "continue", "c", "", "Continue a server-side conversation by ID")
	Cmd.Flags().StringVarP(&flagOutputFormat, "output", "o", "text", "Output format: text, json")
	Cmd.Flags().StringVar(&flagResume, "resume", "", "Resume a local session: pass a session ID or 'latest', or use --resume alone to pick from a list")
	// Allow `--resume` with no value to open the interactive session picker.
	Cmd.Flags().Lookup("resume").NoOptDefVal = resumePickSentinel
	Cmd.Flags().BoolVar(&flagNoTools, "no-tools", false, "Disable tool calling (chat-only mode)")
}

// resumePickSentinel is the value of --resume when given without an argument.
const resumePickSentinel = "\x00pick"

// sessionIdPattern matches the NewSessionId format (date-time-hex). The suffix
// width is a range so ids written before the entropy widening still parse.
var sessionIdPattern = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-fA-F]{4,8}$`)

// isSessionRef reports whether s looks like a session reference (a session id or
// "latest") rather than a model id.
func isSessionRef(s string) bool {
	return s == "latest" || sessionIdPattern.MatchString(s)
}

// resolveWorkspace resolves the workspace directory — the given path, or the
// current directory when empty — to an absolute path, verifying it exists and is
// a directory.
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

func run(cmd *cobra.Command, args []string) {
	// `--resume` uses NoOptDefVal so it can be given without a value (to open the
	// picker). A side effect is that a space-separated id (`--resume <id>`) lands
	// as a positional arg instead of the flag value, so re-claim it as the resume
	// target before positionals are treated as the model.
	if flagResume == resumePickSentinel && len(args) > 0 && isSessionRef(args[0]) {
		flagResume = args[0]
		args = args[1:]
	}

	// At most one positional remains after the resume reclaim — the model id.
	if len(args) > 1 {
		log.Fatal().Msgf("too many arguments: expected at most a model id, got %d", len(args))
	}

	// Resolve model from positional arg or flag.
	if len(args) > 0 {
		flagModel = args[0]
	}

	// Resolve and validate the workspace (defaults to the current directory).
	ws, err := resolveWorkspace(flagWorkspace)
	if err != nil {
		log.Fatal().Msg(err.Error())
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
		log.Fatal().Msgf("Invalid model format %q. Expected 'owner:provider/model-name'", flagModel)
	}

	mode, ok := permissions.ParseMode(flagPermissionMode)
	if !ok {
		log.Fatal().Msgf("Invalid permission mode %q. Must be: read-only, accept-edits, bypass-permissions, plan", flagPermissionMode)
	}

	if flagOutputFormat != "text" && flagOutputFormat != "json" {
		log.Fatal().Msgf("Invalid output format %q. Must be: text, json", flagOutputFormat)
	}

	allowedTools := append(append([]string{}, settings.AllowedTools...), flagAllowedTools...)

	// Get authenticated SDK client.
	sdkClient := lib.GetSDKClient()

	// --resume with no argument opens the interactive session picker.
	resumePicker := flagResume == resumePickSentinel

	// Handle local session resume by ID or 'latest' (the picker is in the TUI).
	var resumeSessionId string
	var resumeMessages []ChatMessageAlias
	if flagResume != "" && !resumePicker {
		sessionId := flagResume
		if sessionId == "latest" {
			sessionId = LatestSessionId()
			if sessionId == "" {
				log.Fatal().Msg("No saved sessions found")
			}
		}
		session, msgs, err := LoadSession(sessionId)
		if err != nil {
			log.Fatal().Err(err).Msg("Failed to load session")
		}
		resumeSessionId = session.Id
		resumeMessages = msgs
		if flagModel == "" {
			flagModel = session.Model
		}
		if flagContinue == "" {
			flagContinue = session.ConvId
		}
		fmt.Printf("Resuming session %s (%d messages)\n", resumeSessionId, len(resumeMessages))
	}

	// Cancel in-flight work on Ctrl+C (one-shot) or SIGTERM.
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// One-shot mode with prompt flag.
	if flagPrompt != "" {
		if flagModel == "" {
			log.Fatal().Msg("Model is required for one-shot mode. Specify as positional arg or --model flag.")
		}
		if chats.IsOrgModel(flagModel) && flagAllocation == "" {
			log.Fatal().Msgf("An allocation is required for org provider models. Use --allocation to specify one. Run '%s code' without --prompt to browse available allocations interactively.", lib.ProgramName())
		}
		runOneShot(ctx, sdkClient, ws, mode, allowedTools, settings.CompactAt, settings.MaxTurnTokens, resumeSessionId, resumeMessages)
		return
	}

	// Interactive TUI mode.
	runInteractive(ctx, sdkClient, ws, mode, allowedTools, settings.CompactAt, settings.MaxTurnTokens, resumeSessionId, resumeMessages, resumePicker)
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

func runOneShot(ctx context.Context, sdkClient *parallelworks.Client, ws string, mode permissions.Mode, allowedTools []string, compactAt, maxTurnTokens int64, sessionId string, resumeMessages []ChatMessageAlias) {
	if sessionId == "" {
		sessionId = NewSessionId()
		now := time.Now()
		_ = SaveSession(&Session{
			Id:        sessionId,
			CreatedAt: now,
			UpdatedAt: now,
			Model:     flagModel,
			Workspace: ws,
		})
	}

	agent := NewAgent(AgentConfig{
		Client:        sdkClient,
		Model:         flagModel,
		Allocation:    flagAllocation,
		ConvId:        flagContinue,
		Workspace:     ws,
		Mode:          mode,
		AllowedTools:  allowedTools,
		SessionId:     sessionId,
		CompactAt:     compactAt,
		MaxTurnTokens: maxTurnTokens,
		DisableTools:  flagNoTools,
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

	// Restore messages from a resumed session before prepending the system
	// prompt — SetMessages replaces the whole history, and the system prompt is
	// never persisted, so prepending afterward is what keeps it.
	if len(resumeMessages) > 0 {
		agent.SetMessages(resumeMessages)
	}
	sysPrompt := BuildSystemPrompt(ws, mode, agent.Tools())
	agent.SetSystemPrompt(sysPrompt)

	content, err := agent.RunTurn(ctx, flagPrompt)
	if err != nil {
		log.Fatal().Err(err).Msg("Agent error")
	}

	if flagOutputFormat == "json" {
		printJSONOutput(agent, content)
	} else {
		fmt.Println()
		if agent.ConvId() != "" {
			fmt.Printf("\n%s\n", agent.Usage().StatusLine())
			fmt.Printf("Session: %s\n", sessionId)
			fmt.Printf("Resume:  %s code --resume %s -m %s\n", lib.ProgramName(), sessionId, flagModel)
		}
	}
}

func runInteractive(ctx context.Context, sdkClient *parallelworks.Client, ws string, mode permissions.Mode, allowedTools []string, compactAt, maxTurnTokens int64, sessionId string, resumeMessages []ChatMessageAlias, resumePicker bool) {
	if sessionId == "" {
		sessionId = NewSessionId()
		// In picker mode, don't persist a stub session yet — the user may resume
		// an existing one. The file is created lazily on the first message.
		if !resumePicker {
			now := time.Now()
			_ = SaveSession(&Session{
				Id:        sessionId,
				CreatedAt: now,
				UpdatedAt: now,
				Model:     flagModel,
				Workspace: ws,
			})
		}
	}

	var prog *tea.Program

	customCmds := LoadCustomCommands(ws)

	agent := NewAgent(AgentConfig{
		Client:         sdkClient,
		Model:          flagModel,
		Allocation:     flagAllocation,
		ConvId:         flagContinue,
		Workspace:      ws,
		Mode:           mode,
		AllowedTools:   allowedTools,
		SessionId:      sessionId,
		CompactAt:      compactAt,
		MaxTurnTokens:  maxTurnTokens,
		DisableTools:   flagNoTools,
		CustomCommands: customCmds,
	})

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
		func(question, header string, multiSelect bool, options []tui.AskOption) (string, error) {
			if prog == nil {
				return "", fmt.Errorf("interactive input not available")
			}
			ch := make(chan string, 1)
			prog.Send(tui.AskUserRequestMsg{
				Question:    question,
				Header:      header,
				MultiSelect: multiSelect,
				Options:     options,
				Response:    ch,
			})
			return <-ch, nil
		},
	)

	sysPrompt := BuildSystemPrompt(ws, mode, agent.Tools())
	agent.SetSystemPrompt(sysPrompt)

	resumedHistory := false
	if len(resumeMessages) > 0 {
		// Re-load through ResumeSession so the system prompt is preserved and the
		// model/conversation id are restored; SetMessages alone would overwrite
		// the system prompt and leave the prior conversation undisplayed.
		if err := agent.ResumeSession(sessionId); err == nil {
			resumedHistory = true
		} else {
			agent.SetMessages(resumeMessages)
		}
	}

	// Render the banner once, both to print at startup and to re-show on /clear.
	var bannerBuf bytes.Buffer
	banner.Print(&bannerBuf, previewServiceName(), build.Version)
	bannerStr := strings.TrimRight(bannerBuf.String(), "\n")

	m := tui.NewModel(tui.Config{
		Ctx:           ctx,
		Client:        sdkClient,
		Agent:         agent,
		Commands:      slashCommandInfos(customCmds),
		ResumePicker:  resumePicker,
		ResumeHistory: resumedHistory,
		Banner:        bannerStr,
	})

	fmt.Fprintln(os.Stdout, bannerStr)

	prog = tea.NewProgram(m, tea.WithContext(ctx))
	if _, err := prog.Run(); err != nil {
		log.Fatal().Err(err).Msg("Error running agent TUI")
	}

	// On exit, tell the user how to pick this conversation back up — whenever a
	// turn ran or a session was resumed this run.
	if agent.Interacted() {
		fmt.Printf("\nResume this conversation:  %s code --resume %s\n", lib.ProgramName(), agent.SessionId())
	}
}

// JSONOutput is the structured output for --output json mode.
type JSONOutput struct {
	Message    string    `json:"message"`
	Model      string    `json:"model"`
	ConvId     string    `json:"conv_id,omitempty"`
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
		ConvId:     agent.ConvId(),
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
