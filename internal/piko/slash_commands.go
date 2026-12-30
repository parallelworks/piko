package piko

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// SlashCommand represents a built-in slash command.
type SlashCommand struct {
	Name        string
	Description string
	Usage       string
	Handler     func(ctx context.Context, agent *Agent, args string) (string, error)
	// Prompt makes the handler's output the turn's directive to the model
	// rather than text shown to the user, so a built-in can drive work the way
	// a skill does while keeping its name reserved.
	Prompt bool
	// Available withholds a command the environment turns off. The name stays
	// reserved either way, so a skill cannot step into the gap. A nil
	// Available means always on.
	Available func() bool
	// Aliases are other names that run the command, reserved like the name.
	Aliases []string
	// remote runs the command for a remote caller in place of Handler, and only once the caller owns the session.
	remote func(ctx context.Context, agent *Agent, args string) (string, error)
}

func (c SlashCommand) available() bool { return c.Available == nil || c.Available() }

// promptSlashCommand returns the built-in behind /name when that built-in
// produces a directive rather than display output.
func promptSlashCommand(name string) (SlashCommand, bool) {
	c, ok := SlashCommands()[name]
	if !ok || !c.Prompt || !c.available() {
		return SlashCommand{}, false
	}
	return c, true
}

// SlashCommands returns all registered slash commands, every backend's included.
func SlashCommands() map[string]SlashCommand {
	commands := map[string]SlashCommand{
		"loop": {
			Name:        "loop",
			Description: "Repeat a prompt on a fixed interval, or let the model pace itself",
			Usage:       "/loop [interval] [prompt]",
			Handler:     handleLoop,
			Prompt:      true,
			Available:   func() bool { return !env.CronDisabled() },
		},
		"help": {
			Name:        "help",
			Description: "Show available commands",
			Usage:       "/help",
			Handler:     handleHelp,
		},
		"status": {
			Name:        "status",
			Description: "Show session status",
			Usage:       "/status",
			Handler:     handleStatus,
		},
		"usage": {
			Name:        "usage",
			Description: "Show provider usage and reset times",
			Usage:       "/usage [refresh]",
			Handler:     handleUsage,
		},
		"retry": {
			Name:        "retry",
			Description: "Retry the current turn if your usage limit has reset",
			Usage:       "/retry",
			Handler:     handleRetryUsageLimit,
			remote:      handleRetryUsageLimit,
		},
		"recap": {
			Name:        "recap",
			Description: "Recap the session in a sentence or two",
			Usage:       "/recap",
			Handler:     handleRecap,
		},
		"cost": {
			Name:        "cost",
			Description: "Show token usage and estimated cost",
			Usage:       "/cost",
			Handler:     handleCost,
		},
		"model": {
			Name:        "model",
			Description: "Show or change the current model",
			Usage:       "/model [model-name]",
			Handler:     handleModel,
		},
		"effort": {
			Name:        "effort",
			Description: "Show or change the reasoning effort",
			Usage:       "/effort [level]",
			Handler:     handleEffort,
		},
		"autocompact": {
			Name:        "autocompact",
			Description: "Set the global context limit before auto-summarizing",
			Usage:       "/autocompact [auto|<tokens>]",
			Handler:     handleAutoCompact,
		},
		"allocation": {
			Name:        "allocation",
			Description: "Show or change the budget allocation (org providers only)",
			Usage:       "/allocation [allocation-name]",
			Handler:     handleAllocation,
		},
		"permissions": {
			Name:        "permissions",
			Description: "Manage allow, ask and deny tool permission rules",
			Usage:       "/permissions [add [allow|ask|deny] [user|project|local] <rule>|remove [allow|ask|deny] <rule|#>]",
			Handler:     handlePermissions,
		},
		"add-dir": {
			Name:        "add-dir",
			Description: "Let the file tools read, search and edit another directory for this session",
			Usage:       "/add-dir [--remember] [path]",
			Handler:     handleAddDir,
		},
		"plan": {
			Name:        "plan",
			Description: "Turn on plan mode, or show this session's plan",
			Usage:       "/plan [open|<description>]",
			Handler:     handlePlan,
		},
		"skills": {
			Name:        "skills",
			Description: "List, reload, enable, disable, and manage execution trust for skills",
			Usage:       "/skills [reload|disable|enable|trust|untrust <name>]",
			Handler:     handleSkills,
		},
		"mcp": {
			Name:        "mcp",
			Description: "Show MCP server connection status and tools",
			Usage:       "/mcp",
			Handler:     handleMCP,
		},
		"goal": {
			Name:        "goal",
			Description: "Keep working toward a condition, checked after every turn, until it is met",
			Usage:       "/goal [condition|edit|clear|pause|resume]",
			Handler:     handleGoal,
		},
		"tasks": {
			Name:        "tasks",
			Description: "List and manage the background commands the agent started",
			Usage:       "/tasks [id]",
			Handler:     handleTasks,
		},
		"clear": {
			Name:        "clear",
			Description: "Clear conversation and start fresh",
			Usage:       "/clear",
			Handler:     handleClear,
		},
		"compact": {
			Name:        "compact",
			Description: "Manually compact conversation history, optionally focusing the summary",
			Usage:       "/compact [focus]",
			Handler:     handleCompact,
		},
		"diff": {
			Name:        "diff",
			Description: "View the changes this session and each turn made, and uncommitted changes",
			Usage:       "/diff",
			Handler:     handleDiff,
		},
		"version": {
			Name:        "version",
			Description: "Show CLI version",
			Usage:       "/version",
			Handler:     handleVersion,
		},
		"upgrade": {
			Name:        "upgrade",
			Description: "Install the platform's newest pw on this computer",
			Usage:       "/upgrade",
			Handler:     handleUpgradeOutsideTheDaemon,
		},
		"branch": {
			Name:        "branch",
			Description: "Copy this conversation into a new session and switch to it",
			Usage:       "/branch",
			Handler:     handleBranch,
		},
		"fork": {
			Name:        "fork",
			Description: "Continue a copy of this conversation in a new background session while you stay here",
			Usage:       "/fork [prompt]",
			Handler:     handleFork,
		},
		"subtask": {
			Name:        "subtask",
			Description: "Give a subagent a task along with this whole conversation; its result returns here",
			Usage:       "/subtask <task>",
			Handler:     handleSubtask,
		},
		"agents": {
			Name:        "agents",
			Description: "Browse every agent session on this machine",
			Usage:       "/agents",
			Handler:     handleAgents,
		},
		"resume": {
			Name:        "resume",
			Description: "Resume a previous session from a picker",
			Usage:       "/resume",
			Handler:     handleResume,
		},
		"archive": {
			Name:        "archive",
			Description: "Archive this session; it can be restored later",
			Usage:       "/archive",
			Handler:     handleArchive,
		},
		"approve": {
			Name:        "approve",
			Description: "Approve one retry of a recent auto-review denial",
			Usage:       "/approve",
			Handler:     handleApprove,
		},
		"rewind": {
			Name:        "rewind",
			Description: "Restore code or conversation to an earlier prompt or switch to a saved timeline",
			Usage:       "/rewind",
			Handler:     handleRewind,
		},
		"rename": {
			Name:        "rename",
			Description: "Rename the current session; with no name, one is generated",
			Usage:       "/rename [name]",
			Handler:     handleRename,
		},
		"settings": {
			Name:        "settings",
			Description: "Change piko settings",
			Usage:       "/settings",
			Handler:     handleSettings,
		},
		"hooks": {
			Name:        "hooks",
			Description: "Browse configured lifecycle hooks; trust enables project hooks, reload re-reads settings",
			Usage:       "/hooks [trust|reload]",
			Handler:     handleHooks,
		},
		"auth": {
			Name:        "auth",
			Description: "Sign in again from the terminal running piko",
			Usage:       "/auth",
			Handler:     handleAuth,
		},
		"web": {
			Name:        "web",
			Description: "Get a link to continue this session in the web app",
			Usage:       "/web",
			Handler:     handleWeb,
		},
		"remote-control": {
			Name:        "remote-control",
			Description: "Let this session be viewed and driven from the web app; setup sets up the machine for it",
			Usage:       "/remote-control [on|off|status|setup]",
			Handler:     handleRemote,
			Aliases:     []string{"rc"},
		},
	}
	for _, b := range registeredBackends[commandBackend]() {
		for _, c := range b.slashCommands() {
			commands[c.Name] = c
		}
	}
	return commands
}

// builtinIndex is built lazily because SlashCommands' handlers reach back to it.
var (
	builtinIndexOnce sync.Once
	builtinIndex     map[string]string
)

// builtinName returns the built-in that name or one of its aliases names.
func builtinName(name string) (string, bool) {
	builtinIndexOnce.Do(func() {
		builtinIndex = map[string]string{}
		for canonical, c := range SlashCommands() {
			builtinIndex[canonical] = canonical
			for _, alias := range c.Aliases {
				builtinIndex[alias] = canonical
			}
		}
	})
	canonical, ok := builtinIndex[name]
	return canonical, ok
}

// canonicalSlashName returns the built-in an alias names, or name unchanged.
func canonicalSlashName(name string) string {
	if canonical, ok := builtinName(name); ok {
		return canonical
	}
	return name
}

// handleHooks answers /hooks trust|reload plus the text listing for
// non-interactive runs; the TUI intercepts bare /hooks to open the browser.
func handleHooks(_ context.Context, agent *Agent, args string) (string, error) {
	engine := agent.Hooks()
	if engine == nil {
		return "Hooks are not initialized for this session.", nil
	}
	switch strings.TrimSpace(args) {
	case "trust":
		return handleHooksTrust(agent)
	case "reload":
		return handleHooksReload(agent)
	}

	bindings := engine.Bindings()
	byEvent := make(map[hooks.Event][]hooks.BindingInfo, len(bindings))
	for _, b := range bindings {
		byEvent[b.Event] = append(byEvent[b.Event], b)
	}

	var b strings.Builder
	b.WriteString("Hooks are configured in ~/.config/pw/code.json and the workspace's .agents/settings.json and the repository's .agents/settings.local.json. Settings edits take effect after /hooks reload or on the next run.\n\n")
	if engine.Disabled() {
		b.WriteString("⚠ All hooks are DISABLED (disableAllHooks is set in your user settings); the hooks listed below do not run.\n\n")
	}
	for _, spec := range hooks.Specs {
		entries := byEvent[spec.Name]
		if len(entries) == 0 && !spec.Dormant {
			continue
		}
		b.WriteString(string(spec.Name))
		if spec.Dormant {
			fmt.Fprintf(&b, " — dormant: %s", spec.DormantNote)
		}
		b.WriteString("\n")
		for i, e := range entries {
			matcher := e.Matcher
			if matcher == "" {
				matcher = "*"
			}
			fmt.Fprintf(&b, "  %d. [%s] %s (%s", i+1, matcher, e.Display, e.Type)
			if e.Timeout > 0 {
				fmt.Fprintf(&b, ", %gs", e.Timeout)
			}
			fmt.Fprintf(&b, ")  %s\n", e.Source)
		}
	}
	if len(bindings) == 0 {
		b.WriteString("\nNo hooks configured.\n")
	}
	layers := config.Now(agent.cwd()).HookLayers()
	if pending := hooks.UntrustedProjectBindings(agent.cwd(), agent.workspace, layers); len(pending) > 0 {
		b.WriteString("\nUntrusted project hooks (NOT running):\n")
		for _, e := range pending {
			matcher := e.Matcher
			if matcher == "" {
				matcher = "*"
			}
			fmt.Fprintf(&b, "  %s [%s] %s (%s)  %s\n", e.Event, matcher, e.Display, e.Type, e.Source)
		}
		b.WriteString("Review the files above, then run /hooks trust to enable them.\n")
		agent.noteReviewedHooks(hooks.ProjectFingerprint(layers))
	}
	if activity := engine.Activity(); len(activity) > 0 {
		b.WriteString("\nRecent hook activity:\n")
		for _, line := range activity {
			fmt.Fprintf(&b, "  %s\n", line)
		}
	}
	b.WriteString("\nNotes: FileChanged fires only for pw's own WriteFile/EditFile edits (no file watching); ConfigChange sources are model, permission_mode, and allowlist; tool_response is the tool's text output (truncated to 50KB), not a structured object.\n")
	return strings.TrimRight(b.String(), "\n"), nil
}

// HookStatus builds the /hooks snapshot and records the reviewed fingerprint, which gates /hooks trust to this config.
func (a *Agent) HookStatus() serverapi.HooksStatus {
	engine := a.Hooks()
	if engine == nil {
		return serverapi.HooksStatus{}
	}
	status := serverapi.HooksStatus{Available: true, Disabled: engine.Disabled(), Activity: engine.Activity()}

	byEvent := make(map[hooks.Event][]serverapi.HookMatcher)
	add := func(b hooks.BindingInfo, untrusted bool) {
		matcher := b.Matcher
		if matcher == "" {
			matcher = "*"
		}
		info := serverapi.HookInfo{Display: b.Display, Type: b.Type, Timeout: b.Timeout, Source: b.Source, Untrusted: untrusted}
		groups := byEvent[b.Event]
		for i := range groups {
			if groups[i].Matcher == matcher {
				groups[i].Hooks = append(groups[i].Hooks, info)
				return
			}
		}
		byEvent[b.Event] = append(groups, serverapi.HookMatcher{Matcher: matcher, Hooks: []serverapi.HookInfo{info}})
	}
	for _, b := range engine.Bindings() {
		add(b, false)
	}
	layers := config.Now(a.cwd()).HookLayers()
	if pending := hooks.UntrustedProjectBindings(a.cwd(), a.workspace, layers); len(pending) > 0 {
		for _, b := range pending {
			add(b, true)
		}
		status.HasUntrusted = true
		a.noteReviewedHooks(hooks.ProjectFingerprint(layers))
	}
	for _, spec := range hooks.Specs {
		status.Events = append(status.Events, serverapi.HookEvent{
			Name:         string(spec.Name),
			Description:  spec.Description,
			MatcherField: spec.MatcherField,
			Dormant:      spec.Dormant,
			DormantNote:  spec.DormantNote,
			Matchers:     byEvent[spec.Name],
		})
	}
	return status
}

// handleHooksTrust trusts the reviewed project-hook fingerprint and swaps in
// the config. It refuses anything not reviewed via /hooks this session: the
// settings file is agent-writable, so a prompt-injected edit could otherwise
// slip in between review and approval.
func handleHooksTrust(agent *Agent) (string, error) {
	fp := hooks.ProjectFingerprint(config.Now(agent.cwd()).HookLayers())
	if fp == "" {
		return "No project hooks found in this workspace.", nil
	}
	if fp == hooks.UnmarshalableFingerprint {
		return "Project hooks could not be fingerprinted; not trusting them.", nil
	}
	// Already-trusted hooks need no re-review: reviewedHooksFp is only set when
	// /hooks surfaces pending untrusted hooks, so a fresh session over an
	// already-trusted workspace would otherwise falsely report a change.
	if fp == hooks.TrustedFingerprint(agent.cwd()) {
		return "Project hooks are already trusted for this workspace.", nil
	}
	if !agent.reviewedHooks(fp) {
		return "Project hooks changed since you last reviewed them (or were not reviewed in this session).\nRun /hooks to review the current config, then /hooks trust.", nil
	}
	if err := hooks.SaveTrustedFingerprint(agent.cwd(), fp); err != nil {
		return "", err
	}
	cfg, warns := loadHookConfig(config.Now(agent.cwd()), agent.workspace)
	agent.Hooks().ReplaceConfig(cfg)
	var b strings.Builder
	b.WriteString("Project hooks trusted for this workspace and enabled.")
	for _, w := range warns {
		fmt.Fprintf(&b, "\nhooks: %s", w)
	}
	return b.String(), nil
}

// handleHooksReload re-reads the hook config from settings mid-session.
// Project-hook trust gating still applies, so an edited project hook stays
// inert until re-trusted.
func handleHooksReload(agent *Agent) (string, error) {
	cfg, warns := loadHookConfig(config.Now(agent.cwd()), agent.workspace)
	agent.Hooks().ReplaceConfig(cfg)
	var b strings.Builder
	b.WriteString("Hooks reloaded from settings.")
	for _, w := range warns {
		fmt.Fprintf(&b, "\nhooks: %s", w)
	}
	return b.String(), nil
}

// handleSettings is a placeholder; the interactive TUI intercepts /settings to
// open the settings menu before this handler is reached.
func handleSettings(_ context.Context, _ *Agent, _ string) (string, error) {
	return "Run /settings in interactive mode to change settings.", nil
}

// handleAgents is a placeholder; the interactive TUI intercepts /agents to open
// the agents list before this handler is reached.
func handleAgents(_ context.Context, _ *Agent, _ string) (string, error) {
	return "Run /agents in interactive mode to browse sessions.", nil
}

// handleResume is a placeholder; the interactive TUI intercepts /resume to open
// the session picker before this handler is reached.
func handleResume(_ context.Context, _ *Agent, _ string) (string, error) {
	return "Run /resume in interactive mode to choose a session.", nil
}

func handleArchive(_ context.Context, _ *Agent, _ string) (string, error) {
	return "Run /archive in interactive mode to archive this session.", nil
}

func handleApprove(_ context.Context, _ *Agent, _ string) (string, error) {
	return "Run /approve in interactive mode to choose a denied action.", nil
}

func handleRewind(_ context.Context, _ *Agent, _ string) (string, error) {
	return "Run /rewind in interactive mode to choose a checkpoint.", nil
}

// handlePlan names where /plan lives. It is registered for the palette and for
// reservation; running it needs the session, which alone can
// move the mode, answer with the plan, open an editor, or start the turn.
func handlePlan(_ context.Context, _ *Agent, _ string) (string, error) {
	return "", errors.New("/plan has its own route; POST /v1/sessions/{id}/plan")
}

func handleBranch(_ context.Context, _ *Agent, _ string) (string, error) {
	return "Run /branch in interactive mode to switch to a copy of this session.", nil
}

// handleFork names where /fork runs: copying needs the daemon, which alone can
// hold the session's turns off and start the copy.
func handleFork(_ context.Context, _ *Agent, _ string) (string, error) {
	return "", errors.New("/fork runs on the session's daemon; POST /v1/sessions/{id}/fork")
}

func handleSubtask(ctx context.Context, agent *Agent, args string) (string, error) {
	// A subtask is a session-level act on the main conversation. From a child
	// window "this conversation" would mean the child's — which cannot fork
	// (depth would run it inline on the UI goroutine) — so refuse with
	// guidance rather than silently forking something the user isn't looking
	// at.
	if agent.depth > 0 {
		return "/subtask works from the main session: press ↓, select main, then /subtask. To delegate from here, just prompt this agent directly.", nil
	}
	if strings.TrimSpace(args) == "" {
		return "Usage: /subtask <task>: spawns a subagent that starts with this conversation's full history.", nil
	}
	id := mintSubagentId()
	out, backgrounded, err := agent.runSubagent(ctx, SubagentRequest{
		ID:          id,
		Description: textutil.Clip(args, 40),
		Prompt:      args,
		Type:        "fork",
		Background:  true,
		FromUser:    true,
	})
	if err != nil {
		return "", err
	}
	if !backgrounded {
		return out, nil
	}
	return fmt.Sprintf("⑂ forked into background subagent %s\n"+
		"it starts with a copy of this conversation so far\n"+
		"it runs in %s, the same working tree as this session\n"+
		"check on it: ↓ opens the agent switcher · its result comes back here; pass %s as task_id to follow up", id, agent.workspace, id), nil
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func handleWeb(_ context.Context, _ *Agent, _ string) (string, error) {
	return "Run /web in the piko terminal to get a link to this session.", nil
}

func handleRemote(_ context.Context, agent *Agent, args string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(args)) {
	case "", "on":
		agent.SetRemoteControl(true)
	case "off":
		agent.SetRemoteControl(false)
	case "status":
	case "setup":
		return "", problems.CommandUnavailable.New(msgRemoteSetupInTerminal)
	default:
		return "", errors.New("usage: /remote-control [on|off|status|setup]")
	}
	return agent.RemoteControlStatus().Message(agent.PermissionModeString()), nil
}

const (
	msgAuthInTerminal        = "/auth signs in from the terminal running piko; run /auth there, or pw auth on that machine"
	msgRemoteSetupInTerminal = "/rc setup asks its questions in piko in a terminal on the machine; run it there"
)

// handleAuth answers clients that reach /auth through the daemon; the terminal client signs in itself and never dispatches it.
func handleAuth(context.Context, *Agent, string) (string, error) {
	return "", problems.CommandUnavailable.New(msgAuthInTerminal)
}

func handleRename(ctx context.Context, agent *Agent, args string) (string, error) {
	name := strings.TrimSpace(args)
	if name == "" {
		generated, err := agent.GenerateSessionName(ctx)
		if errors.Is(err, ErrNoConversationToName) {
			return "Nothing to name yet. Usage: /rename <name>", nil
		}
		if err != nil {
			return "", err
		}
		return agent.announce(fmt.Sprintf("Session renamed to %q", generated)), nil
	}
	if err := agent.RenameSession(name); err != nil {
		return "", err
	}
	return agent.announce(fmt.Sprintf("Session renamed to %q", name)), nil
}

func handleHelp(_ context.Context, _ *Agent, _ string) (string, error) {
	cmds := SlashCommands()
	names := make([]string, 0, len(cmds))
	labels := make(map[string]string, len(cmds))
	width := 0
	for name, cmd := range cmds {
		if !cmd.available() {
			continue
		}
		names = append(names, name)
		labels[name] = serverapi.SlashCommand{Name: cmd.Name, Usage: cmd.Usage, Aliases: cmd.Aliases}.Label()
		width = max(width, len(labels[name]))
	}
	sort.Strings(names)

	var b strings.Builder
	b.WriteString("Available commands:\n\n")
	for _, name := range names {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, labels[name], cmds[name].Description)
	}
	b.WriteString("\nType / to also see skills, custom commands, and MCP prompts.\n")
	return b.String(), nil
}

// handleUpgradeOutsideTheDaemon answers /upgrade where no daemon hosts the session; the daemon runs it itself (liveSession.runCommand).
func handleUpgradeOutsideTheDaemon(context.Context, *Agent, string) (string, error) {
	return "", problems.CommandUnavailable.Newf("/upgrade runs in piko's background service; run `%s upgrade` instead", host.Current().ProgramName())
}

func handleStatus(ctx context.Context, agent *Agent, _ string) (string, error) {
	report := statusReport(ctx, agent)
	if answer := commandAnswer(ctx); answer != nil {
		answer.ShellSandboxDefault, answer.Status = describeShellSandbox(report.Sandbox), &report
	}
	return formatStatus(report), nil
}

func statusReport(ctx context.Context, agent *Agent) serverapi.StatusReport {
	root := agent.subagentRoot()
	r := serverapi.StatusReport{
		Version:            runningPw().release,
		Name:               agent.SessionLabel(),
		Session:            agent.SessionId(),
		Workspace:          agent.workspace,
		RemoteControl:      agent.RemoteControl(),
		Model:              agent.Model(),
		Effort:             agent.Effort(),
		Allocation:         agent.EffectiveAllocation(),
		MCPServers:         mcpServerCounts(root.MCPServers()),
		PermissionMode:     agent.PermissionModeString(),
		Messages:           agent.MessageCount(),
		Usage:              agent.usageReport(),
		BackgroundCommands: root.shellTasks.Running(),
		Sandbox:            agent.shellSandboxDefault(ctx),
	}
	if r.Session != "" {
		if path, err := sessionFilePath(r.Session); err == nil {
			r.Transcript = path
		}
	}
	if client := agent.currentClient(); client != nil {
		r.Platform = client.PlatformHost()
	}
	commandBackendFor(r.Model).addStatus(agent, &r)
	if effective, active := agent.EffectiveEffort(); active && r.Effort != "" {
		r.EffortApplied = effective
	}
	return r
}

func formatStatus(r serverapi.StatusReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Version:     %s\n", r.Version)
	if r.Name != "" {
		fmt.Fprintf(&b, "Name:        %s\n", r.Name)
	}
	if r.Session != "" {
		fmt.Fprintf(&b, "Session:     %s\n", r.Session)
		if r.Transcript != "" {
			fmt.Fprintf(&b, "Transcript:  %s\n", r.Transcript)
		}
	}
	fmt.Fprintf(&b, "Workspace:   %s\n", r.Workspace)
	if r.Platform != "" {
		fmt.Fprintf(&b, "Platform:    %s\n", r.Platform)
	}
	fmt.Fprintf(&b, "Remote:      %s\n", onOff(r.RemoteControl))

	fmt.Fprintf(&b, "\nModel:       %s\n", r.Model)
	for _, line := range commandBackendFor(r.Model).statusLines(r) {
		fmt.Fprintln(&b, line)
	}
	switch {
	case r.Effort == "":
	case r.EffortApplied == "":
		fmt.Fprintf(&b, "Effort:      %s (not applied by this model)\n", r.Effort)
	case r.EffortApplied != r.Effort:
		fmt.Fprintf(&b, "Effort:      %s (applied as %s)\n", r.Effort, r.EffortApplied)
	default:
		fmt.Fprintf(&b, "Effort:      %s\n", r.Effort)
	}
	if r.Allocation != "" {
		fmt.Fprintf(&b, "Allocation:  %s\n", r.Allocation)
	}
	if servers := mcpServerSummary(r.MCPServers); servers != "" {
		fmt.Fprintf(&b, "MCP servers: %s · /mcp\n", servers)
	}
	fmt.Fprintf(&b, "Permissions: %s\n", r.PermissionMode)
	fmt.Fprintln(&b, serverapi.ShellSandboxStatusLabel+describeShellSandbox(r.Sandbox))

	fmt.Fprintf(&b, "\nMessages:    %d\n", r.Messages)
	fmt.Fprintf(&b, "Context:     %s\n", contextLine(r.Usage))
	fmt.Fprintf(&b, "Tokens:      %s\n", tokensLine(r.Usage))
	if r.BackgroundCommands > 0 {
		fmt.Fprintf(&b, "Background:  %d running command(s), /tasks to manage\n", r.BackgroundCommands)
	}
	return b.String()
}

func mcpServerCounts(servers []serverapi.MCPServer) serverapi.MCPServerCounts {
	var c serverapi.MCPServerCounts
	for _, s := range servers {
		switch {
		case s.Connected:
			c.Connected++
		case s.Disabled:
			c.Disabled++
		case s.Err != "":
			c.Failed++
		default:
			c.Connecting++
		}
	}
	return c
}

// mcpServerSummary counts the servers in each state, empty when none are configured.
func mcpServerSummary(c serverapi.MCPServerCounts) string {
	var parts []string
	for _, n := range []struct {
		n     int
		state string
	}{{c.Connected, "connected"}, {c.Connecting, "connecting"}, {c.Disabled, "disabled"}, {c.Failed, "failed"}} {
		if n.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n.n, n.state))
		}
	}
	return strings.Join(parts, ", ")
}

func handleTasks(_ context.Context, agent *Agent, _ string) (string, error) {
	tasks := agent.subagentRoot().shellTasks.List()
	if len(tasks) == 0 {
		return "No background commands in this session.", nil
	}
	var b strings.Builder
	b.WriteString("Background commands:\n")
	for _, t := range tasks {
		status, exitCode := t.snapshot()
		switch status {
		case shellRunning:
			fmt.Fprintf(&b, "  • %s (running for %s): %s\n", t.id, time.Since(t.started).Round(time.Second), shellDisplayLabel(t.command, 80))
		case shellKilled:
			fmt.Fprintf(&b, "  • %s (killed): %s\n", t.id, shellDisplayLabel(t.command, 80))
		default:
			fmt.Fprintf(&b, "  • %s (exited with code %d): %s\n", t.id, exitCode, shellDisplayLabel(t.command, 80))
		}
	}
	return b.String(), nil
}

func handleMCP(_ context.Context, agent *Agent, _ string) (string, error) {
	servers := agent.MCPServers()
	if len(servers) == 0 {
		return "No MCP servers configured.", nil
	}
	var b strings.Builder
	b.WriteString("MCP servers:\n")
	for _, s := range servers {
		switch {
		case s.Connected:
			fmt.Fprintf(&b, "  ✓ %s — connected (%d tools)\n", s.Name, len(s.Tools))
			for _, t := range s.Tools {
				fmt.Fprintf(&b, "      • %s\n", t.FullName)
			}
		case s.Err != "":
			fmt.Fprintf(&b, "  ✗ %s — failed: %s\n", s.Name, s.Err)
		default:
			fmt.Fprintf(&b, "  … %s — connecting\n", s.Name)
		}
	}
	return b.String(), nil
}

func handleCost(ctx context.Context, agent *Agent, _ string) (string, error) {
	report := agent.usageReport()
	if answer := commandAnswer(ctx); answer != nil {
		answer.Cost = &report
	}
	return usageSummary(report), nil
}

// providerLimitName is the provider's own name for a limit, read from its ID.
func providerLimitName(limit parallelworks.AiProviderUsageLimit) string {
	label := strings.TrimSpace(strings.NewReplacer("_", " ", "-", " ").Replace(limit.ID))
	if label == "" {
		return "Limit"
	}
	return strings.ToUpper(label[:1]) + label[1:]
}

func providerUsageWindowLabel(limit parallelworks.AiProviderUsageLimit) string {
	if limit.WindowMinutes == nil {
		return providerLimitName(limit)
	}
	windowMinutes := *limit.WindowMinutes
	switch windowMinutes {
	case 300:
		return "5-hour limit"
	case 10080:
		return "Weekly limit"
	case 0:
		return "Limit"
	}
	if windowMinutes%1440 == 0 {
		return fmt.Sprintf("%d-day limit", windowMinutes/1440)
	}
	if windowMinutes%60 == 0 {
		return fmt.Sprintf("%d-hour limit", windowMinutes/60)
	}
	return fmt.Sprintf("%d-minute limit", windowMinutes)
}

func providerUsageBar(usedPercent float64) string {
	const width = 20
	used := min(max(usedPercent, 0), 100)
	filled := int(math.Round(used / 100 * width))
	return "[" + strings.Repeat("█", filled) + strings.Repeat("░", width-filled) + "]"
}

func formatProviderUsage(usage *parallelworks.AiProviderUsage, now time.Time) string {
	return formatProviderUsageWithLabels(usage, nil, relativeReset(now))
}

// relativeReset dates a reset as the /claude-code panel does, for an answer read now.
func relativeReset(now time.Time) func(time.Time) string {
	return func(reset time.Time) string {
		return "Resets " + serverapi.FormatUsageReset(reset, now)
	}
}

// absoluteReset dates a reset for text kept past the moment it was written.
func absoluteReset(loc *time.Location) func(time.Time) string {
	return func(reset time.Time) string {
		return "Resets " + reset.In(loc).Format("Jan 2, 2006 at 3:04 PM MST")
	}
}

func formatProviderUsageWithLabels(usage *parallelworks.AiProviderUsage, labels map[string]string, resets func(time.Time) string) string {
	var b strings.Builder
	b.WriteString("Provider usage")
	if usage.Plan != nil && *usage.Plan != "" {
		fmt.Fprintf(&b, " (%s plan)", *usage.Plan)
	}
	b.WriteString("\n")

	for _, limit := range usage.Limits {
		fmt.Fprintf(&b, "\n%s\n", cmp.Or(labels[limit.ID], providerUsageWindowLabel(limit)))
		switch {
		case limit.UsedPercent != nil:
			used := min(max(*limit.UsedPercent, 0), 100)
			fmt.Fprintf(&b, "  %s %.1f%% used\n", providerUsageBar(used), used)
		case limit.Used != nil && limit.Limit != nil:
			fmt.Fprintf(&b, "  %s / %s used\n", formatProviderUsageValue(*limit.Used, limit.Unit), formatProviderUsageValue(*limit.Limit, limit.Unit))
		case limit.Remaining != nil:
			fmt.Fprintf(&b, "  %s remaining\n", formatProviderUsageValue(*limit.Remaining, limit.Unit))
		case limit.Used != nil:
			fmt.Fprintf(&b, "  %s used\n", formatProviderUsageValue(*limit.Used, limit.Unit))
		}
		if limit.ResetsAt != nil {
			fmt.Fprintf(&b, "  %s\n", resets(*limit.ResetsAt))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatProviderUsageValue(value float64, unit *string) string {
	formatted := strconv.FormatFloat(value, 'f', -1, 64)
	if unit == nil || *unit == "" {
		return formatted
	}
	return formatted + " " + *unit
}

func handleRecap(ctx context.Context, agent *Agent, _ string) (string, error) {
	conversation := agent.snapshotMessages()
	if !slices.ContainsFunc(conversation, hasRecapContent) {
		return "Nothing to recap yet. Send a message first.", nil
	}
	recap, err := agent.generateRecap(ctx, conversation)
	if err == nil && recap == "" {
		err = errors.New("the model wrote no recap")
	}
	return recap, err
}

func handleRetryUsageLimit(_ context.Context, agent *Agent, args string) (string, error) {
	if strings.TrimSpace(args) != "" {
		return "Usage: /retry", nil
	}
	cancel := agent.retryUsageLimit.Swap(nil)
	if cancel == nil {
		return "", problems.CommandUnavailable.New("This turn isn't waiting for a usage limit to reset.")
	}
	(*cancel)()
	return "", nil
}

func handleUsage(ctx context.Context, agent *Agent, args string) (string, error) {
	args = strings.TrimSpace(args)
	if args != "" && args != "refresh" {
		return "Usage: /usage [refresh]", nil
	}
	return commandBackendFor(agent.Model()).usage(ctx, agent, args == "refresh")
}

func (nativeBackend) usage(ctx context.Context, agent *Agent, _ bool) (string, error) {
	answer := commandAnswer(ctx)
	target, ok := agent.providerUsageTarget(ctx)
	if !ok {
		if answer != nil {
			answer.Usage = &serverapi.ProviderUsage{Limits: []serverapi.UsageLimit{}}
		}
		return "This model's provider doesn't report usage.", nil
	}
	// Not the process's organization: the session may hold its own credential, from another one.
	client := agent.currentClient()
	organization, err := client.GetWhoamiOrganization(ctx)
	if err != nil {
		return "", err
	}
	var usage *parallelworks.AiProviderUsage
	if target.owner == "" {
		usage, err = client.GetOrgAiProviderUsage(ctx, *organization, target.name)
	} else {
		usage, err = client.GetAiProviderUsage(ctx, *organization, target.owner, target.name)
	}
	if err != nil {
		return "", err
	}
	if answer != nil {
		answer.Usage = &serverapi.ProviderUsage{
			Provider:  target.name,
			FetchedAt: usage.ObservedAt,
			Limits:    usageLimits(usage, nil),
		}
		if usage.Plan != nil {
			answer.Usage.Plan = *usage.Plan
		}
	}
	return formatProviderUsage(usage, time.Now()), nil
}

func handleModel(ctx context.Context, agent *Agent, args string) (string, error) {
	args = serverapi.BesideModel(agent.Model(), args)
	if err := requireOfferedModel(ctx, agent.currentClient(), args, agent.nextAntigravityAccount()); err != nil {
		return "", err
	}
	if args == "" {
		return fmt.Sprintf("Current model: %s\nUsage: /model owner:provider/model-name", agent.modelName(agent.Model())), nil
	}
	if !strings.Contains(args, "/") {
		return "Invalid model format. Expected 'owner:provider/model-name'", nil
	}
	if err := validateEndpointModel(args); err != nil {
		return "", err
	}
	if err := refuseClaudeCodeDefault(args, agent.Model()); err != nil {
		return "", err
	}
	// Switching back to the running model mid-turn has to replace the one held for the turn's end.
	if args == agent.Model() && args == agent.nextModel() {
		return fmt.Sprintf("Already using model: %s", agent.modelName(args)), nil
	}
	held := agent.changeTurnSettings(serverapi.SessionSettingsPatch{Model: &args})
	return agent.announce(agent.turnSettingNotice(fmt.Sprintf("Model changed to: %s", agent.modelName(args)), held, args, agent.Model())), nil
}

// handleEffort applies an inline `/effort <level>`; the interactive TUI
// intercepts a bare /effort to open the slider before this handler is reached.
func handleEffort(_ context.Context, agent *Agent, args string) (string, error) {
	if strings.TrimSpace(args) == "" {
		return fmt.Sprintf("Current effort: %s\nUsage: /effort <%s>", agent.Effort(), strings.Join(serverapi.EffortLevels(), "|")), nil
	}
	level, ok := serverapi.ParseEffort(args)
	if !ok {
		return fmt.Sprintf("Invalid effort level. Expected one of: %s.", strings.Join(serverapi.EffortLevels(), ", ")), nil
	}
	// Said for the model the change lands on, which a mid-turn /model may have held.
	runsAs := serverapi.EffortRunsAs(level, agent.effortsFor(agent.nextModel()))
	same := level == agent.Effort() && level == agent.nextEffort()
	// Applied even unchanged, as the command also saves the level for new sessions.
	held := agent.changeTurnSettings(serverapi.SessionSettingsPatch{Effort: &level, PersistEffort: true})
	if same {
		return "Already using effort: " + level + runsAs, nil
	}
	return agent.announce(agent.turnSettingNotice("Effort set to "+level+runsAs, held, level, agent.Effort())), nil
}

const autoCompactExplanation = "This global setting applies across models and future sessions. Auto-compact summarizes the conversation when context usage approaches this limit.\n" +
	"If the current model's context window is smaller than this setting, the model's window is the limit. Running subagents keep their existing limit; new subagents inherit changes.\n" +
	"The auto setting uses each model's own context window.\n" +
	"Usage: /autocompact [auto|<tokens>]"

func handleAutoCompact(ctx context.Context, agent *Agent, args string) (string, error) {
	agent.ensureModelMetadata(ctx)
	window := agent.platformContextWindow()
	if strings.TrimSpace(args) == "" {
		current := "auto"
		if n := agent.AutoCompactWindow(); n > 0 {
			current = formatTokens(n) + " tokens (from settings)"
			if window > 0 && n > window {
				current += " · capped to " + formatTokens(window) + " by model"
			}
		}
		return "Auto-compact window: " + current + "\n" + autoCompactExplanation, nil
	}
	n, ok := parseAutoCompactWindow(args)
	if !ok {
		return fmt.Sprintf("Couldn't parse '%s'. Expected 'auto' or a token count (e.g. 500k, 200000, or 200 as shorthand).", strings.TrimSpace(args)), nil
	}
	agent.SetAutoCompactWindow(n)
	n = agent.AutoCompactWindow()
	if n == 0 {
		return "Auto-compact window set to auto", nil
	}
	out := "Auto-compact window set to " + formatTokens(n) + " tokens"
	if window > 0 && n > window {
		out += " (capped to model limit of " + formatTokens(window) + ")"
	}
	return out, nil
}

func handleAllocation(_ context.Context, agent *Agent, args string) (string, error) {
	// Checked against the model the change lands on, which a mid-turn /model may have held.
	model := agent.nextModel()
	orgModel := serverapi.IsOrgModel(model)
	if args == "" {
		current := agent.EffectiveAllocation()
		if current == "" {
			current = "(none)"
		}
		if !orgModel {
			return fmt.Sprintf("Current allocation: %s\nSet by the model's provider; only org: models pick an allocation.", current), nil
		}
		return fmt.Sprintf("Current allocation: %s\nUsage: /allocation <allocation-name>\nOr run /allocation with no args in the TUI to pick interactively.", current), nil
	}
	if !orgModel {
		return "", fmt.Errorf("allocation is set by the provider of %s; only org: models pick an allocation", model)
	}
	same := args == agent.Allocation() && args == agent.nextAllocation()
	held := agent.changeTurnSettings(serverapi.SessionSettingsPatch{Allocation: &args, PersistAllocation: true})
	if same {
		return "Already using allocation: " + args, nil
	}
	return agent.announce(agent.turnSettingNotice(fmt.Sprintf("Allocation changed to: %s", args), held, args, agent.Allocation())), nil
}

const permissionsUsage = "Usage:\n  /permissions                                                   list allow, ask and deny rules by source\n  /permissions add [allow|ask|deny] [user|project|local] <rule>  e.g. /permissions add ask Bash(git push *); default allow, local (this repository only)\n  /permissions remove [allow|ask|deny] <rule|#>                  rule text or its number from its list\n  /permissions remove dir <path|#>                               close an added working directory and take it out of the settings files listing it"

// The listing and remove-by-number both read in this order, so the numbers on screen match.
var allowRuleScopes = []permissions.RuleSource{
	permissions.SourceUser, permissions.SourceProject, permissions.SourceLocal, permissions.SourceCLI,
}

// Removal is by rule text, so a rule in several scopes is one numbered entry.
type listedRule struct {
	raw    string
	scopes []permissions.RuleSource
}

func listedRules(agent *Agent, kind permissions.RuleKind) []listedRule {
	rules := slices.DeleteFunc(agent.PermissionRules(), func(r permissions.Rule) bool { return r.Kind != kind })
	slices.SortStableFunc(rules, func(a, b permissions.Rule) int {
		return slices.Index(allowRuleScopes, a.Source) - slices.Index(allowRuleScopes, b.Source)
	})
	var out []listedRule
	for _, r := range rules {
		if i := slices.IndexFunc(out, func(l listedRule) bool { return l.raw == r.Raw }); i >= 0 {
			if !slices.Contains(out[i].scopes, r.Source) {
				out[i].scopes = append(out[i].scopes, r.Source)
			}
			continue
		}
		out = append(out, listedRule{raw: r.Raw, scopes: []permissions.RuleSource{r.Source}})
	}
	return out
}

// ruleKindArg reads an optional allow, ask or deny ahead of the rest of the arguments; allow when none leads.
func ruleKindArg(args string) (permissions.RuleKind, string) {
	word, rest, _ := strings.Cut(args, " ")
	switch kind := permissions.RuleKind(word); kind {
	case permissions.KindAllow, permissions.KindAsk, permissions.KindDeny:
		return kind, strings.TrimSpace(rest)
	}
	return permissions.KindAllow, args
}

// writeListedRules lists one kind's rules under a heading per source, numbered as remove reads them.
func writeListedRules(b *strings.Builder, workspace string, kind permissions.RuleKind, rules []listedRule) {
	heading := strings.ToUpper(string(kind[:1])) + string(kind[1:])
	var last permissions.RuleSource
	for i, r := range rules {
		if i == 0 || r.scopes[0] != last {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(heading + " rules from " + config.RuleSourceLabel(workspace, r.scopes[0]) + ":\n\n")
			last = r.scopes[0]
		}
		fmt.Fprintf(b, "  %2d. %s", i+1, r.raw)
		if len(r.scopes) > 1 {
			also := make([]string, 0, len(r.scopes)-1)
			for _, scope := range r.scopes[1:] {
				also = append(also, string(scope))
			}
			fmt.Fprintf(b, "  (also in %s)", strings.Join(also, ", "))
		}
		b.WriteString("\n")
	}
}

// permissionRules is bare /permissions' listing as data, with the files /permissions add saves to.
func permissionRules(agent *Agent) serverapi.PermissionRules {
	var out serverapi.PermissionRules
	for _, kind := range config.RuleKinds {
		for _, r := range listedRules(agent, kind) {
			rule := serverapi.PermissionRule{Rule: r.raw, Kind: string(kind)}
			for _, scope := range r.scopes {
				rule.Scopes = append(rule.Scopes, string(scope))
			}
			if over, ok := allowRuleOverride(agent.engine, r.raw); kind == permissions.KindAllow && ok {
				if over.Kind == permissions.KindDeny {
					rule.BlockedBy = over.Raw
				} else {
					rule.ShadowedBy = over.Raw
				}
			}
			if kind != permissions.KindAllow {
				rule.Unenforceable = permissions.Unenforceable(r.raw)
			}
			out.Rules = append(out.Rules, rule)
		}
	}
	for _, layer := range config.Now(agent.cwd()).Layers() {
		if layer.Rules == "" {
			continue
		}
		path := layer.Source
		if layer.Rules == permissions.SourceUser {
			path = config.UserSettingsLabel()
		}
		out.Scopes = append(out.Scopes, serverapi.PermissionScope{Scope: string(layer.Rules), Path: path})
	}
	out.WorkingDirectory = agent.cwd()
	out.Directories = agent.addedDirectories()
	out.Allowed = agent.allowedDirectories()
	return out
}

// allowRuleOverride is the deny rule that takes away the whole tool an allow rule names, else the ask rule that asks before every call of it.
func allowRuleOverride(engine *permissions.Engine, allowRule string) (permissions.Rule, bool) {
	if deny, blocked := engine.Denylist().Blocks(allowRule); blocked {
		return deny, true
	}
	return engine.Asklist().Shadows(allowRule)
}

// A subagent's /permissions edits the root's standing rules; its turn-scoped skill grants stay its own.
func handlePermissions(ctx context.Context, agent *Agent, args string) (string, error) {
	viewAgent := agent
	agent = agent.subagentRoot()
	verb, rest, _ := strings.Cut(strings.TrimSpace(args), " ")
	rest = strings.TrimSpace(rest)

	switch verb {
	case "":
		skillRules := viewAgent.SkillAllowedRules()
		var b strings.Builder
		for _, kind := range config.RuleKinds {
			writeListedRules(&b, agent.cwd(), kind, listedRules(agent, kind))
		}
		if len(skillRules) > 0 {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString("Skill allow rules (current turn only):\n\n")
			for _, rule := range skillRules {
				fmt.Fprintf(&b, "   • %s\n", rule)
			}
		}
		if b.Len() == 0 {
			b.WriteString("No permission rules. Tools prompt according to the current permission mode.\n")
		}
		b.WriteString("\n")
		writeWorkingDirectories(&b, agent)
		b.WriteString("\n" + permissionsUsage)
		return b.String(), nil

	case "add":
		kind, rest := ruleKindArg(rest)
		source := permissions.SourceLocal
		scope, rule, _ := strings.Cut(rest, " ")
		switch s := permissions.RuleSource(scope); s {
		case permissions.SourceUser, permissions.SourceProject, permissions.SourceLocal:
			source, rest = s, strings.TrimSpace(rule)
		}
		if rest == "" {
			return permissionsUsage, nil
		}
		if err := agent.AddPermissionRule(ctx, kind, rest, source); err != nil {
			return "", err
		}
		msg := fmt.Sprintf("Added %s rule to %s: %s", kind, config.RuleSourceLabel(agent.cwd(), source), rest)
		// Ask and deny rules only take access away, so they apply at once, wherever saved.
		if kind != permissions.KindAllow {
			if reason := permissions.Unenforceable(rest); reason != "" {
				msg += fmt.Sprintf("\n⚠ Warning: %s %s", rest, reason)
			}
			return msg, nil
		}
		if source != permissions.SourceUser && !settings.LoadCode().WorkspaceTrusted(agent.cwd()) {
			msg += "\nThis workspace's settings files are not approved yet, so the rule applies to this session only until you approve them at launch."
		}
		switch over, ok := allowRuleOverride(agent.engine, rest); {
		case !ok:
		case over.Kind == permissions.KindDeny:
			msg += fmt.Sprintf("\n⚠ Warning: %s is blocked\nBlocked by %q deny rule (from %s)", rest, over.Raw, config.RuleSourceLabel(agent.cwd(), over.Source))
		default:
			msg += fmt.Sprintf("\n⚠ Warning: %s is shadowed\nShadowed by %q ask rule (from %s)", rest, over.Raw, config.RuleSourceLabel(agent.cwd(), over.Source))
		}
		return msg, nil

	case "remove":
		if dir, ok := removeDirArg(args); ok {
			return handleRemoveDir(ctx, agent, dir)
		}
		kind, rest := ruleKindArg(rest)
		if rest == "" {
			return permissionsUsage, nil
		}
		rule := rest
		rules := listedRules(agent, kind)
		// A rule may itself be a number, so its own text wins over a list number.
		if n, err := strconv.Atoi(rest); err == nil && !slices.ContainsFunc(rules, func(r listedRule) bool { return r.raw == rest }) {
			if n < 1 || n > len(rules) {
				return fmt.Sprintf("No rule number %d; run /permissions to list rules.", n), nil
			}
			rule = rules[n-1].raw
		}
		removed, err := agent.RemovePermissionRule(ctx, kind, rule)
		var files []string
		for _, source := range removed {
			if source != permissions.SourceCLI {
				files = append(files, config.RuleSourceLabel(agent.cwd(), source))
			}
		}
		if err != nil && len(files) > 0 {
			return "", fmt.Errorf("%w (already deleted from %s)", err, strings.Join(files, ", "))
		}
		if err != nil {
			return "", err
		}
		if len(removed) == 0 {
			return fmt.Sprintf("Rule not found: %s", rule), nil
		}
		msg := fmt.Sprintf("Removed %s rule: %s", kind, rule)
		if len(files) > 0 {
			msg += "\nDeleted from " + strings.Join(files, ", ") + "."
		}
		if slices.Contains(removed, permissions.SourceCLI) {
			msg += "\nIts --allowedTools copy is gone for this session only; pass the flag again to a new session to get it back."
		}
		return msg, nil

	default:
		// The pre-rework /permissions set the mode; point old habits at shift+tab.
		if _, valid := permissions.ParseMode(verb); valid {
			return "Permission modes are cycled with shift+tab, or set at startup with --permission-mode.\n/permissions now manages allow, ask and deny rules.\n\n" + permissionsUsage, nil
		}
		return permissionsUsage, nil
	}
}

// skillsStateVerbs are the /skills subcommands that change skill state.
var skillsStateVerbs = []string{"reload", "disable", "enable", "trust", "untrust"}

const skillsUsage = "Usage:\n  /skills                  list discovered skills, status, and invocation syntax\n  /skills reload           re-discover skills and custom commands from disk\n  /skills disable <name>   hide a skill from the palette, model, and invocation\n  /skills enable <name>    re-enable a disabled skill\n  /skills trust <name>     trust a project skill or command's allowed-tools and dynamic shell\n  /skills untrust <name>   revoke trust for a project skill or command"

func splitSkillsArgs(args string) (verb, name string) {
	args = strings.TrimSpace(args)
	if i := strings.IndexAny(args, " \t"); i >= 0 {
		return args[:i], strings.TrimSpace(args[i:])
	}
	return args, ""
}

func handleSkills(ctx context.Context, agent *Agent, args string) (string, error) {
	viewAgent := agent
	agent = agent.subagentRoot()
	verb, name := splitSkillsArgs(args)
	if slices.Contains(skillsStateVerbs, verb) {
		release, ok := agent.tryBeginSkillMutation()
		if !ok {
			return "A root or subagent turn is still running; wait for every agent to finish before changing skill state.", nil
		}
		defer release()
	}
	// Read under the mutation lock, so a change queued behind another reports what it found.
	skills := agent.skillsSnapshot()
	switch verb {
	case "":
		return skillsListing(viewAgent.SkillsStatus()), nil
	case "reload":
		return agent.ReloadSkills(ctx), nil
	case "disable":
		if name == "" {
			return skillsUsage, nil
		}
		wasDisabled := skills[name].Disabled
		_, err := agent.SetSkillDisabled(ctx, name, true)
		if err != nil {
			return err.Error(), nil
		}
		if wasDisabled {
			return fmt.Sprintf("Skill /%s is already disabled.", name), nil
		}
		return fmt.Sprintf("Disabled skill /%s. It's hidden from the slash palette and the model and can't be run. Any access it had to its files in this session has been removed.", name), nil
	case "enable":
		if name == "" {
			return skillsUsage, nil
		}
		wasDisabled := skills[name].Disabled
		_, err := agent.SetSkillDisabled(ctx, name, false)
		if err != nil {
			return err.Error(), nil
		}
		if !wasDisabled {
			return fmt.Sprintf("Skill /%s is already enabled.", name), nil
		}
		return fmt.Sprintf("Enabled skill /%s. You and the model can run it again, as its definition allows.", name), nil
	case "trust":
		if name == "" {
			return skillsUsage, nil
		}
		if _, ok := skills[name]; ok {
			skill, err := agent.TrustSkill(ctx, name)
			if err != nil {
				return err.Error(), nil
			}
			permissions := "no declared allowed-tools"
			if len(skill.AllowedTools) > 0 {
				permissions = "allowed-tools: " + strings.Join(skill.AllowedTools, ", ")
			}
			return fmt.Sprintf("Trusted skill %q (%s; %s). From now on, whenever it is used, its shell commands run and its allowed tools need no approval. Agents that preload it have been updated. Shell commands can run any code, so only trust skills from sources you trust. If any of the skill's files changes, trust it again.", name, textutil.SanitizeMetadata(skill.Dir), permissions), nil
		}
		cmd, err := agent.TrustCommand(name)
		if err != nil {
			return err.Error(), nil
		}
		permissions := "no declared allowed-tools"
		if len(cmd.AllowedTools) > 0 {
			permissions = "allowed-tools: " + strings.Join(cmd.AllowedTools, ", ")
		}
		return fmt.Sprintf("Trusted command %q (%s; %s). From now on, whenever it is used, its shell commands run and its allowed tools need no approval. Shell commands can run any code, so only trust commands from sources you trust. If the file changes, trust it again.", name, textutil.SanitizeMetadata(cmd.Path), permissions), nil
	case "untrust":
		if name == "" {
			return skillsUsage, nil
		}
		if _, ok := skills[name]; ok {
			skill, err := agent.UntrustSkill(ctx, name)
			if err != nil {
				return err.Error(), nil
			}
			return fmt.Sprintf("Revoked trust for skill %q (%s).", name, textutil.SanitizeMetadata(skill.Dir)), nil
		}
		cmd, err := agent.UntrustCommand(name)
		if err != nil {
			return err.Error(), nil
		}
		return fmt.Sprintf("Revoked trust for command %q (%s).", name, textutil.SanitizeMetadata(cmd.Path)), nil
	default:
		return skillsUsage, nil
	}
}

// commandNeedsTrust reports whether a custom command declares anything trust
// gates: allowed-tools grants or dynamic shell placeholders.
func commandNeedsTrust(cmd skilldef.Command) bool {
	return len(cmd.AllowedTools) > 0 || skilldef.DeclaresShell(cmd.Body)
}

// skillTrustKind names the implicitly-trusted sources in user-facing text.
func skillTrustKind(source skilldef.Source) string {
	if source == skilldef.SourceBuiltin {
		return "built-in"
	}
	return "personal"
}

func skillNeedsTrust(skill skilldef.Skill) bool {
	return len(skill.AllowedTools) > 0 || skilldef.DeclaresShell(skill.Body)
}

// SkillsStatus lists the session's skills, then the custom commands whose shell trust gates, for /skills.
func (a *Agent) SkillsStatus() serverapi.SkillsStatus {
	root := a.subagentRoot()
	skills, commands, diagnostics := root.skillStateSnapshot()
	// The advertised set is capped; a skill past the cap is NOT visible to the model.
	advertised := make(map[string]bool, maxModelInvocableSkills)
	for _, name := range modelInvocableSkillNames(skills) {
		advertised[name] = true
	}
	var status serverapi.SkillsStatus
	for _, name := range slices.Sorted(maps.Keys(skills)) {
		skill := skills[name]
		reserved := isReservedSlashName(name)
		_, shadowsCommand := commands[name]
		desc := skill.AdvertisedDescription()
		info := serverapi.SkillInfo{
			Name:           name,
			ArgumentHint:   skill.ArgumentHint,
			Description:    desc,
			Source:         string(skill.Source),
			Path:           textutil.SanitizeMetadata(skill.Dir),
			Disabled:       skill.Disabled,
			UserInvocable:  skill.UserInvocable,
			ModelInvocable: skill.ModelInvocable(),
			OverModelLimit: skill.ModelInvocable() && !reserved && !advertised[name],
			Reserved:       reserved,
			ShadowsCommand: shadowsCommand,
			AllowedTools:   skill.AllowedTools,
			DynamicShell:   skilldef.DeclaresShell(skill.Body),
			Active:         a.skillRuntime.IsActive(name),
			Tokens:         int(estimateTextTokens(fmt.Sprintf("- **%s**: %s", name, desc))),
		}
		for _, path := range skill.Shadowed {
			info.Shadowed = append(info.Shadowed, textutil.SanitizeMetadata(path))
		}
		switch {
		case !skillNeedsTrust(skill):
		case skill.Source == skilldef.SourceUser || skill.Source == skilldef.SourceBuiltin:
			info.Trust = serverapi.SkillTrustImplicit
		case root.skillRuntime.HasSavedTrust(skill):
			info.Trust = serverapi.SkillTrustSaved
		default:
			info.Trust = serverapi.SkillTrustRequired
		}
		status.Skills = append(status.Skills, info)
	}
	for _, name := range slices.Sorted(maps.Keys(commands)) {
		cmd := commands[name]
		if _, shadowed := skills[name]; shadowed || !commandNeedsTrust(cmd) || isReservedSlashName(name) {
			continue
		}
		info := serverapi.SkillInfo{
			Name:          name,
			Command:       true,
			ArgumentHint:  cmd.ArgumentHint,
			Description:   cmd.Description,
			Source:        string(cmd.Source),
			Path:          textutil.SanitizeMetadata(cmd.Path),
			UserInvocable: true,
			AllowedTools:  cmd.AllowedTools,
			DynamicShell:  skilldef.DeclaresShell(cmd.Body),
			Trust:         serverapi.SkillTrustRequired,
		}
		if cmd.Source == skilldef.SourceUser {
			info.Trust = serverapi.SkillTrustImplicit
		} else if root.skillRuntime.IsTrustedCommand(cmd) {
			info.Trust = serverapi.SkillTrustSaved
		}
		status.Skills = append(status.Skills, info)
	}
	for _, d := range diagnostics {
		// YAML errors can quote raw file content; keep the terminal safe.
		status.Problems = append(status.Problems, serverapi.SkillProblem{Path: textutil.SanitizeMetadata(d.Path), Reason: textutil.SanitizeMetadata(d.Reason)})
	}
	return status
}

// skillsListing is /skills as text, for clients without the browser.
func skillsListing(status serverapi.SkillsStatus) string {
	if len(status.Skills) == 0 && len(status.Problems) == 0 {
		return "No skills discovered.\n\n" + skillsUsage
	}
	var b strings.Builder
	modelHidden, modelOnlyHidden := 0, 0
	skills, commands := status.Skills, []serverapi.SkillInfo(nil)
	if i := slices.IndexFunc(status.Skills, func(s serverapi.SkillInfo) bool { return s.Command }); i >= 0 {
		skills, commands = status.Skills[:i], status.Skills[i:]
	}
	if len(skills) > 0 {
		b.WriteString("Skills:\n\n")
	}
	for _, skill := range skills {
		access := make([]string, 0, 2)
		if skill.Disabled {
			access = append(access, "disabled")
		} else if skill.UserInvocable && !skill.Reserved {
			access = append(access, "user")
		}
		if skill.ModelInvocable && !skill.Reserved {
			if !skill.OverModelLimit {
				access = append(access, "model")
			} else {
				modelHidden++
				if !skill.UserInvocable {
					modelOnlyHidden++
				}
				access = append(access, "model (hidden: over catalog limit)")
			}
		}
		if len(access) == 0 {
			access = append(access, "not invocable")
		}
		trust := "trust not needed"
		switch skill.Trust {
		case serverapi.SkillTrustImplicit:
			trust = "trusted (" + skillTrustKind(skilldef.Source(skill.Source)) + ")"
		case serverapi.SkillTrustSaved:
			trust = "trust saved (verified on invocation)"
		case serverapi.SkillTrustRequired:
			trust = "trust required for shell"
		}
		activation := "inactive"
		if skill.Active {
			activation = "active"
		}
		fmt.Fprintf(&b, "  %-28s %s · %s · %s · %s\n", skillUsage(skill), cmp.Or(skill.Source, "unknown"), trust, activation, strings.Join(access, "/"))
		fmt.Fprintf(&b, "    location: %s\n", cmp.Or(skill.Path, skilldef.BuiltInLocation))
		if skill.Description != "" {
			fmt.Fprintf(&b, "    %s\n", skill.Description)
		}
		writeShellGrants(&b, skill)
		for _, path := range skill.Shadowed {
			fmt.Fprintf(&b, "    shadowed: %s\n", path)
		}
		if skill.Reserved {
			b.WriteString("    Blocked by the same-named built-in command.\n")
		}
		if skill.ShadowsCommand {
			b.WriteString("    Shadows a same-named custom command.\n")
		}
	}
	if len(commands) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("Custom commands with allowed-tools or dynamic shell:\n\n")
	}
	for _, cmd := range commands {
		trust := "trusted"
		if cmd.Trust == serverapi.SkillTrustRequired {
			trust = "trust required for shell"
		}
		fmt.Fprintf(&b, "  %-28s %s · %s\n", skillUsage(cmd), cmp.Or(cmd.Source, "unknown"), trust)
		writeShellGrants(&b, cmd)
	}
	if modelHidden > 0 {
		fmt.Fprintf(&b, "\n%d skill(s) are hidden from the model, which can list at most %d; you can still run the enabled ones that have a /name.\n", modelHidden, maxModelInvocableSkills)
	}
	if modelOnlyHidden > 0 {
		fmt.Fprintf(&b, "%d of them have no /name, so neither you nor the model can run them; remove some skills or make these user-invocable.\n", modelOnlyHidden)
	}
	// Discovery problems tell an invalid skill from an absent one.
	if len(status.Problems) > 0 {
		b.WriteString("\nSkill problems:\n\n")
		for _, p := range status.Problems {
			fmt.Fprintf(&b, "  %s\n    %s\n", p.Path, p.Reason)
		}
	}
	b.WriteString("\n" + skillsUsage)
	return b.String()
}

func skillUsage(s serverapi.SkillInfo) string {
	if s.ArgumentHint == "" {
		return "/" + s.Name
	}
	return "/" + s.Name + " " + s.ArgumentHint
}

func writeShellGrants(b *strings.Builder, s serverapi.SkillInfo) {
	if len(s.AllowedTools) > 0 {
		fmt.Fprintf(b, "    allowed-tools: %s\n", strings.Join(s.AllowedTools, ", "))
	}
	if s.DynamicShell {
		b.WriteString("    dynamic shell: declared\n")
	}
}

func skillDiagnosticForName(diags []skilldef.Diagnostic, name string) (skilldef.Diagnostic, bool) {
	if !skilldef.ValidName(name) {
		return skilldef.Diagnostic{}, false
	}
	for _, diagnostic := range diags {
		path := filepath.Clean(diagnostic.Path)
		if filepath.Base(path) == "SKILL.md" {
			path = filepath.Dir(path)
		}
		if filepath.Base(path) == name {
			return diagnostic, true
		}
	}
	return skilldef.Diagnostic{}, false
}

func handleGoal(_ context.Context, agent *Agent, args string) (string, error) {
	return agent.GoalCommand(args)
}

const clearedNotice = "Conversation cleared. Starting fresh."

func handleClear(ctx context.Context, agent *Agent, _ string) (string, error) {
	return clearConversation(ctx, agent, NewSessionId(), nil)
}

// clearConversation resets the agent onto newId, keeping only the system
// message. The daemon's clear route owns the new id's lease and the quiet
// window around this; the reset itself must leave the conversation, running
// children included, untouched when the wind-down refuses.
func clearConversation(ctx context.Context, agent *Agent, newId string, beforeSwitch func() error) (string, error) {
	// An interrupted turn may still be draining; let it finish writing to the old
	// session before we switch ids, or its interruption marker lands in the fresh one.
	agent.WaitForTurn()

	if err := agent.windDownForSwitch(ctx); err != nil {
		return "", err
	}
	if beforeSwitch != nil {
		if err := beforeSwitch(); err != nil {
			return "", err
		}
	}

	// Slash handlers run on the TUI thread, so the session-cycle hooks go async.
	if agent.hooks != nil && !agent.startHooksHeld.Load() {
		agent.hooks.DispatchAsync(hooks.SessionEnd, hooks.SessionEndInput("clear"))
	} else if agent.heldStartSource != "" {
		agent.heldStartSource = "clear"
	}

	// Preserve only the system message.
	msgs := agent.snapshotMessages()
	var fresh []parallelworks.ChatMessage
	if len(msgs) > 0 && msgs[0].Role == "system" {
		fresh = append(fresh, msgs[0])
	}
	agent.usage.resetForSession(newId)
	agent.sessionClock.reset(newId)
	// nil activations resets skill grants and drops every active skill.
	agent.SetMessages(fresh, nil)
	// Recorded on the old header before the id swaps: left standing there, a
	// resume of the cleared conversation would restart the loop.
	_ = agent.clearGoalCommand()
	agent.dropGoal()

	agent.startFreshSession(newId)
	agent.rerecordProjectInstructions()
	agent.resetPlanFile()
	// The system message is the one thing kept, and in plan mode it names the plan
	// file the cleared conversation was planning into. Rebuilding it shells out for
	// the git context, and /clear runs on the update loop, so only the mode that put
	// a path in there pays for that.
	if agent.engine.Mode() == permissions.ModePlan {
		agent.rebuildSystemPrompt(ctx)
	}

	agent.hookSessionCycled()
	agent.fireSessionStartAsync("clear")
	return clearedNotice, nil
}

func handleCompact(ctx context.Context, agent *Agent, args string) (string, error) {
	result, _, err := agent.CompactConversation(ctx, args)
	return result, err
}

// handleDiff answers a client without the terminal's /diff panel, such as the web app, with the files the panel lists.
func handleDiff(ctx context.Context, agent *Agent, _ string) (string, error) {
	diff := agent.WorkspaceDiff(ctx)
	var b strings.Builder
	writeDiffFiles(&b, "This session's changes", diff.Session)
	if diff.Uncommitted != nil {
		b.WriteString("\n")
		writeDiffFiles(&b, "Uncommitted changes", *diff.Uncommitted)
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

func writeDiffFiles(b *strings.Builder, title string, source serverapi.DiffSource) {
	switch {
	case source.Error != "":
		fmt.Fprintf(b, "%s: %s\n", title, source.Error)
		return
	case len(source.Files) == 0:
		fmt.Fprintf(b, "%s: none\n", title)
		return
	}
	fmt.Fprintf(b, "%s:\n", title)
	for _, f := range source.Files {
		fmt.Fprintf(b, "  %s  %s\n", f.Path, diffFileCounts(f))
	}
	if source.More > 0 {
		fmt.Fprintf(b, "  and %d more\n", source.More)
	}
}

// diffFileCounts is "new +3", "+5 -2", "deleted -4" or "binary".
func diffFileCounts(f serverapi.DiffFile) string {
	var parts []string
	switch f.Status {
	case serverapi.DiffAdded:
		parts = append(parts, "new")
	case serverapi.DiffDeleted:
		parts = append(parts, "deleted")
	}
	switch {
	case f.Binary:
		parts = append(parts, "binary")
	case f.Large:
		parts = append(parts, "too large to show")
	default:
		if f.Added > 0 {
			parts = append(parts, fmt.Sprintf("+%d", f.Added))
		}
		if f.Removed > 0 {
			parts = append(parts, fmt.Sprintf("-%d", f.Removed))
		}
	}
	return strings.Join(parts, " ")
}

func handleVersion(_ context.Context, _ *Agent, _ string) (string, error) {
	return fmt.Sprintf("%s %s", host.Current().PikoCommand(), runningPw().release), nil
}
