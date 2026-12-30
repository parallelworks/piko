package piko

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/gorilla/websocket"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/mcp"
	"github.com/parallelworks/piko/internal/oneshot"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/process"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/parallelworks/piko/templates"
	parallelworks "github.com/parallelworks/sdk/go/v8" //nolint:revive // needed for ChatMessage type
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var (
	flagModel           string
	flagAccount         string
	flagBackend         string
	flagEffort          string
	flagAllocation      string
	flagPrompt          string
	flagWorkspace       string
	flagPermissionMode  string
	flagSkipPermissions bool
	flagRemote          bool
	flagAllowedTools    []string
	flagAddDirs         []string
	flagNotebook        string
	flagKernel          string
	flagOutputFormat    string
	flagQuiet           bool
	flagResume          string // local session resume
	flagNoTools         bool
	flagAgent           string
	flagAgents          string

	// Resolved per invocation from the definition files plus --agents/--agent.
	mainAgentDef *agentdef.Def
)

// Cmd is the top-level `pw piko` command.
var Cmd = &cobra.Command{
	Use: "piko [flags] [model]",
	// Scripts, other machines and pw's own re-execs still name it code.
	Aliases: []string{"code"},
	Short:   "AI coding agent",
	Long: templates.LongDesc(`
		Start an AI coding agent that can read, write, and edit files in your
		workspace. It works through a task on its own by calling tools.

		**piko** beside pw runs this command too, with the same flags and
		arguments. pw's install script adds it, and so does **pw upgrade** where
		nothing named piko is there or on PATH yet.

		If no model is specified, you'll be prompted to choose one.
		Run 'pw ai models ls' to list the model IDs available to you.
		Save inference server configurations locally with 'pw piko inference-servers add'.
		Configurations are saved for your user on this machine in
		~/.config/pw/inference-servers.json (honoring XDG_CONFIG_HOME).
		When attaching remotely, configure servers on the machine running the session.
		Their models use inference-server/<name>/<model-id> and require no ACTIVATE login.

		Sessions run in a per-user background daemon that this command starts
		automatically. Exiting the terminal leaves the session running, and a
		turn in progress finishes in the background. Stop the daemon with
		**pw piko daemon stop**. Attach to another machine's sessions with
		**pw piko attach**.

		Sessions are saved under **~/.local/state/pw/code-sessions** and can be
		resumed with **--resume**. Browse every session on this machine with
		**pw agents**. Settings such as trusted workspaces live in
		**~/.config/pw/code.json**. Manage MCP servers with **pw piko mcp**.

		With **-p** the agent runs one prompt and exits, auto-denying anything that
		needs approval. Its answer is the only output on stdout; progress, including
		each subagent's steps, goes to stderr, and **--quiet** leaves it out.
		Background commands the run started are stopped when it exits. The daemon
		keeps running afterwards; scripts and CI jobs can stop it with
		**pw piko daemon stop**.
	`),
	Example: templates.Examples(`
		# Pick a model interactively
		pw piko

		# Use a Claude Code subscription on this machine
		pw piko --backend claude-code

		# Use a specific Claude subscription model
		pw piko --backend claude-code -m sonnet

		# Use a Google AI plan through the Antigravity CLI on this machine
		pw piko --backend acp -m gemini-4-neon

		# Start with a specific model (see 'pw ai models ls')
		pw piko alice:openai/gpt-5.2

		# One-shot prompt
		pw piko -p "find all TODO comments" alice:openai/gpt-5.2

		# Use an inference server whose configuration is saved on this machine
		pw piko -m inference-server/lab/Qwen/Qwen3-Coder

		# JSON output for automation
		pw piko -p "list Go files" -o json alice:openai/gpt-5.2

		# Resume the most recent session on its own model
		pw piko -r latest

		# Pick a session to resume from a list
		pw piko --resume

		# Read-only mode
		pw piko --permission-mode read-only alice:openai/gpt-5.2

		# Use an org provider with a budget allocation
		pw piko --allocation my-allocation org:openai/gpt-5.2

		# Think harder on every turn
		pw piko --effort high alice:openai/gpt-5.2

		# Let the agent edit a directory outside the workspace
		pw piko --add-dir /data/shared alice:openai/gpt-5.2

		# Run a custom agent as the main session
		pw piko --agent reviewer

		# Pair with a notebook in your platform workspace and run code in its kernel
		pw piko --notebook workspace:analysis/eda.ipynb --kernel my-kernel

		# Make this session viewable and drivable from the web app
		pw piko --remote
	`),
	Args: cobra.MaximumNArgs(2),
	RunE: run,
}

func init() {
	Cmd.AddCommand(mcp.Cmd)
	Cmd.AddCommand(inference.Command())
	Cmd.AddCommand(newClaudeHookCommand())
	Cmd.AddCommand(newDaemonCmd())
	Cmd.AddCommand(newPodCmd())
	Cmd.AddCommand(newAttachCmd())
	Cmd.AddCommand(newSandboxCmd())
	Cmd.AddCommand(newSandboxNpmCiCmd(newSandboxCmd))
	Cmd.Flags().StringVarP(&flagModel, "model", "m", "", "Model ID, e.g. alice:openai/gpt-5.2 or org:openai/gpt-5.2 (run 'pw ai models ls' to list)")
	Cmd.Flags().StringVar(&flagAccount, "account", "", "Local Claude Code or Antigravity account profile for a new session")
	Cmd.Flags().StringVar(&flagBackend, "backend", "", "Session backend: native (default; ACTIVATE or locally configured inference servers), claude-code (uses a local Claude subscription login) or acp (uses a local Antigravity CLI login)")
	Cmd.Flags().StringVar(&flagEffort, "effort", "", "Reasoning effort: low, medium, high, xhigh, or max; a model runs it at the nearest level it takes (default high)")
	Cmd.Flags().StringVar(&flagAllocation, "allocation", "", "Budget allocation name (required for org provider models)")
	Cmd.Flags().StringVarP(&flagPrompt, "prompt", "p", "", "Run one prompt non-interactively and exit; approvals are denied (in auto mode, the auto-reviewer answers them), and the saved model and allocation apply when none is given")
	Cmd.Flags().StringVarP(&flagWorkspace, "workspace", "w", "", "Workspace root directory (default: current directory)")
	Cmd.Flags().StringVar(&flagPermissionMode, "permission-mode", "", "Permission mode: read-only, accept-edits, auto, bypass-permissions, plan (default: the saved mode, else accept-edits)")
	Cmd.Flags().BoolVar(&flagSkipPermissions, "dangerously-skip-permissions", false, "Start in bypass-permissions mode and keep it in the shift+tab cycle; every tool call runs without asking")
	Cmd.Flags().BoolVar(&flagRemote, "remote", false, "Let this session be viewed and driven from the web app's Agents page (the same as /rc); --remote=false overrides the remoteControl.newSessions setting")
	Cmd.Flags().StringSliceVar(&flagAllowedTools, "allowedTools", nil, "Tools pre-approved without prompting, e.g. ReadFile, 'Bash(git status *)', or 'ReadFile(/data/**)' to allow reads outside the workspace (repeatable; quote rules that contain commas)")
	Cmd.Flags().StringSliceVar(&flagAddDirs, "add-dir", nil, "Directories outside the workspace the agent may read, search, and edit without prompting (repeatable)")
	Cmd.Flags().StringVar(&flagNotebook, "notebook", "", "Pair with this notebook (.ipynb), a local path or workspace:<path in your workspace> from any machine: the agent can read and edit its cells")
	Cmd.Flags().StringVar(&flagKernel, "kernel", "", "The platform kernel the paired notebook runs on: the agent can run code in it (needs --notebook)")
	Cmd.Flags().StringVarP(&flagOutputFormat, "output", "o", "text", "Output format for -p runs: text (the answer on stdout, progress on stderr) or json (one result object)")
	Cmd.Flags().BoolVar(&flagQuiet, "quiet", false, "With -p, print no progress on stderr: no tool calls, subagent steps or waiting indicator (notices, warnings and errors still print)")
	Cmd.Flags().StringVarP(&flagResume, "resume", "r", "", "Resume a session on this machine: pass a session ID or 'latest', or use --resume alone to pick from a list. The session keeps its model unless one is given")
	// Allow `--resume` with no value to open the interactive session picker.
	Cmd.Flags().Lookup("resume").NoOptDefVal = resumePickSentinel
	Cmd.Flags().BoolVar(&flagNoTools, "no-tools", false, "Disable tool calling (chat-only mode)")
	Cmd.Flags().StringVar(&flagAgent, "agent", "", "Run a custom agent definition as the main session (a name from .agents/agents, ~/.config/agents/agents, or --agents)")
	Cmd.Flags().StringVar(&flagAgents, "agents", "", "Ad-hoc agent definitions as JSON keyed by name, merged over the definition files, e.g. '{\"reviewer\":{\"description\":\"Reviews diffs\",\"prompt\":\"...\",\"tools\":[\"ReadFile\",\"GrepSearch\"]}}'")
}

// resumePickSentinel is the value of --resume when given without an argument.
// It must be printable: pflag renders NoOptDefVal in the help flag listing.
const resumePickSentinel = "pick"

var sessionIdPattern = serverapi.SessionIdPattern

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
	return resolveDir("workspace", ws)
}

// The daemon resolves relative --add-dir paths against its own cwd, not the caller's.
func resolveAddDirs(dirs []string) ([]string, error) {
	resolved := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		abs, err := resolveDir("--add-dir", dir)
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, abs)
	}
	return resolved, nil
}

func resolveNotebookPairing(notebook, kernel string) (*serverapi.NotebookPairing, error) {
	if notebook == "" {
		if kernel != "" {
			return nil, errors.New("--kernel needs --notebook")
		}
		return nil, nil
	}
	if rel, ok := strings.CutPrefix(notebook, workspaceNotebookPrefix); ok {
		rel = strings.TrimLeft(strings.TrimPrefix(rel, "~"), "/")
		if rel == "" || filepath.Ext(rel) != ".ipynb" {
			return nil, fmt.Errorf("--notebook %s is not a notebook file", notebook)
		}
		return &serverapi.NotebookPairing{Path: workspaceNotebookPrefix + rel, Kernel: kernel}, nil
	}
	path, err := filepath.Abs(notebook)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(path); err != nil || info.IsDir() || filepath.Ext(path) != ".ipynb" {
		return nil, fmt.Errorf("--notebook %s is not a notebook file", notebook)
	}
	return &serverapi.NotebookPairing{Path: path, Kernel: kernel}, nil
}

func resolveDir(label, dir string) (string, error) {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", problems.WorkspaceInvalid.Newf("%s %q does not exist", label, dir).WithCause(errors.Join(errInvalidRequest, err))
	case errors.Is(err, fs.ErrPermission):
		return "", problems.WorkspaceInvalid.Newf("%s %q is not readable", label, dir).WithCause(errors.Join(errInvalidRequest, err))
	case err != nil:
		return "", problems.WorkspaceInvalid.Newf("%s %q is not accessible", label, dir).WithCause(errors.Join(errInvalidRequest, err))
	case !info.IsDir():
		return "", invalid(problems.WorkspaceInvalid, "%s %q is not a directory", label, dir)
	}
	// Canonicalize symlinks so the sandbox boundary check (which canonicalizes
	// requested paths) compares against a fully-resolved root.
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return dir, nil
}

// Thousands of rules, or one rule the length of the file, would scroll the question off the screen.
const (
	maxPromptedRules     = 20
	maxPromptedLineBytes = 200
)

// A repo-controlled rule could otherwise forge another list entry or display as a different rule.
func promptLine(s string) string {
	return textutil.Ellipsize(strings.Join(strings.Fields(textutil.SanitizeMetadata(s)), " "), maxPromptedLineBytes)
}

// promptWorkspaceSettingsTrust asks once per content whether the workspace's
// settings files may apply, saves the answer, and returns the settings to go
// on with; editing the files asks again. Non-interactive runs leave undecided
// content unapplied rather than hanging on a prompt.
func promptWorkspaceSettingsTrust(ctx context.Context, ws string) config.Config {
	interactive := flagPrompt == "" && term.IsTerminal(int(os.Stdin.Fd()))
	return askWorkspaceSettingsTrust(ctx, ws, interactive, os.Stdin, os.Stdout, os.Stderr)
}

func askWorkspaceSettingsTrust(ctx context.Context, ws string, interactive bool, in io.Reader, out, errOut io.Writer) config.Config {
	// The answer is for what this holds, whatever becomes of the files while the question is up.
	shown := config.Read(ctx, ws)
	if shown.Files.Decided() {
		return shown
	}
	if err := shown.Files.Unread(); err != nil {
		fmt.Fprintln(errOut, "piko can't ask whether this workspace's configuration files may apply, as it can't read all it needs to. Until it can, they grant nothing that you haven't approved before:")
		for reason := range strings.Lines(err.Error()) {
			fmt.Fprintln(errOut, "  "+promptLine(reason))
		}
		return shown
	}
	if !interactive {
		fmt.Fprintln(errOut, "Applying only the ask and deny rules of these workspace configuration files (not yet approved; launch interactively to decide):")
		for _, f := range shown.Files.Paths() {
			fmt.Fprintln(errOut, "  "+promptedFile(shown, f))
		}
		return shown
	}
	fmt.Fprintln(out, "This workspace has configuration files piko has not applied before:")
	grants := map[string]*settings.CodeSettings{}
	for _, layer := range shown.Layers() {
		if layer.Rules != "" && !layer.UserLevel && !shown.Files.TooLarge(layer.Source) {
			grants[layer.Source] = layer.Settings()
		}
	}
	for _, f := range shown.Files.Paths() {
		fmt.Fprintln(out, "  "+promptedFile(shown, f))
		if s := grants[f]; s != nil {
			if s.PermissionMode != "" {
				fmt.Fprintln(out, "    permissionMode: "+promptLine(s.PermissionMode))
			}
			rules := s.Rules("allow")
			for i, rule := range rules {
				if i == maxPromptedRules {
					fmt.Fprintf(out, "    ... and %d more\n", len(rules)-i)
					break
				}
				fmt.Fprintln(out, "    permissions.allow: "+promptLine(rule))
			}
		}
	}
	fmt.Fprintln(out, "They can set the permission mode, pre-approve tools, add MCP servers, and define agents, slash commands, and skills.")
	fmt.Fprint(out, "Apply them? [y/N] ")
	line, _ := bufio.NewReader(in).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	allow := answer == "y" || answer == "yes"
	if err := shown.Files.SaveAnswer(allow); err != nil {
		fmt.Fprintf(errOut, "Warning: your answer was not saved, so only their ask and deny rules apply and you will be asked again: %v\n", err)
		return shown
	}
	now := config.Read(ctx, ws)
	switch {
	case !now.Files.Decided():
		fmt.Fprintln(errOut, "The files changed while you were asked, and your answer is for what piko showed you. Only the ask and deny rules of what they hold now apply, and piko asks about it at the next launch.")
	case !allow:
		fmt.Fprintln(out, "Applying only their ask and deny rules; the answer is saved and asked again if the files change.")
	}
	return now
}

func promptedFile(cfg config.Config, path string) string {
	if cfg.Files.TooLarge(path) {
		return promptLine(path) + " (too large, so nothing in it applies)"
	}
	return promptLine(path)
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
	addDirs, err := resolveAddDirs(flagAddDirs)
	if err != nil {
		return err
	}
	notebook, err := resolveNotebookPairing(flagNotebook, flagKernel)
	if err != nil {
		return err
	}

	// Load config files, asking about not-yet-approved workspace settings first.
	cfg := promptWorkspaceSettingsTrust(cmd.Context(), ws)
	settings := cfg.Settings()

	// Resolve agent definitions and, with --agent, run one as the main session:
	// its model and permission mode fill in when no flag overrides them.
	agentTypes := agentdef.LoadFrom(cfg.Files.Definitions())
	if flagAgents != "" {
		adhoc, err := ParseAgentDefsJSON(flagAgents)
		if err != nil {
			return err
		}
		maps.Copy(agentTypes, adhoc)
	}
	// agentdef.WithBuiltIn drops a "fork" definition for every caller; only an
	// interactive run can tell the author about it.
	if _, ok := agentTypes["fork"]; ok {
		fmt.Fprintln(os.Stderr, `Warning: ignoring agent definition "fork": the name is reserved for the builtin /subtask agent`)
	}
	agentTypes = agentdef.WithBuiltIn(agentTypes)
	mainAgentDef = nil
	if flagAgent != "" {
		def, ok := agentTypes[flagAgent]
		if !ok {
			return fmt.Errorf("unknown agent %q; available: %s", flagAgent, strings.Join(slices.Sorted(maps.Keys(agentTypes)), ", "))
		}
		mainAgentDef = &def
		if flagModel == "" && def.Model != "" {
			flagModel = def.Model
		}
		if def.InitialPrompt != "" && flagPrompt != "" {
			flagPrompt = def.InitialPrompt + "\n\n" + flagPrompt
		}
	}

	// Validate flags locally for fast failure; the daemon applies its own
	// defaults (settings, agent definition, resumed header) and re-validates,
	// so nothing merged here is sent — only what the user explicitly asked for.
	if flagAccount != "" && flagResume != "" {
		return errors.New("resume the session first, then select its account with /claude-code or /antigravity")
	}

	// Get authenticated SDK client.
	sdkClient, err := codePlatformClient(cmd.Context())
	if err != nil {
		return err
	}

	// Resolved here so the launch checks below see the backend the session starts on.
	effectiveBackend := flagBackend
	if flagResume == "" {
		if effectiveBackend == "" {
			effectiveBackend = launchBackend(cmd.Context(), sdkClient, flagModel, flagAllocation, settings)
		}
		if effectiveBackend == backendNative {
			settings.Model = nativeModelPreference(settings)
		} else {
			settings.Model = modelPreference(effectiveBackend, settings)
			flagModel = cmp.Or(flagModel, settings.Model)
		}
	}
	if flagModel, err = backendModel(effectiveBackend, flagModel); err != nil {
		return err
	}

	if flagEffort != "" {
		level, ok := serverapi.ParseEffort(flagEffort)
		if !ok {
			return fmt.Errorf("invalid effort %q; expected one of: %s", flagEffort, strings.Join(serverapi.EffortLevels(), ", "))
		}
		flagEffort = level
	}
	if flagModel != "" && !strings.Contains(flagModel, "/") {
		return fmt.Errorf("invalid model format %q. Expected 'owner:provider/model-name'", flagModel)
	}
	if flagPermissionMode != "" {
		if _, ok := permissions.ParseMode(flagPermissionMode); !ok {
			return fmt.Errorf("invalid permission mode %q. Must be: read-only, accept-edits, auto, bypass-permissions, plan", flagPermissionMode)
		}
	}
	if flagSkipPermissions && flagPermissionMode == "" {
		flagPermissionMode = permissions.ModeBypass.String()
	}
	if mainAgentDef != nil && mainAgentDef.Isolation != "" {
		// The main session runs in the user's cwd; an isolated worktree would hide
		// all its work. Reject rather than silently ignore, so a definition written
		// to be sandboxed doesn't run against the real tree at its declared mode.
		return fmt.Errorf("agent %q declares isolation %q, which is not supported for the main session (--agent); use it only as a subagent type", flagAgent, mainAgentDef.Isolation)
	}
	if flagOutputFormat != "text" && flagOutputFormat != "json" {
		return fmt.Errorf("invalid output format %q. Must be: text, json", flagOutputFormat)
	}

	// --resume with no argument opens the interactive session picker.
	resumePicker := flagResume == resumePickSentinel
	resumeId := ""
	if flagResume != "" && !resumePicker {
		if !isSessionRef(flagResume) {
			return fmt.Errorf("invalid session %q: pass a session id, 'latest', or --resume with no value to pick from a list", flagResume)
		}
		resumeId = flagResume
	}

	// The daemon hosts every session and is the only writer of the store; this
	// process is a client of its socket.
	if err := ensureDaemon(cmd.Context()); err != nil {
		return err
	}
	dial, err := LocalDaemonDialer()
	if err != nil {
		return err
	}
	conn := newDaemonConn(dial).reportTerminal(false)
	if resumeId == "" && !resumePicker {
		if err := conn.requireInferenceModel(cmd.Context(), cmp.Or(flagModel, settings.Model)); err != nil {
			return err
		}
	}

	if resumeId == "latest" {
		sessions, err := conn.listSessions(cmd.Context())
		if err != nil {
			return err
		}
		if len(sessions) == 0 {
			return errors.New("no saved sessions found")
		}
		resumeId = sessions[0].Id
	}

	account, antigravityAccount := flagAccount, ""
	if effectiveBackend == backendACP || runsOnAntigravity(flagModel) {
		account, antigravityAccount = "", flagAccount
	}
	if account == "" && effectiveBackend == backendClaudeCode {
		account = settings.ClaudeAccount
	}
	spec := sessionSpec{
		backend:      flagBackend,
		workspace:    ws,
		resumeId:     resumeId,
		resumePicker: resumePicker,
		bypassCycle:  flagSkipPermissions,
		create: serverapi.CreateSessionRequest{
			Backend:            effectiveBackend,
			ClaudeAccount:      account,
			AntigravityAccount: antigravityAccount,
			Workspace:          ws,
			Model:              flagModel,
			Effort:             flagEffort,
			Allocation:         flagAllocation,
			PermissionMode:     flagPermissionMode,
			AllowedTools:       flagAllowedTools,
			AddDirs:            addDirs,
			Notebook:           notebook,
			NoTools:            flagNoTools,
			Agent:              flagAgent,
			AgentsJSON:         flagAgents,
		},
	}

	if cmd.Flags().Changed("remote") {
		spec.create.RemoteControl = new(flagRemote)
	}

	// One-shot mode with prompt flag.
	if flagPrompt != "" {
		// One-shot mode has no TUI key handling, so Ctrl+C should cancel the
		// in-flight turn directly.
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		// Checked against the saved defaults the daemon would fall back to, so
		// the refusal is immediate and doesn't cost a session build.
		if spec.needsModelAtLaunch(settings) {
			return errors.New("model is required for one-shot mode. Specify as positional arg or --model flag.")
		}
		effectiveModel := cmp.Or(flagModel, settings.Model)
		if mainAgentDef != nil && mainAgentDef.Model != "" && flagModel == "" {
			effectiveModel = mainAgentDef.Model
		}
		if spec.resumeId == "" && serverapi.IsOrgModel(effectiveModel) && flagAllocation == "" && settings.Allocation == "" {
			return fmt.Errorf("an allocation is required for org provider models. Use --allocation to specify one. Run '%s' without --prompt to browse available allocations interactively.", host.Current().PikoCommand())
		}
		return runOneShot(ctx, conn, spec)
	}

	// Interactive TUI mode.
	// The TUI handles Ctrl+C as a key while it owns the terminal. The outer
	// context only listens for termination signals so Ctrl+C in a released
	// terminal prompt can cancel that prompt without tearing down the session.
	ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM)
	defer stop()
	return runInteractive(ctx, dial, sdkClient, spec)
}

// RunAgentsInteractive launches the TUI in the session picker against this
// machine's daemon: pick a session and attach, or fall through to a fresh
// conversation. It is `pw agents`' interactive mode — the same flow as
// `pw piko --resume` with no id.
func RunAgentsInteractive(ctx context.Context) error {
	ws, err := resolveWorkspace("")
	if err != nil {
		return err
	}
	promptWorkspaceSettingsTrust(ctx, ws)
	mainAgentDef = nil
	sdkClient, err := codePlatformClient(ctx)
	if err != nil {
		return err
	}
	if err := ensureDaemon(ctx); err != nil {
		return err
	}
	dial, err := LocalDaemonDialer()
	if err != nil {
		return err
	}
	// The TUI owns Ctrl+C; the outer context only listens for termination.
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM)
	defer stop()
	return runInteractive(ctx, dial, sdkClient, sessionSpec{
		workspace:    ws,
		resumePicker: true,
		agentCenter:  true,
		create:       serverapi.CreateSessionRequest{Workspace: ws},
	})
}

// sessionSpec is what a `pw piko` invocation asks of the daemon: the session
// to resume, or the create request for a new one (explicit flags only — the
// daemon applies settings defaults itself).
type sessionSpec struct {
	backend      string
	workspace    string
	resumeId     string
	resumePicker bool
	// agentCenter opens the agents list at launch (`pw agents`) instead of
	// the resume picker scoped to the launch directory (`pw piko -r`).
	agentCenter bool
	// resource is a `pw piko attach` connection's target: the workspace, shell,
	// and plan files live on its daemon's host, not this machine.
	resource string
	// bypassCycle keeps bypass-permissions in the shift+tab cycle (--dangerously-skip-permissions).
	bypassCycle bool
	create      serverapi.CreateSessionRequest
}

// resumeArgs are resumeCommand's arguments, with the platform and context this
// process was given, so a window reopened on them names piko as this one does.
func (s sessionSpec) resumeArgs(id string) []string {
	var args []string
	switch {
	case s.resource != "":
		args = append(args, "attach")
	case s.bypassCycle:
		// On a resume it only keeps bypass in the shift+tab cycle; the session keeps its mode.
		args = append(args, "--resume="+id, "--dangerously-skip-permissions")
	default:
		args = append(args, "--resume="+id)
	}
	args = append(args, host.Current().SelectionArgs()...)
	if s.resource != "" {
		args = append(args, s.resource+"/"+id)
	}
	return host.Current().ReopenArgs(args...)
}

// resumeCommand attaches a new TUI to session id where this one ran.
func (s sessionSpec) resumeCommand(id string) string {
	if s.resource != "" {
		return fmt.Sprintf("%s attach %s/%s", host.Current().PikoCommand(), s.resource, id)
	}
	return fmt.Sprintf("%s -r %s", host.Current().PikoCommand(), id)
}

// ChatMessageAlias is re-exported for session loading.
type ChatMessageAlias = parallelworks.ChatMessage

// plausibleSlashName reports whether a leading /token reads as a command name
// rather than prose or a filesystem path ("/etc/passwd", "/home/x/f.go").
func plausibleSlashName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') &&
			c != '-' && c != '_' && c != ':' {
			return false
		}
	}
	return true
}

// isReservedSlashName reports whether name is a built-in slash command; skills
// and custom commands may never shadow one, else an untrusted repo could
// intercept /permissions or /clear.
func isReservedSlashName(name string) bool {
	_, ok := builtinName(name)
	return ok
}

// slashCommandInfos returns built-ins, skills, and custom commands as palette
// entries, mirroring dispatch order so only the entry that actually runs is listed.
func slashCommandInfos(custom map[string]skilldef.Command, skills map[string]skilldef.Skill) []serverapi.SlashCommand {
	shadowedBySkill := func(name string) bool {
		_, ok := skills[name]
		return ok
	}

	cmds := SlashCommands()
	builtinNames := make([]string, 0, len(cmds))
	for name := range cmds {
		builtinNames = append(builtinNames, name)
	}
	sort.Strings(builtinNames)
	infos := make([]serverapi.SlashCommand, 0, len(cmds)+len(skills)+len(custom))
	for _, name := range builtinNames {
		c := cmds[name]
		if !c.available() {
			continue
		}
		infos = append(infos, serverapi.SlashCommand{Name: c.Name, Usage: c.Usage, Description: c.Description, Aliases: c.Aliases})
	}

	skillNames := make([]string, 0, len(skills))
	for name, s := range skills {
		if !s.Disabled && s.UserInvocable && !isReservedSlashName(name) {
			skillNames = append(skillNames, name)
		}
	}
	sort.Strings(skillNames)
	for _, name := range skillNames {
		s := skills[name]
		usage := "/" + name
		if s.ArgumentHint != "" {
			usage += " " + s.ArgumentHint
		}
		infos = append(infos, serverapi.SlashCommand{Name: name, Usage: usage, Description: skillPaletteDescription(s)})
	}

	customNames := make([]string, 0, len(custom))
	for name := range custom {
		if shadowedBySkill(name) || isReservedSlashName(name) {
			continue
		}
		customNames = append(customNames, name)
	}
	sort.Strings(customNames)
	for _, name := range customNames {
		c := custom[name]
		usage := "/" + name
		if c.ArgumentHint != "" {
			usage += " " + c.ArgumentHint
		}
		infos = append(infos, serverapi.SlashCommand{Name: name, Usage: usage, Description: commandPaletteDescription(c)})
	}
	return infos
}

// skillPaletteDescription flattens a skill's description to one short line, marking one that runs shell where it's invoked.
func skillPaletteDescription(skill skilldef.Skill) string {
	desc := strings.Join(strings.Fields(skill.Description), " ")
	if desc == "" {
		desc = "Custom skill"
	}
	desc = textutil.Ellipsize(desc, 72)
	if len(skill.AllowedTools) > 0 || skilldef.DeclaresShell(skill.Body) {
		desc += " (runs shell)"
	}
	return desc
}

// commandPaletteDescription marks a custom command that runs shell, as skillPaletteDescription does a skill.
func commandPaletteDescription(cmd skilldef.Command) string {
	if !commandNeedsTrust(cmd) {
		return cmd.Description
	}
	return textutil.Ellipsize(cmd.Description, 72) + " (runs shell)"
}

// runConfig carries the resolved startup configuration into the one-shot and
// interactive runners as named fields, so no call site can transpose the
// adjacent numeric and boolean settings.
var (
	oneShotDotStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("4")) // blue tool dot, matching the transcript
	oneShotNameStyle   = lipgloss.NewStyle().Bold(true)
	oneShotGutterStyle = lipgloss.NewStyle().Faint(true) // dim gutter + result
	oneShotArgsStyle   = lipgloss.NewStyle()             // header args match the label, as in the TUI
)

// oneShotColor colorizes -p progress only when stderr is a terminal, so a
// redirected log (`2>file`) never captures escape codes.
var oneShotColor bool

// decorate strips styling when the diagnostic stream is not a terminal.
func decorate(s string) string {
	if oneShotColor {
		return s
	}
	return ansi.Strip(s)
}

// oneShotToolHeader renders a tool call for -p diagnostic output in the
// interactive transcript's own style: "● Name(summary)", naming the subagent
// for Task.
func oneShotToolHeader(name, args string) string {
	header := oneShotDotStyle.Render("●") + " " + oneShotCallTitle(name, args)
	if name == "TodoWrite" {
		// No pinned panel out here, so the plan itself is the progress line.
		header = strings.Join(append([]string{header}, tui.RenderTodoLines(args)...), "\n")
	}
	return decorate(header)
}

// oneShotCallTitle is what a tool call's header reads after its dot.
func oneShotCallTitle(name, args string) string {
	switch name {
	case "Task":
		return oneShotNameStyle.Render(taskToolLabel(args))
	case "TodoWrite":
		return oneShotNameStyle.Render("Update Todos")
	}
	h := tui.ToolHeaderFor(name)
	label := oneShotNameStyle.Render(h.Label)
	if s := tui.SummarizeToolArgs(h.Arg, args); s != "" {
		label += oneShotArgsStyle.Render("(" + s + ")")
	}
	return label
}

// oneShotSubagentLabel names a subagent's task on one line: its description, else the start of its prompt.
func oneShotSubagentLabel(start serverapi.StreamEvent) string {
	return textutil.Clip(strings.Join(strings.Fields(cmp.Or(start.Name, start.Args)), " "), 40)
}

// oneShotSubagentName attributes a subagent's steps by its task's label,
// which tells apart the parallel tasks of one agent type.
func oneShotSubagentName(start serverapi.StreamEvent) string {
	return cmp.Or(oneShotSubagentLabel(start), taskLabel(start.AgentType, "", ""))
}

// oneShotSubagentStep renders one of a subagent's steps under the Task call
// that started it: a tool call as its header reads, anything else as text.
func oneShotSubagentStep(name string, action serverapi.StreamEvent) string {
	step := strings.Join(strings.Fields(action.Content), " ")
	if action.Args != "" {
		step = oneShotCallTitle(action.Content, action.Args)
	}
	return decorate("  " + oneShotGutterStyle.Render(name+" →") + " " + step)
}

// oneShotSubagentHeader heads a subagent's run as its Task call reads. A
// session the daemon hosts reports Task calls only through these events.
func oneShotSubagentHeader(start serverapi.StreamEvent) string {
	return decorate(oneShotDotStyle.Render("●") + " " + oneShotNameStyle.Render(taskLabel(start.AgentType, oneShotSubagentLabel(start), "")))
}

// oneShotSubagentEnd closes a subagent's run with its summary, named since parallel tasks interleave.
func oneShotSubagentEnd(name string, end serverapi.StreamEvent) string {
	result := strings.Join(strings.Fields(end.Result), " ")
	line := name + ": " + result
	switch {
	case end.Interrupted:
		line = name + ": interrupted"
	case end.IsError:
		line = name + " failed: " + result
	}
	return decorate("  " + oneShotGutterStyle.Render("⎿ "+line))
}

// oneShotToolResult renders a tool result under its call with the transcript's
// gutter glyph, condensed to one line the way the collapsed block shows it.
func oneShotToolResult(name, args, result string, isError bool) string {
	return decorate("  " + oneShotGutterStyle.Render("⎿ "+tui.ToolSummary(name, args, result, isError)))
}

// resolveResumeModel picks the model a resumed session runs on: an explicit -m
// wins, otherwise the session's recorded model outranks the configured default
// (resolved), matching the daemon so a resume never silently migrates the
// conversation onto another model.
func (spec sessionSpec) open(ctx context.Context, conn *daemonConn) (*serverapi.SessionDetail, error) {
	if spec.resumeId == "" {
		return conn.createSession(ctx, spec.create)
	}
	if spec.backend != "" {
		detail, err := conn.sessionDetail(ctx, spec.resumeId)
		if err != nil {
			return nil, err
		}
		if err := checkSessionBackend(spec.backend, detail.Model); err != nil {
			return nil, err
		}
	}
	detail, err := conn.attach(ctx, spec.resumeId, spec.workspace, false)
	if err != nil {
		return nil, err
	}
	if spec.create.RemoteControl != nil {
		state, err := conn.patchSettings(ctx, detail.Id, serverapi.SessionSettingsPatch{RemoteControl: spec.create.RemoteControl})
		if err != nil {
			return nil, err
		}
		detail.RemoteControl = state.RemoteControl
	}
	return detail, nil
}

// runOneShot drives a single -p turn through the daemon: establish the
// session, open the event feed, post the message, and drain events to
// stdout/stderr with the same fidelity the in-process callbacks had.
func runOneShot(ctx context.Context, conn *daemonConn, spec sessionSpec) error {
	oneShotColor = term.IsTerminal(int(os.Stderr.Fd()))

	detail, err := spec.open(ctx, conn)
	if err != nil {
		return err
	}
	id := detail.Id
	if spec.resumeId != "" {
		// Diagnostic, not result: stderr keeps -p stdout clean.
		fmt.Fprintf(os.Stderr, "Resuming session %s (%d messages)\n", id, detail.Messages)
	}
	if detail.WorkspaceUntrusted {
		fmt.Fprintln(os.Stderr, "Workspace configuration files are not yet approved and stay unloaded; run interactively to decide.")
	}
	// One-shot has a single turn, so wait for MCP servers the way the
	// in-process path connected them synchronously — otherwise their tools
	// wouldn't be ready in time.
	waitForMCPSettled(ctx, conn, id, spec.workspace)

	if flagOutputFormat == "text" {
		if p, perr := conn.palette(ctx, id); perr == nil {
			installToolHeaders(p.ToolHeaders)
		}
	}

	ws, err := conn.dialPromptRunEvents(ctx, id, detail.LastSeq)
	if err != nil {
		return err
	}
	defer ws.Close()
	stopReading := make(chan struct{})
	defer close(stopReading)
	events := readStreamEvents(ws, stopReading)
	out := newOneShotProgress()
	defer endPromptRun(ws, events, out)

	// A resumed session may already carry a standing goal, whose loop the daemon
	// keeps driving; this run follows its turns. Following a session that has no
	// goal would wait forever for a turn that is never coming, so ask.
	prompt, goalStanding := flagPrompt, false
	if spec.resumeId != "" {
		// Read off the session's own state rather than the /goal route, which files
		// its answer into the conversation as an invocation nobody typed. A daemon
		// that cannot answer leaves the run following nothing, exactly as a session
		// with no goal does.
		if state, stateErr := conn.sessionState(ctx, id); stateErr == nil {
			// A paused loop stays paused whatever this run sends, so only an active one is followed.
			goalStanding = state.Goal.Active
		}
	}
	if name, args, isSlash := serverapi.SplitSlashInvocation(prompt); isSlash && name == "goal" {
		// The one built-in that belongs in automation: the daemon runs the goal to
		// completion and this run follows every turn of it.
		goal, err := conn.goalCommand(ctx, id, args, "")
		if err != nil {
			return err
		}
		if !goal.Status.Active || goalReadOnly(args) {
			// Reading or clearing a goal: the text is the whole result.
			if flagOutputFormat == "json" {
				printOneShotJSON(id, goal.Output, &serverapi.TurnResult{Model: detail.Model})
			} else {
				fmt.Println(goal.Output)
			}
			return nil
		}
		// Setting a goal is a diagnostic; the model's answer is the result. The
		// route already started the goal's first turn, so nothing is sent below.
		if flagOutputFormat == "text" {
			fmt.Fprintln(os.Stderr, goal.Output)
		}
		prompt, goalStanding = "", true
	}

	// Ctrl+C cancels ctx; relay it as an interrupt and keep draining so the
	// interruption marker and turn end still land. Interrupting stops the turn
	// and nothing else, so a loop this run is following is paused out loud —
	// otherwise the daemon keeps starting turns for it once this process is gone.
	goal := &goalFollower{}
	goal.following.Store(goalStanding)
	interruptOnce := context.AfterFunc(ctx, func() {
		relayCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if goal.following.Load() {
			_, _ = conn.goalCommand(relayCtx, id, "pause", "")
		}
		_ = conn.interrupt(relayCtx, id, "", false)
	})
	defer interruptOnce()

	turnId := ""
	if prompt != "" || !goalStanding {
		resp, err := conn.sendMessage(ctx, id, serverapi.MessageRequest{Text: prompt, Unattended: true})
		if err != nil {
			return err
		}
		turnId = resp.TurnId
	}

	stopIndicator := out.animate()
	// Deferred too, so a panic's output is not drawn over.
	defer stopIndicator()
	wait := oneshot.NewWait(oneshot.WaitOptions{
		Minutes:        config.Load(spec.workspace).PromptBackgroundWaitMinutes,
		Notice:         flagOutputFormat == "text" && term.IsTerminal(int(os.Stderr.Fd())),
		Diagnostic:     out.diag,
		FormatDuration: formatLimitWait,
	}, oneshot.WaitActions{
		Shells:    func(ctx context.Context) ([]serverapi.Shell, error) { return conn.shells(ctx, id) },
		Subagents: func(ctx context.Context) ([]serverapi.Subagent, error) { return conn.subagents(ctx, id) },
		PauseGoal: func(ctx context.Context) { _, _ = conn.goalCommand(ctx, id, "pause", "") },
		StopShell: func(ctx context.Context, shellID string) error { return conn.stopShell(ctx, id, shellID) },
		StopSubagent: func(ctx context.Context, subID string) error {
			return conn.subagentStop(ctx, id, subID)
		},
	})
	done, err := drainOneShot(ctx, conn, events, id, turnId, goal, wait, out)
	stopIndicator()
	if err != nil {
		return err
	}
	return finishOneShot(ctx, conn, id, done)
}

// goalFollower tracks from state events whether a -p run follows the goal loop, whoever stood the goal up.
type goalFollower struct {
	following atomic.Bool
}

// observe counts a check in flight as standing, since an achieved verdict clears
// Active before its outcome event. Once interrupted the run follows nothing:
// ctrl+c pauses only the goal standing at that moment, and one set after it
// must not keep the run going.
func (f *goalFollower) observe(ctx context.Context, status serverapi.GoalStatus) {
	f.following.Store(ctx.Err() == nil && (status.Active || status.Checking))
}

// oneShotAnswer answers an approval with nobody at the terminal to answer it.
func oneShotAnswer(kind string) serverapi.ApprovalAnswer {
	if kind == serverapi.ApprovalKindConfirm {
		return serverapi.ApprovalAnswer{Unattended: true}
	}
	// A plan gets no feedback: that lands ExitPlanMode on revise-and-call-again,
	// which nothing out here can approve, so the run would replan until the
	// context is spent. The plan file is what it leaves.
	return serverapi.ApprovalAnswer{}
}

// drainOneShot maps the run's turns onto -p output: answer text to stdout,
// diagnostics to stderr, approvals auto-denied (fail closed — nobody is at this
// terminal to answer). While the goal stands it keeps going past the last turn;
// the daemon starts the loop's turns, so they are adopted as they appear, and an
// EventGoal outcome or the goal no longer standing is what ends the run. Between
// turns it waits on the goal's background work only as long as wait allows.
func drainOneShot(ctx context.Context, conn *daemonConn, events <-chan streamRead, id, turnId string, goal *goalFollower, wait *oneshot.Wait, out *oneShotProgress) (serverapi.StreamEvent, error) {
	var done serverapi.StreamEvent
	awaitingGoalTurn := goal.following.Load() && turnId == ""
	betweenTurns := false
	// Each subagent is named by the first start this run sees, so a task_id follow-up,
	// often with no description of its own, still reads as the same task.
	subagents := map[string]serverapi.StreamEvent{}
	// A result prints under its call's header, which prints again when another call's output came between.
	var openCalls []string
	heldHeaders, shownHeaders, parted := map[string]string{}, map[string]string{}, map[string]bool{}
	ticker := time.NewTicker(oneshot.WaitTick)
	defer ticker.Stop()
	if awaitingGoalTurn {
		wait.Start(time.Now())
	}
	for {
		var read streamRead
		select {
		case now := <-ticker.C:
			if goal.following.Load() && wait.Tick(ctx, now) {
				return done, nil
			}
			continue
		case read = <-events:
		}
		if read.err != nil {
			if ctx.Err() != nil {
				return done, ctx.Err()
			}
			return done, fmt.Errorf("event stream ended before the turn did: %w", read.err)
		}
		ev := read.ev
		// Ctrl+C relayed an interrupt, which paused the goal session-side: no
		// further goal event or turn is coming, so stop following and let this
		// turn's end finish the run.
		if goal.following.Load() && ctx.Err() != nil {
			goal.following.Store(false)
		}
		if ev.Type == serverapi.EventState && ev.State != nil {
			goal.observe(ctx, ev.State.Goal)
			// Paused or cleared between turns: no turn is coming to end the run.
			if betweenTurns && !goal.following.Load() {
				return done, nil
			}
			continue
		}
		if ev.Type == serverapi.EventApprovalRequest && ev.Approval != nil {
			if ev.Approval.Kind == serverapi.ApprovalKindPlan && ev.Approval.PlanPath != "" && flagOutputFormat == "text" {
				out.diag(fmt.Sprintf("\nPlan saved to %s\n", ev.Approval.PlanPath))
			}
			_ = conn.answerApproval(ctx, id, ev.Approval.Id, oneShotAnswer(ev.Approval.Kind))
			continue
		}
		if ev.Type == serverapi.EventGoal && goal.following.Load() {
			// The loop's own progress is a diagnostic, not the result.
			if line := goalProgressLine(ev.Goal); line != "" && flagOutputFormat == "text" {
				out.diag("\n" + line + "\n")
			}
			if ev.Goal != nil && ev.Goal.Outcome != "" {
				return done, nil
			}
			awaitingGoalTurn = true
			continue
		}
		// A turn the goal started, or one a background agent's result woke while the
		// check waited on it: adopt it, since nothing here submitted it.
		if (awaitingGoalTurn || betweenTurns && ev.Type == serverapi.EventTurnStart) && ev.TurnId != "" && ev.Id == "" {
			turnId, awaitingGoalTurn, betweenTurns = ev.TurnId, false, false
			wait.Reset()
		}
		// Subagents report on the feed under their own ids, on the turn running them. A background
		// child that outlives its turn reports with no turn id; only a child this run saw start may.
		if ev.Id != "" {
			first, known := subagents[ev.Id]
			ours := turnId != "" && ev.TurnId == turnId
			outOfBand := known && ev.TurnId == ""
			if flagOutputFormat != "text" || (!ours && !outOfBand) {
				continue
			}
			switch ev.Type {
			case "subagent_start":
				if !known {
					first = ev
					subagents[ev.Id] = ev
				}
				out.progress("\n" + oneShotSubagentHeader(first) + "\n")
			case "subagent_action":
				out.progress(oneShotSubagentStep(oneShotSubagentName(first), ev) + "\n")
			case "subagent_end":
				out.progress(oneShotSubagentEnd(oneShotSubagentName(first), ev) + "\n")
			}
			continue
		}
		if ev.TurnId != turnId {
			continue
		}
		switch ev.Type {
		case "chunk":
			// The model's answer is the result; it alone goes to stdout so
			// `pw piko -p … > out` captures just the answer.
			if flagOutputFormat == "text" {
				out.answer(ev.Content)
			}
		case "notice", "warning":
			if flagOutputFormat == "text" {
				out.diag(ev.Content)
			}
		case "tool_start":
			if flagOutputFormat == "text" {
				header := "\n" + oneShotToolHeader(ev.Name, ev.Args) + "\n"
				if len(openCalls) == 0 {
					out.progress(header)
					shownHeaders[ev.CallId] = header
				} else {
					heldHeaders[ev.CallId] = header
				}
				openCalls = append(openCalls, ev.CallId)
			}
		case "tool_end":
			if flagOutputFormat == "text" {
				if header, held := heldHeaders[ev.CallId]; held {
					out.progress(header)
				} else if parted[ev.CallId] {
					out.progress(shownHeaders[ev.CallId])
				}
				delete(heldHeaders, ev.CallId)
				delete(shownHeaders, ev.CallId)
				delete(parted, ev.CallId)
				if i := slices.Index(openCalls, ev.CallId); i >= 0 {
					openCalls = slices.Delete(openCalls, i, i+1)
				}
				// This result comes between the headers already shown and their own results.
				for _, open := range openCalls {
					parted[open] = shownHeaders[open] != ""
				}
			}
			// TodoWrite's success result is a fixed acknowledgement and the plan
			// already printed, but a rejected call still has to surface.
			if flagOutputFormat == "text" && (ev.IsError || ev.Name != "TodoWrite") {
				out.progress(oneShotToolResult(ev.Name, ev.Args, ev.Result, ev.IsError) + "\n")
			}
		case "error":
			return ev, errors.New(ev.Content)
		case "done":
			done = ev
			// A hook that rejected the prompt ends the run; the goal must not turn
			// that refusal into a loop that keeps re-asking.
			if !goal.following.Load() || (ev.Turn != nil && ev.Turn.BlockedByHook != "") {
				return done, nil
			}
			betweenTurns = true
			wait.Start(time.Now())
		}
	}
}

// streamRead is one event off a feed, or the error that ended it.
type streamRead struct {
	ev  serverapi.StreamEvent
	err error
}

// readStreamEvents reads the feed on a goroutine of its own, since a read
// deadline would break the connection; it ends after the error that ends the
// feed, or once stop closes.
func readStreamEvents(ws *websocket.Conn, stop <-chan struct{}) <-chan streamRead {
	out := make(chan streamRead)
	go func() {
		defer close(out)
		for {
			var read streamRead
			read.err = ws.ReadJSON(&read.ev)
			select {
			case out <- read:
			case <-stop:
				return
			}
			if read.err != nil {
				return
			}
		}
	}()
	return out
}

// promptRunEndWait is a little longer than the daemon waits for the run's commands to be gone.
const promptRunEndWait = shellExitWait + 3*time.Second

// endPromptRun closes the run's feed, on which the daemon stops the background commands it started, and waits until
// they are gone, so nothing of the run is left once it exits. A daemon that predates this closes the feed at once.
func endPromptRun(ws *websocket.Conn, events <-chan streamRead, out *oneShotProgress) {
	leaving := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")
	if ws.WriteControl(websocket.CloseMessage, leaving, time.Now().Add(time.Second)) != nil {
		return
	}
	timeout := time.After(promptRunEndWait)
	for {
		select {
		case read, open := <-events:
			if !open || read.err != nil {
				return
			}
			if read.ev.Type != serverapi.EventRunEnded {
				continue
			}
			if read.ev.Content != "" && flagOutputFormat == "text" {
				out.diag("\n" + read.ev.Content + "\n")
			}
			return
		case <-timeout:
			return
		}
	}
}

func finishOneShot(ctx context.Context, conn *daemonConn, id string, done serverapi.StreamEvent) error {
	turn := done.Turn
	if turn == nil {
		turn = &serverapi.TurnResult{Iters: done.Iters}
	}
	if turn.BlockedByHook != "" {
		// A hook rejecting the prompt must not read as a successful empty
		// answer: emit the structured envelope, then exit non-zero.
		if flagOutputFormat == "json" {
			printOneShotJSON(id, "", turn)
		}
		return errors.New(turn.BlockedByHook)
	}
	if flagOutputFormat == "json" {
		printOneShotJSON(id, done.Content, turn)
		return nil
	}
	// End the answer with a newline so piped output is line-clean, then send
	// the run metadata to stderr — it is not part of the result.
	if done.Content != "" && !strings.HasSuffix(done.Content, "\n") {
		fmt.Println()
	}
	if state, err := conn.sessionState(ctx, id); err == nil && state.UsageStatusLine != "" {
		fmt.Fprintf(os.Stderr, "\n%s\n", state.UsageStatusLine)
	}
	fmt.Fprintf(os.Stderr, "Session: %s\n", id)
	fmt.Fprintf(os.Stderr, "Resume:  %s -r %s -m %s\n", host.Current().PikoCommand(), id, turn.Model)
	return nil
}

func printOneShotJSON(id, content string, turn *serverapi.TurnResult) {
	output := JSONOutput{
		Message:         content,
		Model:           turn.Model,
		SessionId:       id,
		Iterations:      turn.Iters,
		ActivatedSkills: turn.Skills,
		Usage: JSONUsage{
			InputTokens:  turn.InputTokens,
			OutputTokens: turn.OutputTokens,
			TotalTokens:  turn.InputTokens + turn.OutputTokens,
		},
		Cost:          fmt.Sprintf("$%.4f", turn.EstimatedCost),
		BlockedByHook: turn.BlockedByHook,
	}
	data, _ := json.MarshalIndent(output, "", "  ")
	fmt.Println(string(data))
}

// waitForMCPSettled blocks until no configured MCP server is still connecting,
// bounded so a wedged server cannot hold the one-shot hostage.
func waitForMCPSettled(ctx context.Context, conn *daemonConn, id, workspace string) {
	if len(config.Load(workspace).MCPServers) == 0 {
		return
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		servers, err := conn.mcpServers(ctx, id)
		if err != nil {
			return
		}
		settled := true
		for _, srv := range servers {
			if srv.Connecting {
				settled = false
			}
			if srv.Err != "" {
				fmt.Fprintf(os.Stderr, "MCP server %q failed: %s\n", srv.Name, srv.Err)
			}
		}
		if settled {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// sessionBanner heads a session's transcript; hook and MCP startup output arrive as feed notices instead.
func sessionBanner(workspace, machine string, untrusted, remote bool) tui.Banner {
	b := tui.Banner{Version: runningPw().release, Workspace: workspace, Host: machine}
	if untrusted {
		// The trust prompt only ever runs where piko launches, so the remedy
		// differs for attach: the store lives on the resource.
		if remote {
			b.Note = "Workspace configuration files are not yet approved and stay unloaded; run pw piko interactively in this workspace on the resource to decide."
		} else {
			b.Note = "Workspace configuration files are not yet approved and stay unloaded; restart " + host.Current().PikoCommand() + " in this workspace to decide."
		}
	}
	return b
}

// connect gives the launch its runner: on the session it opens, or on none yet.
func (spec sessionSpec) connect(ctx context.Context, dial DaemonDialer, sdkClient *parallelworks.Client, cfgSettings settings.CodeSettings) (*ClientRunner, *serverapi.SessionDetail, error) {
	remote := spec.resource != ""
	// With no model anywhere the TUI opens its model picker first, and creating
	// now would just be refused for the missing one. A launch into the agents
	// list or the resume picker is in no session: one created now would show on
	// the web as an untitled session for as long as the picker stayed up.
	needsModel := spec.needsModelAtLaunch(cfgSettings)
	if needsModel || spec.resumePicker {
		runner := NewDeferredClientRunner(ctx, dial, sdkClient, spec.create, spec.workspace, remote)
		runner.startOnEntry = !needsModel
		return runner, nil, nil
	}
	created, err := spec.open(ctx, newDaemonConn(dial).reportTerminal(remote))
	if err != nil {
		return nil, nil, err
	}
	runner, detail, err := NewClientRunner(ctx, dial, sdkClient, created.Id, spec.workspace, remote)
	if err != nil {
		return nil, nil, err
	}
	if spec.resumeId == "" {
		runner.mu.Lock()
		runner.started = created.Id
		runner.mu.Unlock()
	}
	return runner, detail, nil
}

func runInteractive(ctx context.Context, dial DaemonDialer, sdkClient *parallelworks.Client, spec sessionSpec) error {
	reopen, err := runWindow(ctx, dial, sdkClient, spec)
	if err != nil || reopen == nil {
		return err
	}
	return reopen.run(ctx)
}

// runWindow runs the window, and returns how to reopen it when /upgrade left it to reopen on a newer pw.
func runWindow(ctx context.Context, dial DaemonDialer, sdkClient *parallelworks.Client, spec sessionSpec) (*windowReopen, error) {
	cfgSettings := config.Load(spec.workspace)
	runner, detail, err := spec.connect(ctx, dial, sdkClient, cfgSettings)
	if err != nil {
		return nil, err
	}
	defer runner.Close()
	go func() {
		config.Organization.Fetch(ctx, sdkClient)
		s := cfgSettings
		config.Organization.Apply(&s)
		if msg := launchAnnouncement(s, config.Organization.CreditFor("announcements")); msg.Text != "" {
			runner.sendUI(msg)
		}
	}()
	go runner.watchPwUpdates(ctx)
	// A session that starts in bypass, by flag, setting, or resume, keeps it reachable.
	inBypass := runner.PermissionModeString() == permissions.ModeBypass.String()
	runner.mu.Lock()
	if spec.resumePicker {
		runner.resumeBackend = spec.backend
	}
	runner.bypassLaunch = spec.bypassCycle
	runner.bypassCycle = runner.bypassCycle || spec.bypassCycle || inBypass
	if spec.resource == "" {
		runner.startDaemon, runner.daemonStopped = ensureDaemon, daemonFullyStopped
	}
	runner.mu.Unlock()

	sessionWorkspace, untrusted := spec.workspace, false
	switch {
	case detail != nil:
		sessionWorkspace, untrusted = detail.Workspace, detail.WorkspaceUntrusted
	case spec.resource == "":
		// No session reports it yet, and this machine's daemon reads the same decision.
		untrusted = config.Now(spec.workspace).Files.Unapproved()
	}

	tui.DetectColorScheme() // before the model, whose composer and splash start in the detected colors
	imageOutput := tui.NewImageOutput(os.Stdout)
	conn := newDaemonConn(dial)
	cfg := tui.Config{
		ImageOutput:      imageOutput,
		Ctx:              ctx,
		Client:           sdkClient,
		Agent:            runner,
		Commands:         runner.PaletteCommands(),
		ResumePicker:     spec.resumePicker,
		AgentCenter:      spec.agentCenter,
		OnDraft:          runner.SetDraft,
		ResumeHistory:    spec.resumeId != "",
		Banner:           sessionBanner(sessionWorkspace, sdkClient.PlatformHost(), untrusted, spec.resource != ""),
		Workspace:        spec.workspace,
		SessionWorkspace: sessionWorkspace,
		IsPlanFile:       permissions.IsPlanFile,
		ResumeCommand:    spec.resumeCommand,
		WorktreeExit: func(ctx context.Context, id string, stopped bool) (serverapi.SessionWorktree, bool, error) {
			if stopped {
				awaitTurnEnd(ctx, conn, id)
			}
			detail, err := conn.sessionDetail(ctx, id)
			if err != nil {
				return serverapi.SessionWorktree{}, false, err
			}
			if detail.Status != serverapi.SessionStatusIdle {
				return serverapi.SessionWorktree{}, false, nil
			}
			wt, err := conn.sessionWorktree(ctx, id)
			return wt, detail.Name != "", err
		},
		IntroducePiko:  introducesPiko(spec, runner.startedSession()),
		PikoIntroduced: markPikoIntroduced,
	}
	if mainAgentDef != nil {
		cfg.InitialPrompt = mainAgentDef.InitialPrompt
	}

	// The alt-screen renderer seeds the banner into the transcript itself (via
	// cfg.Banner) rather than printing to stdout, which the alt-screen would wipe.
	m := tui.NewFullscreenModel(cfg)
	prog := tea.NewProgram(m, tea.WithContext(ctx), tea.WithOutput(imageOutput))
	restoreTabIcon := tui.SetTabIcon(os.Stdout)
	defer restoreTabIcon()
	stopThemeReports := tui.ReportThemeChanges(os.Stdout)

	// Forward the runner's out-of-band traffic (approvals, subagent events,
	// foreign turns, notices) in order onto the program. Exits when ctx is done
	// (prog.Send returns immediately once the program's context is cancelled).
	go func() {
		for {
			select {
			case msg := <-runner.UIEvents():
				prog.Send(msg)
			case <-ctx.Done():
				return
			}
		}
	}()

	final, err := prog.Run()
	// Off before the exit work below: a report reaching the restored terminal would land in the shell's input.
	stopThemeReports()
	// Kept even when the window failed, so a crash after the notice doesn't show it at every launch.
	if fm, ok := final.(tui.FSModel); ok && fm.ExitPikoIntroduced() {
		markPikoIntroduced()
	}
	if err != nil {
		return nil, err
	}

	stopped, moved, reopen := false, "", ""
	if fm, ok := final.(tui.FSModel); ok {
		stopped, moved, reopen = fm.ExitStoppedTurn(), fm.ExitMovedShell(), fm.ExitReopen()
		if err := fm.ExitWorktreeError(); err != nil {
			fmt.Fprintf(os.Stderr, "Could not check the worktree: %v. No worktree was removed.\n", err)
		}
		if root := fm.ExitWorktreeShared(); root != "" {
			fmt.Printf("Kept the worktree %s: another session works in it.\n", root)
		}
		if decision := fm.ExitWorktree(); decision != nil {
			leaveWorktreeOnExit(context.WithoutCancel(ctx), conn, decision)
		}
	}
	if stopped {
		// The interrupt lands after the TUI quits, and until then the session reads as in use.
		awaitTurnEnd(context.WithoutCancel(ctx), conn, runner.SessionId())
	}

	// Exiting only detaches: the session — and any turn still running — stays
	// alive in the daemon. A session this launch created and never used is
	// deleted so quitting an untouched TUI leaves nothing behind, matching the
	// in-process lazy transcript.
	if createdId := runner.startedSession(); createdId != "" {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		discardUnusedSession(cleanupCtx, conn, createdId)
	}

	hintCtx, cancelHint := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancelHint()
	if reopen != "" {
		return &windowReopen{version: reopen, args: reopenArgs(hintCtx, conn, runner.SessionId(), spec)}, nil
	}
	fmt.Print(exitHint(hintCtx, conn, runner.SessionId(), spec, stopped, moved))
	return nil, nil
}

// windowReopen is a window to start again on the pw /upgrade installed.
type windowReopen struct {
	version string
	// args follow the program name.
	args []string
}

func (w *windowReopen) run(ctx context.Context) error {
	exe, err := host.Current().Executable()
	if err != nil {
		return fmt.Errorf("could not find pw to reopen this window on %s: %w", w.version, err)
	}
	fmt.Printf("Reopening on pw %s.\n", w.version)
	return process.Reopen(ctx, exe, append([]string{os.Args[0]}, w.args...), host.Current().Environ())
}

// reopenArgs resume the session the window leaves, or repeat its command line when that session is gone.
func reopenArgs(ctx context.Context, conn *daemonConn, id string, spec sessionSpec) []string {
	if id != "" {
		// Only a 404 means it's gone: a daemon handing over to the new pw answers again from it.
		if _, err := conn.sessionDetail(ctx, id); !daemonErrStatus(err, http.StatusNotFound) {
			return spec.resumeArgs(id)
		}
	}
	return os.Args[1:]
}

func leaveWorktreeOnExit(ctx context.Context, conn *daemonConn, decision *tui.WorktreeExitDecision) {
	if decision.Root == "" || decision.Instance == "" {
		fmt.Fprintln(os.Stderr, "The worktree could not be verified and was not removed.")
		return
	}
	msg, err := conn.exitWorktree(ctx, decision.Session, serverapi.ExitWorktreeRequest{Action: "remove", Discard: decision.Discard, ExpectedRoot: decision.Root, ExpectedInstance: decision.Instance})
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "Removing the worktree %s failed: %v\n", decision.Root, err)
	case strings.HasPrefix(msg, "Removed"):
		fmt.Printf("Removed the worktree %s.\n", decision.Root)
	default:
		fmt.Println(msg)
	}
}

// exitHint tells the user how to get back to the session the TUI leaves, and
// whether its work goes on without them; "" when nothing is left to resume.
func exitHint(ctx context.Context, conn *daemonConn, id string, spec sessionSpec, stoppedTurn bool, movedShell string) string {
	if id == "" {
		return ""
	}
	stopped := ""
	if stoppedTurn {
		stopped = "Stopped the current turn.\n"
	}
	if movedShell != "" {
		stopped += "Left \"" + textutil.Clip(strings.Join(strings.Fields(movedShell), " "), 60) + "\" running in the background. The agent is notified when it finishes.\n"
	}
	resume := "Resume this conversation:  " + spec.resumeCommand(id) + "\n"
	detail, err := conn.sessionDetail(ctx, id)
	switch {
	case daemonErrStatus(err, http.StatusNotFound):
		return ""
	case err != nil:
		// A slow link or a down daemon doesn't end the session; only a 404 means it's gone.
		return "\n" + stopped + resume
	case detail.Status == serverapi.SessionStatusRunning:
		hint := "Disconnected from this session. The agent will continue to work in the background.\n" + resume
		// Background subagents alone also read as running, and esc stops only a turn.
		// A turn still running outlived any stop, so the hint doesn't claim one.
		if detail.TurnStartedAt != nil {
			return "\n" + hint + "To stop the current turn, resume it and press esc.\n"
		}
		return "\n" + stopped + hint
	case detail.Status == serverapi.SessionStatusAwaitingApproval:
		waiting := "approval"
		if serverapi.WaitsOnAnswer(detail.Approvals) {
			waiting = "answer"
		}
		return "\n" + stopped + "Disconnected from this session. It's waiting for your " + waiting + ".\n" + resume
	case len(detail.History) > 0:
		return "\n" + stopped + resume
	}
	return ""
}

// awaitTurnEnd waits briefly for a turn stopped on the way out, whose interrupt may still be landing.
func awaitTurnEnd(ctx context.Context, conn *daemonConn, id string) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if d, err := conn.sessionDetail(ctx, id); err != nil || d.TurnStartedAt == nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// discardUnusedSession deletes a session this launch created and nothing was
// ever recorded in. Only the daemon can answer that: /goal drives its turns
// session-side, so a client that submitted nothing may still be quitting a
// finished run whose records are not user messages.
func discardUnusedSession(ctx context.Context, conn *daemonConn, id string) {
	// A turn records its prompt only after hooks run, so a working session may have no history yet.
	if d, err := conn.sessionDetail(ctx, id); err != nil || len(d.History) > 0 || d.Status != serverapi.SessionStatusIdle {
		return
	}
	_ = conn.deleteSession(ctx, id, "")
}

type JSONOutput struct {
	Message         string    `json:"message"`
	Model           string    `json:"model"`
	SessionId       string    `json:"session_id"`
	Iterations      int       `json:"iterations"`
	ActivatedSkills []string  `json:"activated_skills,omitempty"`
	Usage           JSONUsage `json:"usage"`
	Cost            string    `json:"estimated_cost"`
	// BlockedByHook carries the reason when a UserPromptSubmit/Expansion hook
	// rejected the prompt, so automation can tell "blocked" from "empty".
	BlockedByHook string `json:"blocked_by_hook,omitempty"`
}

// JSONUsage holds token counts.
type JSONUsage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	TotalTokens  int64 `json:"total_tokens"`
}

// agentToolMatchError reports a main-session agent definition whose tools list
// matched nothing, which would otherwise start a session with no tools at all.
// With mcpPending the servers have not connected yet, so a definition naming
// one of their tools is not yet known to be wrong.
func agentToolMatchError(agent *Agent, def *agentdef.Def, name string, mcpPending bool) error {
	if def == nil || len(def.Tools) == 0 || len(agent.Tools().Definitions()) > 0 {
		return nil
	}
	if mcpPending && slices.ContainsFunc(def.Tools, func(t string) bool { return strings.HasPrefix(t, "mcp__") }) {
		return nil
	}
	return invalid(problems.AgentInvalid, "agent %q tools (%s) match no tools available in this session; fix the names in its definition", name, strings.Join(def.Tools, ", "))
}
