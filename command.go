package code

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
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
	"golang.org/x/term"
)

var (
	flagModel          string
	flagEffort         string
	flagAllocation     string
	flagPrompt         string
	flagWorkspace      string
	flagPermissionMode string
	flagAllowedTools   []string
	flagAddDirs        []string
	flagOutputFormat   string
	flagResume         string // local session resume
	flagNoTools        bool
	flagAgent          string
	flagAgents         string

	// Resolved per invocation from the definition files plus --agents/--agent.
	agentTypes   map[string]AgentDef
	mainAgentDef *AgentDef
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

		Sessions are saved locally under **~/.local/state/pw/code-sessions** and can be
		resumed with **--resume**. Settings such as trusted workspaces live in
		**~/.config/pw/code.json**.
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
	Cmd.AddCommand(newDaemonCmd())
	Cmd.Flags().StringVarP(&flagModel, "model", "m", "", "Model ID, e.g. alice:openai/gpt-5.2 or org:openai/gpt-5.2 (run 'pw ai models ls' to list)")
	Cmd.Flags().StringVar(&flagEffort, "effort", "", "Reasoning effort: default, none, minimal, low, medium, high, xhigh, or max (support varies by model)")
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
	Cmd.Flags().StringVar(&flagAgent, "agent", "", "Run a custom agent definition as the main session (a name from .agents/agents)")
	Cmd.Flags().StringVar(&flagAgents, "agents", "", "Ad-hoc agent definitions as JSON keyed by name, merged over the definition files")
}

// resumePickSentinel is the value of --resume when given without an argument.
// It must be printable: pflag renders NoOptDefVal in the help flag listing.
const resumePickSentinel = "pick"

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

// promptWorkspaceSettingsTrust asks once per content whether the workspace's
// settings files may apply, and saves the answer; editing the files asks
// again. Non-interactive runs leave undecided content ignored rather than
// hanging on a prompt.
func promptWorkspaceSettingsTrust(ws string) {
	if settings.LoadCode().WorkspaceTrustDecided(ws) {
		return
	}
	files := settings.WorkspaceSettingsPaths(ws)
	if flagPrompt != "" || !term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprintln(os.Stderr, "Ignoring workspace configuration files (not yet approved; launch interactively to decide):")
		for _, f := range files {
			fmt.Fprintln(os.Stderr, "  "+f)
		}
		return
	}
	fmt.Println("This workspace has configuration files pw code has not applied before:")
	for _, f := range files {
		fmt.Println("  " + f)
	}
	fmt.Println("They can set the permission mode, pre-approve tools, add MCP servers, and define agents, slash commands, and skills.")
	fmt.Print("Apply them? [y/N] ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	allow := answer == "y" || answer == "yes"
	settings.SaveWorkspaceSettingsTrust(ws, allow)
	if !allow {
		fmt.Println("Ignoring them; the answer is saved and asked again if the files change.")
	}
}

// definitionWorkspace returns ws only once the user approved its current
// content. Repo-supplied agent and slash-command definitions become agent
// instructions — a description reaches the Task tool schema, a body becomes a
// system prompt, and a command file can shadow a built-in one — so they wait on
// the same approval as the settings files. User-level definitions always load.
// Trust is read from the user settings directly: the merged settings LoadSettings
// returns deliberately drop WorkspaceSettingsTrust, so consulting them here
// would read every workspace as unapproved.
func definitionWorkspace(ws string) string {
	if settings.LoadCode().WorkspaceTrusted(ws) {
		return ws
	}
	return ""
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

	// Load config files, asking about not-yet-approved workspace settings first.
	promptWorkspaceSettingsTrust(ws)
	settings := LoadSettings(ws)

	defsWorkspace := definitionWorkspace(ws)

	// Resolve agent definitions and, with --agent, run one as the main session:
	// its model and permission mode fill in when no flag overrides them.
	agentTypes = LoadAgentDefs(defsWorkspace)
	if flagAgents != "" {
		adhoc, err := ParseAgentDefsJSON(flagAgents)
		if err != nil {
			return err
		}
		maps.Copy(agentTypes, adhoc)
	}
	// withBuiltInAgentDefs drops a "fork" definition for every caller; only an
	// interactive run can tell the author about it.
	if _, ok := agentTypes["fork"]; ok {
		fmt.Fprintln(os.Stderr, `Warning: ignoring agent definition "fork": the name is reserved for the builtin conversation fork`)
	}
	agentTypes = withBuiltInAgentDefs(agentTypes)
	// Whether -m was given explicitly, captured before the agent definition and
	// settings fill it in: a resumed session's own model outranks those defaults
	// but not an explicit flag.
	userSetModel := flagModel != ""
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

	// Apply config defaults for unset flags.
	userSetEffort := flagEffort != ""
	userSetAllocation := flagAllocation != ""
	if flagModel == "" && settings.Model != "" {
		flagModel = settings.Model
	}
	if flagEffort != "" {
		level, ok := tui.ParseEffort(flagEffort)
		if !ok {
			return fmt.Errorf("invalid effort %q; expected one of: default, none, minimal, low, medium, high, xhigh, max", flagEffort)
		}
		flagEffort = level
	} else if settings.Effort != "" {
		// Normalized like the flag; a hand-edited invalid value falls back to
		// the provider default instead of 400ing every first turn.
		if level, ok := tui.ParseEffort(settings.Effort); ok {
			flagEffort = level
		}
	}
	if flagAllocation == "" && settings.Allocation != "" {
		flagAllocation = settings.Allocation
	}
	userSetPermissionMode := flagPermissionMode != ""
	if !userSetPermissionMode {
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
	if mainAgentDef != nil && mainAgentDef.Isolation != "" {
		// The main session runs in the user's cwd; an isolated worktree would hide
		// all its work. Reject rather than silently ignore, so a definition written
		// to be sandboxed doesn't run against the real tree at its declared mode.
		return fmt.Errorf("agent %q declares isolation %q, which is not supported for the main session (--agent); use it only as a subagent type", flagAgent, mainAgentDef.Isolation)
	}
	if mainAgentDef != nil && mainAgentDef.PermissionMode != "" {
		requested, ok := permissions.ParseMode(mainAgentDef.PermissionMode)
		if !ok {
			return fmt.Errorf("agent %q has invalid permissionMode %q. Must be: read-only, accept-edits, bypass-permissions, plan", flagAgent, mainAgentDef.PermissionMode)
		}
		// The definition's mode is a request clamped to the authority the user
		// configured (flag, settings, or the default), matching the subagent
		// invariant: a repo-shipped definition can narrow the session but never
		// raise it. Clamp is monotone, so applying it even when the user set the
		// mode explicitly only ever lowers authority — never widens it — and
		// keeps a read-only definition read-only under --permission-mode bypass.
		mode = permissions.Clamp(requested, mode)
	}

	if flagOutputFormat != "text" && flagOutputFormat != "json" {
		return fmt.Errorf("invalid output format %q. Must be: text, json", flagOutputFormat)
	}

	allowedTools := append(append([]string{}, settings.AllowedTools...), flagAllowedTools...)
	disableSkillShell := settings.DisableSkillShellExecution != nil && *settings.DisableSkillShellExecution

	// Get authenticated SDK client.
	sdkClient, err := lib.GetSDKClient()
	if err != nil {
		return err
	}
	migrateSessionDir(cmd.Context())

	// --resume with no argument opens the interactive session picker.
	resumePicker := flagResume == resumePickSentinel

	// Handle local session resume by ID or 'latest' (the picker is in the TUI).
	var resumeSessionId string
	var resumeMessages []ChatMessageAlias
	var resumeActivations []SessionSkillActivation
	var resumeSession *Session
	if flagResume != "" && !resumePicker {
		// The ref becomes a path under the session store, for the read and for
		// every later append, so anything but a real session id is refused.
		if !isSessionRef(flagResume) {
			return fmt.Errorf("invalid session %q: pass a session id, 'latest', or --resume with no value to pick from a list", flagResume)
		}
		sessionId := flagResume
		if sessionId == "latest" {
			sessionId = LatestSessionId()
			if sessionId == "" {
				return errors.New("no saved sessions found")
			}
		}
		session, msgs, activations, err := LoadSession(sessionId)
		if err != nil {
			return err
		}
		resumeSessionId = session.Id
		resumeSession = session
		resumeMessages = msgs
		resumeActivations = activations
		// Explicit -m wins; otherwise the resumed session's own model outranks the
		// configured default, matching the daemon — letting the default win would
		// silently move the conversation onto another model.
		flagModel = resolveResumeModel(userSetModel, flagModel, session.Model)
		// A recorded header (a set PermissionMode marks one that records all
		// three) outranks saved defaults, as in the daemon: resuming at this
		// run's defaults would rewrite the header on the first turn's save —
		// silently widening a read-only session and moving an org-model one off
		// its recorded budget. An explicit flag still wins.
		if session.PermissionMode != "" {
			if !userSetEffort {
				flagEffort = ""
				if level, ok := tui.ParseEffort(session.Effort); ok {
					flagEffort = level
				}
			}
			// A recorded allocation outranks the configured default, but a header
			// that recorded none (a session created on a non-org model) must not
			// erase it — resuming onto an org model would then fail for lack of one.
			if !userSetAllocation && session.Allocation != "" {
				flagAllocation = session.Allocation
			}
			if !userSetPermissionMode {
				if parsed, ok := permissions.ParseMode(session.PermissionMode); ok {
					restored := clampToMainAgentDef(parsed)
					// The recorded mode can be wider than this run's configured
					// default; -p has no status line, so widening tool authority
					// must not be silent.
					if permissions.Clamp(restored, mode) != restored {
						fmt.Fprintf(os.Stderr, "Restoring permission mode %q from the resumed session (wider than the default %q)\n", restored.String(), mode.String())
					}
					mode = restored
				}
			}
		}
		// Diagnostic, not result: stderr keeps -p stdout clean (the alt-screen
		// wipes it in interactive mode either way).
		fmt.Fprintf(os.Stderr, "Resuming session %s (%d messages)\n", resumeSessionId, len(resumeMessages))
	}

	sessionId := resumeSessionId
	if sessionId == "" {
		sessionId = NewSessionId()
	}

	// The daemon leases every session it hosts so exactly one process writes a
	// transcript. This run has to take the lease too, or a session already live
	// in the daemon would get a second writer here and the two conversations
	// would interleave in one file. The keeper moves the claim when the run
	// changes sessions, so /clear and the resume picker neither strand the old
	// lease nor leave the new session unclaimed.
	leaseKeeper, err := newSessionLeaseKeeper(sessionId)
	if err != nil {
		if errors.Is(err, ErrSessionLeaseHeld) {
			return fmt.Errorf("session %s is already open elsewhere: %w", sessionId, err)
		}
		return err
	}
	defer leaseKeeper.release()
	leaseCtx, stopLease := context.WithCancel(cmd.Context())
	defer stopLease()
	go leaseKeeper.run(leaseCtx)

	// The picker path enumerates every session the sweep could delete out from
	// under it — and the user is there to resume one — so sweep on other paths.
	if !resumePicker {
		go CleanupOldSessions(settings.SessionRetentionDays, resumeSessionId)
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
		return runOneShot(ctx, runConfig{
			client: sdkClient, workspace: ws, mode: mode, allowedTools: allowedTools,
			compactAt: settings.CompactAt, maxTurnTokens: settings.MaxTurnTokens,
			maxTurns:      settings.MaxTurns,
			subagentDepth: settings.SubagentDepth, disableSubagents: settings.SubagentsDisabled(),
			subagentConcurrency:    settings.SubagentConcurrency,
			subagentMaxTurns:       settings.SubagentMaxTurns,
			subagentTimeoutMinutes: settings.SubagentTimeoutMinutes,
			sessionId:              sessionId,
			resumeSession:          resumeSession, resumeMessages: resumeMessages,
			resumeActivations: resumeActivations, disableSkillShell: disableSkillShell,
			mcpServers: settings.MCPServers, defsWorkspace: defsWorkspace,
			claimSession: leaseKeeper.beginSwitch,
		})
	}

	// Interactive TUI mode.
	// The TUI handles Ctrl+C as a key while it owns the terminal. The outer
	// context only listens for termination signals so Ctrl+C in a released
	// terminal prompt can cancel that prompt without tearing down the session.
	ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM)
	defer stop()
	return runInteractive(ctx, runConfig{
		client: sdkClient, workspace: ws, mode: mode, allowedTools: allowedTools,
		compactAt: settings.CompactAt, maxTurnTokens: settings.MaxTurnTokens,
		maxTurns:      settings.MaxTurns,
		subagentDepth: settings.SubagentDepth, disableSubagents: settings.SubagentsDisabled(),
		subagentConcurrency:    settings.SubagentConcurrency,
		subagentMaxTurns:       settings.SubagentMaxTurns,
		subagentTimeoutMinutes: settings.SubagentTimeoutMinutes,
		sessionId:              sessionId,
		resumeSession:          resumeSession, resumeMessages: resumeMessages,
		resumeActivations: resumeActivations, disableSkillShell: disableSkillShell,
		resumePicker: resumePicker, mcpServers: settings.MCPServers,
		defsWorkspace: defsWorkspace,
		claimSession:  leaseKeeper.beginSwitch,
	})
}

// ChatMessageAlias is re-exported for session loading.
type ChatMessageAlias = parallelworks.ChatMessage

// reservedSlashNames caches the built-in command names; the set is static and
// isReservedSlashName is called per skill in hot paths like tool registration.
// Initialized lazily to avoid an init cycle through the SlashCommands handlers.
var (
	reservedSlashNamesOnce sync.Once
	reservedSlashNamesSet  map[string]bool
)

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
	reservedSlashNamesOnce.Do(func() {
		cmds := SlashCommands()
		reservedSlashNamesSet = make(map[string]bool, len(cmds))
		for cmd := range cmds {
			reservedSlashNamesSet[cmd] = true
		}
	})
	return reservedSlashNamesSet[name]
}

// slashCommandInfos returns built-ins, skills, and custom commands as palette
// entries, mirroring dispatch order so only the entry that actually runs is listed.
func slashCommandInfos(custom map[string]CustomCommand, skills map[string]Skill) []tui.SlashCommandInfo {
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
	infos := make([]tui.SlashCommandInfo, 0, len(cmds)+len(skills)+len(custom))
	for _, name := range builtinNames {
		c := cmds[name]
		infos = append(infos, tui.SlashCommandInfo{Name: c.Name, Usage: c.Usage, Description: c.Description})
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
		infos = append(infos, tui.SlashCommandInfo{Name: name, Usage: usage, Description: skillPaletteDescription(s)})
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
		infos = append(infos, tui.SlashCommandInfo{Name: name, Usage: usage, Description: commandPaletteDescription(c)})
	}
	return infos
}

// skillPaletteDescription renders a possibly multi-line description as one
// short palette line; skills that declare shell or grants carry a "runs shell"
// marker so the trust surface is visible at the point of use.
func skillPaletteDescription(skill Skill) string {
	desc := strings.Join(strings.Fields(skill.Description), " ")
	label := "skill"
	if skill.Source != "" {
		label = string(skill.Source) + " skill"
	}
	if len(skill.AllowedTools) > 0 || declaresShellInjections(skill.Body) {
		label += ", runs shell"
	}
	if desc == "" {
		return "Custom skill (" + label + ")"
	}
	return truncateRunes(desc, 72) + " (" + label + ")"
}

// commandPaletteDescription mirrors skillPaletteDescription for custom
// commands: plain prompt templates keep their bare description, but a command
// that declares shell or grants is labeled with its source and capability.
func commandPaletteDescription(cmd CustomCommand) string {
	if !commandNeedsTrust(cmd) {
		return cmd.Description
	}
	label := "command, runs shell"
	if cmd.Source != "" {
		label = string(cmd.Source) + " " + label
	}
	return truncateRunes(cmd.Description, 72) + " (" + label + ")"
}

// runConfig carries the resolved startup configuration into the one-shot and
// interactive runners as named fields, so no call site can transpose the
// adjacent numeric and boolean settings.
type runConfig struct {
	client                 *parallelworks.Client
	workspace              string
	mode                   permissions.Mode
	allowedTools           []string
	compactAt              int64
	maxTurnTokens          int64
	maxTurns               int
	subagentDepth          int
	disableSubagents       bool
	subagentConcurrency    int
	subagentMaxTurns       int
	subagentTimeoutMinutes int
	sessionId              string
	resumeSession          *Session
	resumeMessages         []ChatMessageAlias
	resumeActivations      []SessionSkillActivation
	resumePicker           bool
	disableSkillShell      bool
	mcpServers             map[string]settings.MCPServerConfig
	// defsWorkspace is the workspace only when its definition files are
	// approved; empty leaves repo-supplied agents, commands, and skills unloaded.
	defsWorkspace string
	// claimSession claims a new session while keeping the current claim until
	// commit runs (abort gives the new claim back), so /clear and the resume
	// picker can refuse before destroying anything and never strand either claim.
	claimSession func(id string) (commit, abort func(), err error)
}

var (
	oneShotDotStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("4")) // blue tool dot, matching the transcript
	oneShotNameStyle   = lipgloss.NewStyle().Bold(true)
	oneShotGutterStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("8")) // dim gutter + result
	oneShotArgsStyle   = lipgloss.NewStyle()                                 // header args match the label, as in the TUI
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
	if name == "Task" {
		return decorate(oneShotDotStyle.Render("●") + " " + oneShotNameStyle.Render(taskToolLabel(args)))
	}
	if name == "TodoWrite" {
		// No pinned panel out here, so the plan itself is the progress line.
		lines := append([]string{oneShotDotStyle.Render("●") + " " + oneShotNameStyle.Render("Update Todos")}, tui.RenderTodoLines(args)...)
		return decorate(strings.Join(lines, "\n"))
	}
	h := tui.ToolHeaderFor(name)
	label := oneShotNameStyle.Render(h.Label)
	if s := tui.SummarizeToolArgs(h.Arg, args); s != "" {
		label += oneShotArgsStyle.Render("(" + s + ")")
	}
	return decorate(oneShotDotStyle.Render("●") + " " + label)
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
func resolveResumeModel(userSetModel bool, resolved, sessionModel string) string {
	if !userSetModel && sessionModel != "" {
		return sessionModel
	}
	return resolved
}

// applyResumeModel re-applies the resolved model after ResumeLoadedSession has
// restored the session's recorded one, so an explicit -m wins; a no-op when they
// already match. Mirrors the daemon's resume path.
func applyResumeModel(ctx context.Context, agent *Agent, resolvedModel string) {
	if resolvedModel != "" && resolvedModel != agent.Model() {
		agent.SetModel(resolvedModel)
		agent.rebuildSystemPrompt(ctx)
	}
}

func runOneShot(ctx context.Context, rc runConfig) error {
	oneShotColor = term.IsTerminal(int(os.Stderr.Fd()))
	// User skills always load; repository skills use the same approved
	// definition workspace as agents and custom commands.
	slashName, slashArgs, isSlash := tui.SplitSlashInvocation(flagPrompt)
	var customCmds map[string]CustomCommand
	if isSlash {
		customCmds = LoadCustomCommands(ctx, rc.defsWorkspace)
	}
	skills, skillDiags := LoadSkillsWithDiagnostics(rc.defsWorkspace)
	applySavedDisabledSkills(skills)
	agentCfg := AgentConfig{
		Client:                 rc.client,
		Model:                  flagModel,
		Effort:                 flagEffort,
		Allocation:             flagAllocation,
		Workspace:              rc.workspace,
		Mode:                   rc.mode,
		AllowedTools:           rc.allowedTools,
		AddDirs:                flagAddDirs,
		SessionId:              rc.sessionId,
		CompactAt:              rc.compactAt,
		MaxTurnTokens:          rc.maxTurnTokens,
		MaxTurns:               rc.maxTurns,
		DisableTools:           flagNoTools,
		DisableSkillShell:      rc.disableSkillShell,
		CustomCommands:         customCmds,
		Skills:                 skills,
		SkillDiagnostics:       skillDiags,
		DefsWorkspace:          rc.defsWorkspace,
		MCPServers:             rc.mcpServers,
		MCPConfigPath:          MCPConfigPath(rc.workspace),
		AgentTypes:             agentTypes,
		MaxSubagentDepth:       rc.subagentDepth,
		DisableTask:            rc.disableSubagents,
		MaxConcurrentSubagents: rc.subagentConcurrency,
		SubagentMaxTurns:       rc.subagentMaxTurns,
		SubagentTimeoutMinutes: rc.subagentTimeoutMinutes,
		OnContent: func(chunk string) {
			// The model's answer is the result; it alone goes to stdout so
			// `pw code -p … > out` captures just the answer.
			if flagOutputFormat == "text" {
				fmt.Print(chunk)
			}
		},
		OnNotice: func(notice string) {
			// Retry/stop/auth notices are diagnostics, not answer text.
			if flagOutputFormat == "text" {
				fmt.Fprint(os.Stderr, notice)
			}
		},
		OnRetract: func(string) bool {
			// Text mode streams the answer straight to stdout, where a replayed
			// response would land twice; a buffered format prints once at the end.
			return flagOutputFormat != "text"
		},
		OnToolStart: func(name, args string) {
			// Tool progress is diagnostic — stderr, so it never pollutes the
			// piped result.
			if flagOutputFormat == "text" {
				fmt.Fprint(os.Stderr, "\n"+oneShotToolHeader(name, args)+"\n")
			}
		},
		OnToolEnd: func(name, args, result string, isError bool) {
			// TodoWrite's success result is a fixed acknowledgement and the plan
			// already printed, but a rejected call still has to surface.
			if flagOutputFormat == "text" && (isError || name != "TodoWrite") {
				fmt.Fprintln(os.Stderr, oneShotToolResult(name, args, result, isError))
			}
		},
	}
	applyMainAgentDef(&agentCfg)
	agent := NewAgent(agentCfg)
	agent.claimSession = rc.claimSession
	defer func() { _ = agent.Close(context.WithoutCancel(ctx)) }()

	// Attach before reviving subagents: children capture the root's engine at
	// construction, so a later attach leaves rehydrated children unhooked.
	hookEngine, hookWarns := newHookEngine(ctx, rc.workspace, agent)
	agent.AttachHooks(hookEngine)
	defer hookEngine.Shutdown(5 * time.Second)
	for _, w := range hookWarns {
		fmt.Fprintf(os.Stderr, "hooks: %s\n", w)
	}

	tui.SetToolHeaders(agent.tools.ToolHeaders())

	// Restore before prepending the system prompt: SetMessages replaces the whole history and the prompt is not persisted.
	if len(rc.resumeMessages) > 0 {
		agent.SetMessages(rc.resumeMessages, rc.resumeActivations)
	}
	// Seed the loaded header so the turn-end write reuses it rather than
	// re-reading the whole transcript from disk.
	if rc.resumeSession != nil {
		agent.SeedSessionHeader(rc.resumeSession)
		// Revive persisted children too: without this the task-id counter
		// restarts at zero, so a fresh spawn re-mints an old child's id and
		// appends an unrelated conversation into that child's transcript, and
		// the task_id follow-ups the transcript advertises cannot resolve.
		agent.rehydrateSubagents(ctx)
	}
	// One-shot has a single turn, so connect MCP servers synchronously — otherwise their tools wouldn't be ready in time.
	// No TUI here, so report failures to stderr.
	agent.ConnectMCP(ctx, func(server string, _, _ int, err error) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "MCP server %q failed: %v\n", server, err)
		}
	})
	if err := mainAgentToolMatchError(agent, false); err != nil {
		return err
	}
	// The suffix lives on the agent, not in a local concat: rebuilds (resume,
	// settings toggles) recompose from BuildSystemPrompt + systemPromptSuffix
	// and would otherwise silently strip the specialization.
	if mainAgentDef != nil {
		agent.systemPromptSuffix = specializationSuffix(mainAgentDef.Prompt)
	}
	agent.SetSystemPrompt(BuildSystemPrompt(ctx, rc.workspace, rc.mode, agent.planPathForPrompt(), agent.Tools(), agent.skillsSnapshot(), agent.ToolsEffectivelyDisabled()) + agent.systemPromptSuffix)

	startHooks(ctx, agent, rc.resumeSession, flagOutputFormat == "text")
	defer fireSessionEnd(ctx, agent, "other")

	// Resolve "/skill args" and "/custom-command args" invocations the same way
	// the interactive TUIs do. An unknown plausible command name is a command
	// error, matching interactive mode — automation must not silently receive a
	// model-invented answer for a skill that never ran. Slash-leading prose
	// ("/etc/passwd is...") still passes through.
	prompt := flagPrompt
	switch {
	case !isSlash:
	case agent.HasSlashPrompt(slashName):
		if err := agent.ValidateSlashPrompt(slashName, slashArgs); err != nil {
			return err
		}
		// Checked before resolving: ResolveSkill stages activation authority, and
		// a rejected stacked invocation must have no side effects.
		if next, _, ok := tui.SplitSlashInvocation(slashArgs); ok && agent.HasSlashPrompt(next) {
			return fmt.Errorf("stacking multiple skill or command invocations is not supported: /%s cannot be an argument to /%s; run them as separate prompts", next, slashName)
		}
		if p, ok := agent.ResolveSkill(ctx, slashName, slashArgs); ok {
			prompt = p
			if err := ctx.Err(); err != nil {
				return err
			}
		} else if p, ok := agent.ResolveCustomCommand(ctx, slashName, slashArgs); ok {
			prompt = p
		}
	case strings.HasPrefix(slashName, "mcp__"):
		// MCP connected synchronously above, so prompt commands work one-shot;
		// checked after user prompt commands, matching interactive dispatch.
		p, err := agent.ResolveMCPPrompt(ctx, slashName, slashArgs)
		if err != nil {
			return err
		}
		prompt = p
	case plausibleSlashName(slashName):
		if isReservedSlashName(slashName) {
			return fmt.Errorf("/%s is an interactive command; run it without --prompt", slashName)
		}
		if diagnostic, found := skillDiagnosticForName(skillDiags, slashName); found {
			return fmt.Errorf(
				"skill /%s is unavailable: %s (%s); fix the definition and retry",
				slashName, sanitizeMetadataText(diagnostic.Reason), sanitizeMetadataText(diagnostic.Path),
			)
		}
		return fmt.Errorf("unknown command /%s: no such skill or custom command in this workspace", slashName)
	}
	content, err := agent.RunTurn(ctx, prompt)
	var blocked promptBlockedError
	if errors.As(err, &blocked) {
		// A hook rejecting the prompt must not read as a successful empty
		// answer: emit the structured envelope, then exit non-zero.
		if flagOutputFormat == "json" {
			printJSONOutputBlocked(agent, blocked.reason)
		}
		return err
	}
	if err != nil {
		return err
	}

	if flagOutputFormat == "json" {
		printJSONOutput(agent, content)
	} else {
		// End the answer with a newline so piped output is line-clean, then
		// send the run metadata to stderr — it is not part of the result.
		if content != "" && !strings.HasSuffix(content, "\n") {
			fmt.Println()
		}
		fmt.Fprintf(os.Stderr, "\n%s\n", agent.Usage().StatusLine())
		fmt.Fprintf(os.Stderr, "Session: %s\n", rc.sessionId)
		fmt.Fprintf(os.Stderr, "Resume:  %s code -r %s -m %s\n", lib.ProgramName(), rc.sessionId, flagModel)
	}
	return nil
}

func runInteractive(ctx context.Context, rc runConfig) error {
	var prog *tea.Program

	customCmds := LoadCustomCommands(ctx, rc.defsWorkspace)
	skills, skillDiags := LoadSkillsWithDiagnostics(rc.defsWorkspace)
	applySavedDisabledSkills(skills)

	agentCfg := AgentConfig{
		Client:                 rc.client,
		Model:                  flagModel,
		Effort:                 flagEffort,
		Allocation:             flagAllocation,
		Workspace:              rc.workspace,
		Mode:                   rc.mode,
		AllowedTools:           rc.allowedTools,
		AddDirs:                flagAddDirs,
		SessionId:              rc.sessionId,
		CompactAt:              rc.compactAt,
		MaxTurnTokens:          rc.maxTurnTokens,
		MaxTurns:               rc.maxTurns,
		DisableTools:           flagNoTools,
		DisableSkillShell:      rc.disableSkillShell,
		CustomCommands:         customCmds,
		Skills:                 skills,
		SkillDiagnostics:       skillDiags,
		DefsWorkspace:          rc.defsWorkspace,
		MCPServers:             rc.mcpServers,
		MCPConfigPath:          MCPConfigPath(rc.workspace),
		AgentTypes:             agentTypes,
		MaxSubagentDepth:       rc.subagentDepth,
		DisableTask:            rc.disableSubagents,
		MaxConcurrentSubagents: rc.subagentConcurrency,
		SubagentMaxTurns:       rc.subagentMaxTurns,
		SubagentTimeoutMinutes: rc.subagentTimeoutMinutes,
	}
	applyMainAgentDef(&agentCfg)
	agent := NewAgent(agentCfg)
	agent.claimSession = rc.claimSession
	defer func() { _ = agent.Close(context.WithoutCancel(ctx)) }()

	if err := mainAgentToolMatchError(agent, true); err != nil {
		return err
	}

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
				agent.ApprovePathsFromCommand(command, reason)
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
		func(ctx context.Context, plan, path string) (tui.PlanDecision, error) {
			if prog == nil {
				return tui.PlanDecision{}, errors.New("interactive input not available")
			}
			ch := make(chan tui.PlanDecision, 1)
			prog.Send(tui.PlanRequestMsg{Plan: plan, Path: path, Response: ch})
			select {
			case decision := <-ch:
				return decision, nil
			case <-ctx.Done():
				return tui.PlanDecision{}, ctx.Err()
			}
		},
	)
	// Out-of-band UI sends go through one buffered forwarder rather than calling
	// prog.Send directly: prog.Send blocks on Bubble Tea's unbuffered channel, and
	// the caller is often a turn goroutine the event loop may be waiting on (a
	// slash command's WaitForTurn), so a direct blocking send deadlocks. A single
	// drainer also preserves emission order — subagent start/action/end must not
	// reorder, or a finished child stays pinned as "running". The buffer is large
	// enough that a healthy loop never fills it; a full buffer (loop wedged) drops
	// rather than blocks, since a lost progress event beats a deadlock.
	uiSendCh := make(chan any, 8192)
	agent.SetUISend(func(msg any) bool {
		select {
		case uiSendCh <- msg:
			return true
		default:
			return false
		}
	})

	// The suffix lives on the agent, not in a local concat: rebuilds (resume,
	// settings toggles) recompose from BuildSystemPrompt + systemPromptSuffix
	// and would otherwise silently strip the specialization.
	if mainAgentDef != nil {
		agent.systemPromptSuffix = specializationSuffix(mainAgentDef.Prompt)
	}
	agent.SetSystemPrompt(BuildSystemPrompt(ctx, rc.workspace, rc.mode, agent.planPathForPrompt(), agent.Tools(), agent.skillsSnapshot(), agent.ToolsEffectivelyDisabled()) + agent.systemPromptSuffix)

	hookEngine, hookWarns := newHookEngine(ctx, rc.workspace, agent)
	agent.AttachHooks(hookEngine)
	// The engine pointer is stable for the whole session; /hooks trust and
	// /hooks reload swap its config in place.
	defer func() { agent.Hooks().Shutdown(5 * time.Second) }()

	resumedHistory := false
	if rc.resumeSession != nil {
		// Reuse the header/messages run() already loaded rather than parsing the
		// transcript a second time; this also restores the model and rebuilds the
		// system prompt, which a bare SetMessages would lose.
		agent.ResumeLoadedSession(ctx, rc.resumeSession, rc.resumeMessages, rc.resumeActivations)
		// ResumeLoadedSession restored the session's recorded model; re-apply the
		// model this run resolved (an explicit -m outranks the recorded one),
		// mirroring the daemon's resume path.
		applyResumeModel(ctx, agent, flagModel)
		resumedHistory = true
	}

	// Render the banner once, both to print at startup and to re-show on /clear.
	var bannerBuf bytes.Buffer
	banner.Print(&bannerBuf, previewServiceName(), build.ReleaseVersion)
	if repoLine := gitRepoBanner(ctx, rc.workspace); repoLine != "" {
		fmt.Fprintln(&bannerBuf, repoLine)
	}
	for _, w := range hookWarns {
		fmt.Fprintf(&bannerBuf, "hooks: %s\n", w)
	}
	if notes := startHooks(ctx, agent, rc.resumeSession, false); len(notes) > 0 {
		for _, n := range notes {
			fmt.Fprintf(&bannerBuf, "hook: %s\n", n)
		}
	}
	bannerStr := strings.TrimRight(bannerBuf.String(), "\n")

	tui.SetToolHeaders(agent.tools.ToolHeaders())

	cfg := tui.Config{
		Ctx:           ctx,
		Client:        rc.client,
		Agent:         agent,
		Commands:      slashCommandInfos(customCmds, skills),
		ResumePicker:  rc.resumePicker,
		ResumeHistory: resumedHistory,
		Banner:        bannerStr,
		Workspace:     rc.workspace,
	}
	if planDir, err := PlanDir(); err == nil {
		cfg.PlanDir = planDir
	}
	if mainAgentDef != nil {
		cfg.InitialPrompt = mainAgentDef.InitialPrompt
	}

	// The alt-screen renderer seeds the banner into the transcript itself (via
	// cfg.Banner) rather than printing to stdout, which the alt-screen would wipe.
	m := tui.NewFullscreenModel(cfg)

	prog = tea.NewProgram(m, tea.WithContext(ctx))

	// Drain out-of-band UI sends in order onto the program. Exits when ctx is done
	// (prog.Send returns immediately once the program's context is cancelled).
	go func() {
		for {
			select {
			case msg := <-uiSendCh:
				prog.Send(msg)
			case <-ctx.Done():
				return
			}
		}
	}()

	// Connect MCP servers in the background (with retry) so startup isn't
	// blocked; each server's tools appear and its status is announced as it resolves.
	agent.ConnectMCPBackground(ctx, func(server string, toolCount, promptCount int, err error) {
		prog.Send(tui.MCPStatusMsg{Server: server, ToolCount: toolCount, PromptCount: promptCount, Err: err})
	})

	if _, err := prog.Run(); err != nil {
		fireSessionEnd(ctx, agent, "other")
		return err
	}
	fireSessionEnd(ctx, agent, "prompt_input_exit")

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

func printJSONOutput(agent *Agent, content string) {
	printJSONOutputEnvelope(agent, content, "")
}

func printJSONOutputBlocked(agent *Agent, reason string) {
	printJSONOutputEnvelope(agent, "", reason)
}

func printJSONOutputEnvelope(agent *Agent, content, blockedByHook string) {
	output := buildJSONOutput(agent, content, blockedByHook)
	data, _ := json.MarshalIndent(output, "", "  ")
	fmt.Println(string(data))
}

func buildJSONOutput(agent *Agent, content, blockedByHook string) JSONOutput {
	u := agent.Usage()
	activeRecords := agent.skillRuntime.ActiveRecords()
	activeSkills := make([]string, len(activeRecords))
	for i, record := range activeRecords {
		activeSkills[i] = record.Name
	}
	return JSONOutput{
		Message:         content,
		Model:           agent.Model(),
		SessionId:       agent.sessionId,
		Iterations:      agent.Iterations(),
		ActivatedSkills: activeSkills,
		Usage: JSONUsage{
			InputTokens:  u.TotalInputTokens,
			OutputTokens: u.TotalOutputTokens,
			TotalTokens:  u.TotalInputTokens + u.TotalOutputTokens,
		},
		Cost:          fmt.Sprintf("$%.4f", u.EstimateCost()),
		BlockedByHook: blockedByHook,
	}
}

// mainAgentToolMatchError reports a --agent definition whose tools list matched
// nothing, which would otherwise start a session with no tools at all. With
// mcpPending the servers have not connected yet, so a definition naming one of
// their tools is not yet known to be wrong.
func mainAgentToolMatchError(agent *Agent, mcpPending bool) error {
	if mainAgentDef == nil || len(mainAgentDef.Tools) == 0 || len(agent.Tools().Definitions()) > 0 {
		return nil
	}
	if mcpPending && slices.ContainsFunc(mainAgentDef.Tools, func(t string) bool { return strings.HasPrefix(t, "mcp__") }) {
		return nil
	}
	return fmt.Errorf("agent %q tools (%s) match no tools available in this session; fix the names in its definition", flagAgent, strings.Join(mainAgentDef.Tools, ", "))
}

// applyMainAgentDef narrows the main session's config to the --agent
// definition: its tool allow/deny lists and turn cap apply exactly as they
// would to a spawned child.
func applyMainAgentDef(cfg *AgentConfig) {
	if mainAgentDef == nil {
		return
	}
	cfg.OnlyTools = mainAgentDef.Tools
	cfg.DenyTools = mainAgentDef.Disallowed
	cfg.MaxTurns = mainAgentDef.MaxTurns
}

// clampToMainAgentDef narrows a restored permission mode with the main agent
// definition's ceiling, when one declares any; both resume paths answer to it.
func clampToMainAgentDef(mode permissions.Mode) permissions.Mode {
	if mainAgentDef == nil || mainAgentDef.PermissionMode == "" {
		return mode
	}
	requested, ok := permissions.ParseMode(mainAgentDef.PermissionMode)
	if !ok {
		return mode
	}
	return permissions.Clamp(requested, mode)
}
