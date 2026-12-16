package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/parallelworks/piko/hooks"
	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/permissions"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/textutil"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// ToolImpl is the interface every agent tool must implement.
type ToolImpl interface {
	Name() string
	Description() string
	Parameters() map[string]any // JSON Schema "properties" object
	Execute(ctx context.Context, args json.RawMessage) (string, error)
}

// ImageAttachment is one image a prompt or tool result carries to the model.
type ImageAttachment struct {
	Placeholder string // "[Image #1]" when pasted, "@path" when referenced
	Path        string
	Mime        string
	Data        []byte
}

// ToolResult is a tool's output: text the model reads, plus optional images it
// can view. Text-only tools are wrapped by the registry via TextResult; image
// content is populated by image-returning tools (see #16724).
type ToolResult struct {
	Text    string
	Images  []ImageAttachment
	IsError bool
	// EndTurn is set when a PreToolUse/PostToolUse hook returned continue:false;
	// the turn ends with EndReason once the batch's calls finish.
	EndTurn   bool
	EndReason string
	// HookNotices are system messages and non-blocking failures from this
	// call's hook dispatches, shown so a broken guard never fails invisibly.
	HookNotices     []string
	warnings        []string
	skillActivation *SessionSkillActivation
	// stopsTurn marks a rejection with nothing to go on, which stops the turn at this call.
	stopsTurn bool
	// pullRequests are the URLs successful `gh pr create`, `glab mr create` or pushes that create a merge request printed, read before hooks and the size cap change Text.
	pullRequests []string
}

// TextResult wraps a plain-text tool result.
func TextResult(text string) ToolResult { return ToolResult{Text: text} }

// rejection is a gated call that was declined, by the user, the auto reviewer, or automatically when nobody could answer; the registry words it for the model.
type rejection struct {
	feedback   string
	review     *reviewVerdict
	unattended bool
	what       string // what required approval, for an unattended denial
	stopped    string
}

func (r *rejection) Error() string { return "tool use rejected" }

// resultTool is an optional interface a tool can implement to return richer
// output (e.g. images) than the text-only Execute. The registry prefers it.
type resultTool interface {
	ExecuteResult(ctx context.Context, args json.RawMessage) (ToolResult, error)
}

// concurrentTool is a tool whose calls may run alongside other calls that may too.
type concurrentTool interface{ ConcurrencySafe() bool }

// concurrentCallTool is a tool only some of whose calls may overlap, by their arguments.
type concurrentCallTool interface {
	ConcurrencySafeCall(args json.RawMessage) bool
}

// concurrent reports whether every call to name may overlap its neighbours.
func (r *ToolRegistry) concurrent(name string) bool {
	c, ok := r.tool(name).(concurrentTool)
	return ok && c.ConcurrencySafe()
}

// concurrentCall reports whether this call to name may overlap its neighbours.
func (r *ToolRegistry) concurrentCall(name string, args json.RawMessage) bool {
	if r.concurrent(name) {
		return true
	}
	c, ok := r.tool(name).(concurrentCallTool)
	return ok && c.ConcurrencySafeCall(args)
}

// overlapsSometimes reports whether any call to name may overlap its neighbours, every call or one by what it asks.
func (r *ToolRegistry) overlapsSometimes(name string) bool {
	_, perCall := r.tool(name).(concurrentCallTool)
	return perCall || r.concurrent(name)
}

// ConfirmFunc asks a person to approve a call to tool; command is what the prompt shows.
type ConfirmFunc func(ctx context.Context, tool, command, reason string) ConfirmResult

// refusal is the rejection a confirm answer makes, or nil when it allowed the call.
func refusal(r ConfirmResult, command, reason string) *rejection {
	if r.Allowed {
		return nil
	}
	// The call already holds its whole input; a write or a heredoc needn't reach the model twice.
	return &rejection{feedback: r.DenyMessage, unattended: r.Unattended, stopped: r.stopped, what: textutil.Clip(command, decisionActionRunes) + " (" + reason + ")"}
}

// confirmPreviewer is a tool whose confirmation must show its whole input, not a truncated preview of the arguments.
type confirmPreviewer interface {
	ConfirmPreview(args json.RawMessage) string
}

// ToolRegistry holds all registered tools and dispatches execution. Tools may
// be added concurrently (e.g. MCP servers connecting in the background), so the
// tools map is guarded by mu.
type ToolRegistry struct {
	mu        sync.RWMutex
	tools     map[string]ToolImpl
	only      map[string]bool // when non-nil, registration is limited to these names
	deny      map[string]bool // names removed from whatever would register; wins over only
	workspace string
	engine    *permissions.Engine
	hooks     *hooks.Engine
	confirm   ConfirmFunc
	review    *autoReviewer
	subagent  bool
	// onToolUpdate reports a PreToolUse hook rewriting the args, so the UI can
	// re-render the call.
	onToolUpdate  func(name, args, callID string)
	toolOutputMu  sync.Mutex
	toolOutputDir string
	access        *workspaceAccess
	detach        detachFunc
	branch        func() string
}

// ToolRegistryConfig holds options for creating a tool registry.
type ToolRegistryConfig struct {
	Workspace        string
	Engine           *permissions.Engine
	ConfirmDangerous ConfirmFunc
	AutoReview       reviewFunc // answers confirmations in auto mode
	// RecordDecision keeps who answered an approval, the reviewer included.
	RecordDecision    func(context.Context, serverapi.ToolDecision)
	OnToolUpdate      func(name, args, callID string)
	AskUser           AskUserFunc
	ApprovePlan       PlanApprovalFunc
	SavePlan          func(plan string) (path string, err error)
	Skills            map[string]Skill
	SkillRuntime      *SkillRuntime
	DisableSkillShell bool
	ExtraTools        []ToolImpl // tools from external sources (e.g. MCP servers)
	AddDirs           []string   // extra directories the file tools may read, search, and edit without prompting
	Notebook          *serverapi.NotebookPairing
	Browser           browserHost                  // the session the browser tools act for; nil without them
	Effort            func() string                // the session's reasoning effort, the level /code-review falls back to
	Client            func() *parallelworks.Client // the session's current client, which /auth replaces
	// ApprovedReadDirs/ApprovedWriteDirs are the agent-owned runtime approval
	// sets. When set they are used directly (shared by reference), so approvals
	// survive a registry rebuild; AddDirs is only consulted when the former is nil.
	ApprovedReadDirs  *approvedDirectories
	ApprovedWriteDirs *approvedDirectories
	// SessionFiles reports files the session itself owns, which any origin may
	// read without a prompt.
	SessionFiles func(path string) bool
	// RepositoryBaseline is the session's baseline of what the workspace's repository names for git to run.
	RepositoryBaseline func() *repositoryBaseline
	SpawnSubagent      SpawnSubagentFunc
	StopTask           func(id string) string // root-only: TaskStop stops a background task Task started
	// ApplySkillEffort sets an inline skill's effort for the rest of the turn.
	ApplySkillEffort func(Skill, bool)
	// RunForkedSkill runs a context: fork skill as a fresh subagent.
	RunForkedSkill   func(context.Context, Skill, string, bool) (string, error)
	DisableTask      bool                      // omit the Task tool so a subagent can't spawn nested subagents
	ChildrenNestable bool                      // children spawned here get their own Task tool (deep subagentDepth)
	Agents           *agentCatalog             // subagent types the Task tool lists and spawns
	OnlyTools        []string                  // restrict the registry to these tool names (agent-type scoping)
	DenyTools        []string                  // remove these tool names from whatever would register (agent-type denylist)
	SendToMain       func(message string) bool // child-only: enables the SendMessage tool targeting the root session; reports whether it was accepted
	Subagent         bool                      // child-only: a declined call doesn't tell it to wait for the user
	ShellTasks       *shellTaskRegistry
	MainShellTasks   func() *shellTaskRegistry // child-only: where send now moves a running command
	Detach           detachFunc                // root-only: send now leaves a detachable call running and this delivers its result
	Checkpoints      *checkpointStore
	Schedules        *scheduleManager
	Goals            goalHost     // root-only: the session goal /goal also drives
	Archive          archiveHost  // root-only: ArchiveSession archives the session when the turn ends
	Worktrees        worktreeHost // EnterWorktree and ExitWorktree move the agent's directory
	// Isolation keeps the tools out of the checkouts a session that entered a worktree left.
	Isolation *worktreeIsolation
	// Branch is the branch git made for the worktree the agent works in; a pull request gh finds already open for it is the session's.
	Branch func() string
}

// NewToolRegistry creates a registry with all built-in tools.
func NewToolRegistry(cfg ToolRegistryConfig) *ToolRegistry {
	r := &ToolRegistry{
		tools:     make(map[string]ToolImpl),
		workspace: cfg.Workspace,
		engine:    cfg.Engine,
		confirm:   cfg.ConfirmDangerous,
		review:    &autoReviewer{engine: cfg.Engine, review: cfg.AutoReview, record: cfg.RecordDecision},
		subagent:  cfg.Subagent,
		detach:    cfg.Detach,
		branch:    cfg.Branch,
		// onToolUpdate is never written after this, so a turn's tool calls read it without a lock.
		onToolUpdate: cfg.OnToolUpdate,
	}
	if len(cfg.OnlyTools) > 0 {
		r.only = make(map[string]bool, len(cfg.OnlyTools))
		for _, name := range cfg.OnlyTools {
			r.only[name] = true
		}
	}
	if len(cfg.DenyTools) > 0 {
		r.deny = make(map[string]bool, len(cfg.DenyTools))
		for _, name := range cfg.DenyTools {
			r.deny[name] = true
		}
	}
	readDirs := cfg.ApprovedReadDirs
	if readDirs == nil {
		readDirs = newApprovedDirectories(approvedDirSet(cfg.AddDirs))
	}
	writeDirs := cfg.ApprovedWriteDirs
	if writeDirs == nil {
		writeDirs = newApprovedDirectories(approvedDirSet(cfg.AddDirs))
	}
	r.access = &workspaceAccess{engine: cfg.Engine, confirm: cfg.ConfirmDangerous, review: r.review, read: readDirs, write: writeDirs, sessionFiles: cfg.SessionFiles, isolation: cfg.Isolation}
	bash := &BashTool{
		workspace:        cfg.Workspace,
		baseline:         cfg.RepositoryBaseline,
		engine:           cfg.Engine,
		ConfirmDangerous: cfg.ConfirmDangerous,
		review:           r.review,
		isolation:        cfg.Isolation,
		shells:           cfg.ShellTasks,
		writable:         writeDirs,
		mainShells:       cfg.MainShellTasks,
	}
	r.register(bash)
	if cfg.ShellTasks != nil {
		r.register(&BashOutputTool{shells: cfg.ShellTasks})
		r.register(&KillShellTool{shells: cfg.ShellTasks})
		if !r.deny[bash.Name()] {
			r.register(&MonitorTool{bash: bash, shells: cfg.ShellTasks})
		}
	}
	r.register(&ReadFileTool{workspace: cfg.Workspace, access: r.access, skillRuntime: cfg.SkillRuntime})
	r.register(&WriteFileTool{workspace: cfg.Workspace, access: r.access, checkpoints: cfg.Checkpoints})
	r.register(&EditFileTool{workspace: cfg.Workspace, access: r.access, checkpoints: cfg.Checkpoints})
	if cfg.Notebook != nil {
		r.register(&NotebookReadTool{workspace: cfg.Workspace, access: r.access, client: cfg.Client, pairing: cfg.Notebook})
		r.register(&NotebookEditTool{workspace: cfg.Workspace, access: r.access, client: cfg.Client, pairing: cfg.Notebook})
		if cfg.Notebook.Kernel != "" && cfg.Client != nil {
			r.register(&NotebookRunTool{client: cfg.Client, pairing: cfg.Notebook})
		}
	}
	r.register(&GlobTool{workspace: cfg.Workspace, access: r.access})
	r.register(&GrepTool{workspace: cfg.Workspace, access: r.access})
	if cfg.AskUser != nil {
		r.register(&AskUserTool{askUser: cfg.AskUser})
	}
	if cfg.SavePlan != nil {
		r.register(&ExitPlanModeTool{engine: cfg.Engine, approve: cfg.ApprovePlan, savePlan: cfg.SavePlan})
	}
	r.register(&TodoWriteTool{})
	if cfg.Goals != nil {
		r.register(&GetGoalTool{host: cfg.Goals})
		r.register(&CreateGoalTool{host: cfg.Goals})
		r.register(&UpdateGoalTool{host: cfg.Goals})
	}
	if cfg.Archive != nil {
		r.register(&ArchiveSessionTool{host: cfg.Archive})
	}
	if cfg.Worktrees != nil {
		r.register(&EnterWorktreeTool{host: cfg.Worktrees})
		if cfg.Worktrees.leavesWorktrees() {
			r.register(&ExitWorktreeTool{host: cfg.Worktrees})
		}
	}
	r.register(&WebFetchTool{engine: cfg.Engine})
	if cfg.Browser != nil {
		for _, spec := range browserToolSpecs {
			r.register(&browserTool{browserToolSpec: spec, host: cfg.Browser, engine: cfg.Engine, review: r.review, confirm: cfg.ConfirmDangerous, save: r.writeToolOutput, readAccess: r.access, workspace: cfg.Workspace})
		}
	}
	if cfg.Schedules != nil && !cronDisabled() {
		r.register(&CronCreateTool{manager: cfg.Schedules})
		r.register(&CronListTool{manager: cfg.Schedules})
		r.register(&CronDeleteTool{manager: cfg.Schedules})
		r.register(&ScheduleWakeupTool{manager: cfg.Schedules})
	}
	if hasModelInvocableSkill(cfg.Skills) {
		r.register(&SkillTool{
			skills:       cfg.Skills,
			engine:       cfg.Engine,
			workspace:    cfg.Workspace,
			disableShell: cfg.DisableSkillShell,
			runtime:      cfg.SkillRuntime,
			effort:       cfg.Effort,
			runFork:      cfg.RunForkedSkill,
			applyEffort:  cfg.ApplySkillEffort,
			baseline:     cfg.RepositoryBaseline,
		})
	}
	if !cfg.DisableTask {
		types, pending := cfg.Agents.listed()
		r.register(&TaskTool{spawn: cfg.SpawnSubagent, agents: cfg.Agents, types: types, pending: pending, nestable: cfg.ChildrenNestable})
		if cfg.StopTask != nil {
			r.register(&TaskStopTool{stop: cfg.StopTask})
		}
	}
	if cfg.SendToMain != nil {
		r.register(&SendMessageTool{send: cfg.SendToMain})
	}
	for _, t := range cfg.ExtraTools {
		r.register(t)
	}
	return r
}

// tool returns the registered tool by name under the registry lock, or nil.
func (r *ToolRegistry) tool(name string) ToolImpl {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.tools[name]
}

func (r *ToolRegistry) register(t ToolImpl) {
	if r.deny[t.Name()] {
		return
	}
	if r.only != nil && !r.only[t.Name()] {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tools[t.Name()] = t
}

// AddTools registers tools discovered after construction (e.g. from MCP servers
// that finished connecting in the background), applying the same only/deny
// scoping as construction-time registration. Safe to call concurrently.
func (r *ToolRegistry) AddTools(tools []ToolImpl) {
	for _, t := range tools {
		r.register(t)
	}
}

// headerProvider is optional; a tool without it keeps its wire name.
type headerProvider interface{ Header() serverapi.ToolHeader }

// ToolHeaders collects each tool's transcript header; the daemon serves them with the palette.
func (r *ToolRegistry) ToolHeaders() map[string]serverapi.ToolHeader {
	out := map[string]serverapi.ToolHeader{}
	for _, t := range r.snapshot() {
		if h, ok := t.(headerProvider); ok {
			out[t.Name()] = h.Header()
		}
	}
	return out
}

// has reports whether a tool is registered, under the registry lock. A nil
// registry is a session with no tools at all, not a programming error.
func (r *ToolRegistry) has(name string) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.tools[name]
	return ok
}

// snapshot returns the registered tools as a slice, under the registry lock, so
// callers can iterate without racing a concurrent AddTools/RemoveTools.
func (r *ToolRegistry) snapshot() []ToolImpl {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ToolImpl, 0, len(r.tools))
	for _, t := range r.tools {
		out = append(out, t)
	}
	return out
}

// RemoveTools unregisters tools by name (e.g. when an MCP server is disabled).
func (r *ToolRegistry) RemoveTools(names []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range names {
		delete(r.tools, n)
	}
}

// nonNilDirSet guarantees a non-nil map so it can be shared across registry
// rebuilds and accumulate runtime approvals in place.
func nonNilDirSet(set map[string]bool) map[string]bool {
	if set == nil {
		return map[string]bool{}
	}
	return set
}

// approvedDirSet canonicalizes --add-dir entries into the approved-dirs set.
func approvedDirSet(dirs []string) map[string]bool {
	if len(dirs) == 0 {
		return nil
	}
	set := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		abs, err := filepath.Abs(d)
		if err != nil {
			continue
		}
		set[canonicalizePath(abs)] = true
	}
	return set
}

// visible returns the tools offered to the model, read per request so a deny
// rule taking a tool away applies to the next one.
func (r *ToolRegistry) visible() []ToolImpl {
	tools := r.snapshot()
	if r.engine == nil {
		return tools
	}
	deny := r.engine.Denylist()
	_, noBash := deny.DeniesTool("Bash")
	return slices.DeleteFunc(tools, func(t ToolImpl) bool {
		_, denied := deny.DeniesTool(t.Name())
		// Monitor runs its command through Bash's rules, so without Bash every call would be refused.
		return denied || noBash && t.Name() == "Monitor"
	})
}

// denies says why a deny rule refuses a call. Monitor's command is judged by the rules on Bash too, as it runs as a Bash command does.
func (r *ToolRegistry) denies(name string, args json.RawMessage) (string, bool) {
	deny := r.engine.Denylist()
	if reason, ok := deny.Denies(name, args); ok || name != "Monitor" {
		return reason, ok
	}
	return deny.Denies("Bash", args)
}

// Definitions returns the tool definitions in OpenAI function-calling format.
func (r *ToolRegistry) Definitions() []parallelworks.Tool {
	tools := r.visible()
	defs := make([]parallelworks.Tool, 0, len(tools))
	for _, t := range tools {
		defs = append(defs, parallelworks.Tool{
			Type: "function",
			Function: parallelworks.Function{
				Name:        t.Name(),
				Description: new(t.Description()),
				Parameters:  t.Parameters(),
			},
		})
	}
	return defs
}

// lookup returns a registered tool implementation by name.
func (r *ToolRegistry) lookup(name string) (ToolImpl, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}

func (r *ToolRegistry) Execute(ctx context.Context, call parallelworks.ToolCall) (ToolResult, error) {
	name := call.Function.Name
	t, ok := r.lookup(name)
	if !ok {
		return TextResult(fmt.Sprintf("Error: unknown tool %q", name)), nil
	}

	args := json.RawMessage(call.Function.Arguments)
	useID := toolUseID(call)
	ctx = withToolCall(ctx, useID)

	// PreToolUse fires before any permission check, so a hook deny overrides
	// even bypass-permissions mode.
	var preContext, preNotices []string
	// Every early return must carry PreToolUse notices (including a dispatch
	// failure), or the failure-visibility they provide is silently lost.
	attachNotices := func(res ToolResult) ToolResult {
		res.HookNotices = append(append([]string(nil), preNotices...), res.HookNotices...)
		return res
	}
	var hookPermission hooks.PermissionDecision
	var hookReason string
	if r.hooks.HasHooks(hooks.PreToolUse) {
		out, err := r.hooks.Dispatch(ctx, hooks.PreToolUse, hooks.PreToolUseInput(name, useID, notebookApprovalInput(t, args)))
		if err != nil {
			preNotices = append(preNotices, "hook error: PreToolUse dispatch failed: "+err.Error())
		}
		preContext = out.AdditionalContext
		preNotices = append(preNotices, hookNotices(out)...)
		if out.Permission == hooks.PermissionDeny || out.Block || !out.Continue {
			reason := blockReason(out, "blocked")
			r.hooks.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(name, useID, args, reason, "hook"))
			denied := TextResult(fmt.Sprintf("Error: PreToolUse hook denied %s: %s", name, reason))
			denied.HookNotices = preNotices
			// continue:false is a whole-turn hard stop, not just a tool deny.
			if !out.Continue {
				denied.EndTurn = true
				denied.EndReason = out.StopReason
			}
			return denied, nil
		}
		// Rewritten args feed the permission engine below, so allowlist globs
		// and plan-mode gating evaluate the final input.
		if len(out.UpdatedInput) > 0 {
			args = json.RawMessage(out.UpdatedInput)
			call.Function.Arguments = string(out.UpdatedInput)
			if r.onToolUpdate != nil {
				r.onToolUpdate(name, call.Function.Arguments, useID)
			}
		}
		hookPermission, hookReason = out.Permission, out.PermissionReason
	}
	// A deny rule judges the input the call would run with, and a hook's ask must not prompt for a call it refuses.
	if reason, ok := r.denies(name, args); ok {
		r.hooks.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(name, useID, args, reason, "rule"))
		return attachNotices(TextResult("Error: " + reason)), nil
	}
	approvalArgs := notebookApprovalInput(t, args)
	switch hookPermission {
	case hooks.PermissionAllow:
		// Skip interactive confirmation only; engine denials still stand.
		ctx = hooks.WithPreApproved(ctx)
	case hooks.PermissionAsk:
		if rej := r.askConfirm(ctx, t, name, approvalArgs, hookReason); rej != nil {
			return attachNotices(r.rejected(ctx, name, useID, approvalArgs, rej)), nil
		}
		ctx = hooks.WithAskAnswered(ctx)
	}

	d := r.engine.Decide(name, args)
	if !d.Allow {
		r.hooks.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(name, useID, args, d.Reason, "mode"))
		return attachNotices(TextResult(fmt.Sprintf("Error: %s", d.Reason))), nil
	}
	if name == "AskUserQuestion" && r.hooks.HasHooks(hooks.Notification) {
		r.hooks.DispatchAsync(hooks.Notification, hooks.NotificationInput("user_input_request", "piko is asking for your input"))
	}
	// Bash and the browser tools confirm inside their own Execute; every other tool the engine flags
	// confirms here unless a PreToolUse hook already approved the call.
	if capability := permissions.CapabilityFor(name); d.NeedsConfirm && capability != permissions.CapBash && capability != permissions.CapBrowser && !hookSettled(ctx, d.AskRule) {
		// The reviewer answers first: PermissionRequest fires only for a dialog a person would see. An ask rule's is always one.
		if r.review.applies() && !d.AskRule {
			if err := r.review.settle(ctx, name, approvalArgs, d.Reason); err != nil {
				rej, _ := errors.AsType[*rejection](err)
				return attachNotices(r.reviewDenied(name, useID, approvalArgs, rej.review)), nil
			}
		} else if allowed, feedback, resolved, notices := resolvePermissionRequest(ctx, r.hooks, name, approvalArgs, d.Reason); resolved {
			preNotices = append(preNotices, notices...)
			if !allowed {
				denied := TextResult("Error: PermissionRequest hook denied " + name + ": " + feedback)
				denied.HookNotices = preNotices
				return denied, nil
			}
		} else {
			preNotices = append(preNotices, notices...)
			if r.confirm == nil {
				if d.AskRule {
					return attachNotices(TextResult(fmt.Sprintf("Error: %s requires confirmation but cannot prompt in this mode — %s.", name, d.Reason))), nil
				}
				return attachNotices(TextResult(fmt.Sprintf("Error: %s requires confirmation but cannot prompt in this mode — re-run with --allowedTools %s or --permission-mode bypass-permissions.", name, name))), nil
			}
			notifyPermissionPrompt(r.hooks, name, d.Reason)
			command := confirmPreview(t, name, approvalArgs)
			if rej := refusal(r.confirm(ctx, name, command, d.Reason), command, d.Reason); rej != nil {
				return attachNotices(r.rejected(ctx, name, useID, approvalArgs, rej)), nil
			}
		}
	}
	callCtx, done, asked := movableCall(ctx, r.movesToBackground(t))
	if asked {
		return attachNotices(TextResult(notRunNote)), nil
	}
	var result ToolResult
	var execErr error
	if r.detaches(t) && moveSignal(callCtx) != nil {
		var detached bool
		result, detached, execErr = r.runDetachable(callCtx, t, name, useID, args)
		done()
		if detached {
			result.Text = prependContext(result.Text, preContext)
			result.HookNotices = preNotices
			return result, nil
		}
	} else {
		result, execErr = executeTool(callCtx, t, args)
		done()
	}
	if errors.Is(execErr, errNotRun) {
		return attachNotices(TextResult(notRunNote)), nil
	}
	if rej, ok := errors.AsType[*rejection](execErr); ok {
		if rej.review != nil {
			return attachNotices(r.reviewDenied(name, useID, args, rej.review)), nil
		}
		return attachNotices(r.rejected(ctx, name, useID, args, rej)), nil
	}
	if execErr != nil {
		r.hooks.DispatchAsync(hooks.PostToolUseFailure, hooks.PostToolUseFailureInput(name, useID, args, execErr.Error()))
		return attachNotices(TextResult(toolErrorText(ctx, name, execErr))), nil
	}

	pullRequests := openedPullRequests(name, args, result.Text, r.branch)
	// Cap oversized output first, then let PostToolUse see the capped text; the
	// PreToolUse context is prepended afterwards for the model only.
	result = r.limitToolResult(call.Function.Name, result)
	if result.IsError {
		r.hooks.DispatchAsync(hooks.PostToolUseFailure, hooks.PostToolUseFailureInput(name, useID, args, truncateForHook(result.Text)))
	} else {
		result = r.postToolUse(ctx, name, useID, args, result)
	}
	result.Text = prependContext(result.Text, preContext)
	result.HookNotices = append(preNotices, result.HookNotices...)
	result.pullRequests = pullRequests
	return result, nil
}

// postToolUse applies PostToolUse hook outcomes to a successful tool result.
func (r *ToolRegistry) postToolUse(ctx context.Context, name, useID string, args json.RawMessage, result ToolResult) ToolResult {
	if !r.hooks.HasHooks(hooks.PostToolUse) {
		return result
	}
	out, err := r.hooks.Dispatch(ctx, hooks.PostToolUse, hooks.PostToolUseInput(name, useID, args, truncateForHook(result.Text)))
	if err != nil {
		result.HookNotices = append(result.HookNotices, "hook error: PostToolUse dispatch failed: "+err.Error())
	}
	result.HookNotices = append(result.HookNotices, hookNotices(out)...)
	if out.Block {
		result.Text += "\n\nPostToolUse hook feedback: " + out.BlockReason
	}
	for _, c := range out.AdditionalContext {
		result.Text += "\n\n" + systemReminder(c)
	}
	if !out.Continue {
		result.EndTurn = true
		result.EndReason = out.StopReason
	}
	return result
}

// hookSettled reports whether a PreToolUse hook's answer settles a confirmation: its allow does, but an ask rule's needs a person's answer to the hook's ask.
func hookSettled(ctx context.Context, askRule bool) bool {
	if askRule {
		return hooks.AskAnswered(ctx)
	}
	return hooks.PreApproved(ctx)
}

// askConfirm routes a hook "ask" decision through the interactive confirm callback, returning the rejection when refused.
func (r *ToolRegistry) askConfirm(ctx context.Context, t ToolImpl, name string, args json.RawMessage, reason string) *rejection {
	if reason == "" {
		reason = "requested by PreToolUse hook"
	}
	command := confirmPreview(t, name, args)
	if r.confirm == nil {
		return refusal(ConfirmResult{Unattended: true}, command, reason)
	}
	return refusal(r.confirm(ctx, name, command, reason), command, reason)
}

const unattendedDenialReason = "no approval surface in this session; permission request denied automatically"

// rejected is a declined call's result; the call never ran, so no PostToolUse hook sees it.
func (r *ToolRegistry) rejected(ctx context.Context, name, useID string, args json.RawMessage, rej *rejection) ToolResult {
	// Nobody declined a prompt the daemon closed on its way out.
	if reason, ok := stoppedBecause(ctx); ok {
		return TextResult(interruptedBecause(reason))
	}
	if rej.stopped != "" {
		return TextResult(interruptedBecause(rej.stopped))
	}
	// Nor one withdrawn because a call alongside it stopped the turn; the batch gives it that call's result.
	if errors.Is(context.Cause(ctx), errCallWithdrawn) {
		return TextResult(serverapi.UserInterruptedTool(name))
	}
	if rej.unattended {
		r.hooks.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(name, useID, args, unattendedDenialReason, "unattended"))
		return TextResult(serverapi.UnattendedToolUse(rej.what))
	}
	r.hooks.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(name, useID, args, rej.feedback, "user"))
	if r.subagent {
		return TextResult(serverapi.SubagentRejectedToolUse(rej.feedback))
	}
	result := TextResult(serverapi.RejectedToolUse(rej.feedback))
	result.stopsTurn = strings.TrimSpace(rej.feedback) == ""
	return result
}

// reviewDenied is a call the auto reviewer refused; the model reads the reviewer's reason, not a user's answer.
func (r *ToolRegistry) reviewDenied(name, useID string, args json.RawMessage, v *reviewVerdict) ToolResult {
	r.hooks.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(name, useID, args, v.text, "auto"))
	result := TextResult(v.text)
	if v.warning != "" {
		result.warnings = []string{v.warning}
	}
	result.stopsTurn = v.stop
	return result
}

const maxHookToolResponseBytes = 50 * 1024

func truncateForHook(s string) string {
	if len(s) <= maxHookToolResponseBytes {
		return s
	}
	return string(textutil.TruncateUTF8([]byte(s), maxHookToolResponseBytes)) + "\n[truncated]"
}

func prependContext(text string, ctx []string) string {
	var b strings.Builder
	for _, c := range ctx {
		b.WriteString(systemReminder(c))
		b.WriteString("\n\n")
	}
	b.WriteString(text)
	return b.String()
}

// systemReminder wraps hook-provided context for injection into model-facing text.
func systemReminder(s string) string { return "<system-reminder>" + s + "</system-reminder>" }

// toolErrorText keeps an interrupted tool out of the transcript as a failure, since a
// raw "context canceled" reads to the model as a transient error worth retrying.
func toolErrorText(ctx context.Context, name string, err error) string {
	if ctx.Err() != nil {
		if reason, ok := stoppedBecause(ctx); ok {
			return interruptedBecause(reason)
		}
		if !endedByUserStop(ctx) {
			return fmt.Sprintf("%s was cut off before it finished: the turn ran out of time.", name)
		}
		return serverapi.UserInterruptedTool(name)
	}
	return fmt.Sprintf("Error executing %s: %s", name, err.Error())
}

// confirmPreview is what a call's confirmation prompt shows: the tool's own
// preview, or its name and every argument, since a cut preview hides what is approved.
func confirmPreview(t ToolImpl, name string, args json.RawMessage) string {
	if p, ok := t.(confirmPreviewer); ok {
		return p.ConfirmPreview(args)
	}
	a := strings.TrimSpace(string(args))
	if a == "" || a == "{}" {
		return name
	}
	return name + " " + a
}

// parseArgs unmarshals a tool's raw JSON arguments into T.
func parseArgs[T any](raw json.RawMessage) (T, error) {
	var args T
	if err := json.Unmarshal(raw, &args); err != nil {
		return args, fmt.Errorf("parse arguments: %w", err)
	}
	return args, nil
}

// atomicWrite writes via temp-file rename; preserves permission bits because a
// rename replaces the inode and would otherwise strip +x. The unique temp name
// inside atomicfile.WriteFile also keeps concurrent subagents writing one path from
// truncating each other's in-flight temp, which a fixed suffix invited. Unique
// names mean a killed write leaves a scratch file nothing overwrites, and the
// session-store sweep never walks the user's workspace, so stale ones are
// reclaimed here — once per directory per process, since only an earlier
// killed process can have left any.
func atomicWrite(path string, data []byte) error {
	perm := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}
	return atomicWriteMode(path, data, perm)
}

// atomicWriteMode is atomicWrite leaving path at perm whatever mode it had.
func atomicWriteMode(path string, data []byte, perm os.FileMode) error {
	reclaimStaleSiblingTemps(path)
	return atomicfile.WriteFile(path, data, perm)
}
