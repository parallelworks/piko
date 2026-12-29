package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/textutil"
)

// loadHookConfig reads, gates, and parses the hook config from all settings
// layers where the session works, which launched in launch.
func loadHookConfig(workspace, launch string) (hooks.Config, []hooks.Warning) {
	layers, trustWarns := hooks.GateProject(workspace, launch, config.HookLayers(workspace))
	cfg, warns := hooks.ParseConfig(layers)
	return cfg, append(append(config.Warnings(workspace), trustWarns...), warns...)
}

// hookStatusMsg names the hook dispatch running; empty Text means it finished.
type hookStatusMsg struct{ Text string }

// newHookEngine builds the session's hook engine from the settings snapshot.
// Returned warnings should be shown once at startup.
func newHookEngine(ctx context.Context, workspace string, agent *Agent) (*hooks.Engine, []hooks.Warning) {
	cfg, warns := loadHookConfig(workspace, workspace)
	transcript, _ := sessionFilePath(agent.sessionId)
	engine := hooks.NewEngine(ctx, cfg, hooks.Deps{
		Workspace:      workspace,
		SessionID:      agent.sessionId,
		TranscriptPath: transcript,
		PermissionMode: func() string { return agent.engine.Mode().HookString() },
		Completer:      promptCompleter{agent},
		Agent:          agentHookRunner{agent: agent},
		MCP:            mcpHookCaller{agent},
		Env:            agent.terminalEnv.Apply,
		OnHookStart: func(event string, displays []string) func() {
			label := "Running " + event + " hook"
			if len(displays) > 1 {
				label = fmt.Sprintf("Running %d %s hooks", len(displays), event)
			} else if len(displays) == 1 {
				label += ": " + truncateHookLabel(displays[0])
			}
			return agent.showHookStatus(label)
		},
	})
	return agent.checkerHooks(engine), warns
}

// showHookStatus names a hook run in the status line until end is called.
func (a *Agent) showHookStatus(label string) (end func()) {
	if a.uiSend == nil {
		return func() {}
	}
	return a.hookStatus.start(a.uiSend, label)
}

// hookStatusDelay is how long a hook runs before the status line names it, so a quick one doesn't flash.
var hookStatusDelay = time.Second

// hookStatus tracks dispatches by identity: subagents and the shell share one engine, so dispatches overlap.
type hookStatus struct {
	mu    sync.Mutex
	shown []*hookDispatch
}

type hookDispatch struct {
	label string
	ended bool
}

func (h *hookStatus) start(send func(any) bool, label string) (end func()) {
	d := &hookDispatch{label: label}
	timer := time.AfterFunc(hookStatusDelay, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !d.ended {
			h.shown = append(h.shown, d)
			send(hookStatusMsg{Text: d.label})
		}
	})
	return func() {
		timer.Stop()
		h.mu.Lock()
		defer h.mu.Unlock()
		d.ended = true
		i := slices.Index(h.shown, d)
		if i < 0 {
			return
		}
		h.shown = slices.Delete(h.shown, i, i+1)
		if i < len(h.shown) {
			return
		}
		var next hookStatusMsg
		if len(h.shown) > 0 {
			next.Text = h.shown[len(h.shown)-1].label
		}
		send(next)
	}
}

func truncateHookLabel(s string) string {
	const maxHookLabel = 48
	if len(s) <= maxHookLabel {
		return s
	}
	return string(textutil.TruncateUTF8([]byte(s), maxHookLabel)) + "…"
}

// mcpHookCaller lets mcp_tool hooks invoke the session's MCP tools. It calls
// the tool directly, bypassing the permission engine: a hook is user-
// configured code, not a model action.
type mcpHookCaller struct{ agent *Agent }

func (m mcpHookCaller) CallTool(ctx context.Context, server, tool string, args []byte) (string, error) {
	name := permissions.MCPToolPrefix + server + "__" + tool
	t, ok := m.agent.currentTools().lookup(name)
	if !ok {
		return "", fmt.Errorf("MCP tool %s is not available (server not connected or tool unknown)", name)
	}
	return t.Execute(ctx, json.RawMessage(args))
}

// promptBlockedError reports a hook rejecting the prompt, so one-shot runs exit
// non-zero; interactive turns unwrap it back to a clean stop.
type promptBlockedError struct{ reason string }

func (e promptBlockedError) Error() string { return e.reason }

// AttachHooks installs the hook engine on the agent and its tool registry.
func (a *Agent) AttachHooks(engine *hooks.Engine) {
	a.hooks = engine
	a.attachRegistryHooks()
}

// attachRegistryHooks re-points the current tool registry (and hook-aware
// tools) at the engine; called again whenever the registry is rebuilt.
func (a *Agent) attachRegistryHooks() {
	if a.hooks == nil || a.tools == nil {
		return
	}
	a.tools.hooks = a.hooks
	a.tools.access.hooks = a.hooks
	a.tools.access.notify = a.queueHookNotices
	for _, t := range a.tools.tools {
		switch tt := t.(type) {
		case *BashTool:
			tt.hooks = a.hooks
			tt.queueNotices = a.queueHookNotices
		// Monitor confirms through a Bash it holds, which an agent without Bash never registers.
		case *MonitorTool:
			tt.bash.hooks = a.hooks
			tt.bash.queueNotices = a.queueHookNotices
		case *WriteFileTool:
			tt.hooks = a.hooks
		case *EditFileTool:
			tt.hooks = a.hooks
		}
	}
}

// NotifyIdle fires the idle_prompt notification when the TUI has sat ready
// with no input for a while.
func (a *Agent) NotifyIdle() {
	if a.hooks == nil {
		return
	}
	a.hooks.DispatchAsync(hooks.Notification, hooks.NotificationInput("idle_prompt", "piko is waiting for your next prompt"))
}

// notifyConfigChange reports an in-app settings mutation (mode cycle, allowlist
// edit, model switch); the settings-file-watch variant of ConfigChange is
// dormant until pw watches config files.
func (a *Agent) notifyConfigChange(source, key, oldValue, newValue string) {
	if a.hooks == nil || oldValue == newValue {
		return
	}
	a.hooks.DispatchAsync(hooks.ConfigChange, hooks.ConfigChangeInput(source, key, oldValue, newValue))
}

// resolvePermissionRequest lets a PermissionRequest hook settle a confirmation
// before the dialog appears. resolved=false means show the dialog as usual;
// notices carry the dispatch's user-facing hook errors and system messages.
func resolvePermissionRequest(ctx context.Context, engine *hooks.Engine, tool string, args json.RawMessage, reason string) (allowed bool, feedback string, resolved bool, notices []string) {
	if !engine.HasHooks(hooks.PermissionRequest) {
		return false, "", false, nil
	}
	out, err := engine.Dispatch(ctx, hooks.PermissionRequest, hooks.PermissionRequestInput(tool, args, reason))
	notices = hookNotices(out)
	if err != nil {
		notices = append(notices, "hook error: PermissionRequest dispatch failed: "+err.Error())
	}
	switch {
	case out.Permission == hooks.PermissionDeny || out.Block || !out.Continue:
		denyReason := blockReason(out, "denied by PermissionRequest hook")
		engine.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(tool, "", args, denyReason, "hook"))
		return false, denyReason, true, notices
	case out.Permission == hooks.PermissionAllow:
		return true, "", true, notices
	default:
		return false, "", false, notices
	}
}

// notifyPermissionPrompt fires the permission_prompt notification right before
// a confirmation dialog is shown.
func notifyPermissionPrompt(engine *hooks.Engine, tool, reason string) {
	if engine == nil {
		return
	}
	engine.DispatchAsync(hooks.Notification, hooks.NotificationInput("permission_prompt", tool+" needs approval: "+reason))
}

// notePendingCommand records a custom-command expansion so the turn goroutine
// can fire UserPromptExpansion (the expansion itself happens on the TUI thread).
func (a *Agent) notePendingCommand(name, args string) {
	a.hookCtxMu.Lock()
	defer a.hookCtxMu.Unlock()
	a.pendingCommand = &pendingCommand{name: name, args: args}
}

func (a *Agent) takePendingCommand() (pendingCommand, bool) {
	a.hookCtxMu.Lock()
	defer a.hookCtxMu.Unlock()
	if a.pendingCommand == nil {
		return pendingCommand{}, false
	}
	pc := *a.pendingCommand
	a.pendingCommand = nil
	return pc, true
}

// pendingInvocation is the slash command ctx's turn's prompt was expanded from, without taking it.
func (a *Agent) pendingInvocation(ctx context.Context) string {
	a.hookCtxMu.Lock()
	defer a.hookCtxMu.Unlock()
	if a.pendingCommand != nil {
		return slashInvocationText(a.pendingCommand.name, a.pendingCommand.args)
	}
	if a.parentRoot != nil {
		return ""
	}
	return typedTurnLabel(ctx)
}

// Hooks returns the session's hook engine (nil when none is attached).
func (a *Agent) Hooks() *hooks.Engine { return a.hooks }

// dispatchHook runs a blockable event synchronously on the calling goroutine.
// A nil engine yields a pass-through outcome. A dispatch error means the
// event's guards didn't run, so it is queued as a notice rather than dropped.
func (a *Agent) dispatchHook(ctx context.Context, ev hooks.Event, in hooks.Input) hooks.Outcome {
	ctx, end := a.timeAsTools(ctx)
	defer end()
	out, err := a.hooks.Dispatch(ctx, ev, in)
	if err != nil {
		a.queueHookNotices("hook error: " + string(ev) + " dispatch failed: " + err.Error())
	}
	return out
}

// fireSessionStartAsync dispatches a mid-session SessionStart (/clear, resume,
// compact) off-thread, queueing its context and notices for the next turn
// instead of dropping them.
func (a *Agent) fireSessionStartAsync(source string) {
	if !a.startHooksHeld.Load() {
		a.dispatchSessionStart(source)
	}
}

// dispatchSessionStart runs SessionStart off-thread, closing the channel once its context and notices are queued.
func (a *Agent) dispatchSessionStart(source string) <-chan struct{} {
	done := make(chan struct{})
	dispatched := a.hooks.DispatchAsyncOutcome(hooks.SessionStart, hooks.SessionStartInput(source, a.Model()), func(out hooks.Outcome) {
		a.queueHookContext(out.AdditionalContext...)
		a.queueHookNotices(hookNotices(out)...)
		close(done)
	})
	if !dispatched {
		close(done)
	}
	return done
}

func fireInstructionsLoaded(ctx context.Context, agent *Agent) {
	if !agent.hooks.HasHooks(hooks.InstructionsLoaded) {
		return
	}
	for _, f := range CollectInstructionPaths(ctx, agent.cwd()) {
		agent.hooks.DispatchAsync(hooks.InstructionsLoaded, hooks.InstructionsLoadedInput(f, "startup"))
	}
}

// startHooks fires InstructionsLoaded/SessionStart before the first turn,
// queueing hook context for injection into it. Returned notices are shown at
// startup (printed directly in one-shot text mode).
func startHooks(ctx context.Context, agent *Agent, resumeSession *Session, printText bool) []string {
	fireInstructionsLoaded(ctx, agent)
	if !agent.hooks.HasHooks(hooks.SessionStart) {
		return nil
	}
	source := "startup"
	if resumeSession != nil {
		source = "resume"
	}
	// This runs synchronously before the TUI exists; without a line here a slow
	// hook is an unexplained blank terminal.
	fmt.Fprintln(os.Stderr, "hooks: running SessionStart hooks…")
	out := agent.dispatchHook(ctx, hooks.SessionStart, hooks.SessionStartInput(source, agent.model))
	agent.queueHookContext(out.AdditionalContext...)
	notices := hookNotices(out)
	if printText {
		for _, n := range notices {
			fmt.Fprintf(os.Stderr, "hook: %s\n", n)
		}
	}
	return notices
}

// awaitHeldStartHooks starts, at its first turn, a session created with its start hooks held, and waits for them.
// They run on the engine's context, so an interrupted turn stops waiting without cutting them short, and the next
// turn waits for the same run rather than starting another. An error is the interruption: the prompt must not go on
// to take the context the next one is owed.
func (a *Agent) awaitHeldStartHooks(ctx context.Context, emit turnEmitter) error {
	if !a.startHooksHeld.Load() && a.heldStartHooksDone == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.startHooksHeld.CompareAndSwap(true, false) {
		fireInstructionsLoaded(context.WithoutCancel(ctx), a)
		a.heldStartHooksDone = a.dispatchSessionStart("startup")
	}
	_, end := a.timeAsTools(ctx)
	defer end()
	defer a.showHookStatus("Running SessionStart hooks")()
	select {
	case <-a.heldStartHooksDone:
		a.heldStartHooksDone = nil
		for _, n := range a.drainHookNotices() {
			emit.notice("\n*" + n + "*\n")
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// fireSessionEnd runs SessionEnd hooks at CLI exit; WithoutCancel lets them
// run even when the run context was interrupted, bounded by hook timeouts.
// A session whose start hooks are still held never started, so it has no end.
func fireSessionEnd(ctx context.Context, agent *Agent, reason string) {
	if agent.startHooksHeld.Load() || !agent.hooks.HasHooks(hooks.SessionEnd) {
		return
	}
	// The alt-screen is already torn down here; without this line a slow hook
	// looks like a hung quit.
	fmt.Fprintln(os.Stderr, "hooks: running SessionEnd hooks…")
	agent.dispatchHook(context.WithoutCancel(ctx), hooks.SessionEnd, hooks.SessionEndInput(reason))
}

// hookSessionCycled updates the engine's session identity after /clear or a
// mid-session resume.
func (a *Agent) hookSessionCycled() {
	if a.hooks == nil {
		return
	}
	transcript, _ := sessionFilePath(a.sessionId)
	a.hooks.SetSession(a.sessionId, transcript)
}

// queueHookContext stores hook-provided context (e.g. from SessionStart) for
// injection into the next turn's user message. Safe from any goroutine.
func (a *Agent) queueHookContext(ctx ...string) {
	if len(ctx) == 0 {
		return
	}
	a.hookCtxMu.Lock()
	defer a.hookCtxMu.Unlock()
	a.pendingHookContext = append(a.pendingHookContext, ctx...)
}

func (a *Agent) drainHookContext() []string {
	a.hookCtxMu.Lock()
	defer a.hookCtxMu.Unlock()
	out := a.pendingHookContext
	a.pendingHookContext = nil
	return out
}

// queueHookNotices stores user-facing notices from async hook dispatches for
// display at the next turn boundary. Safe from any goroutine.
func (a *Agent) queueHookNotices(notices ...string) {
	if len(notices) == 0 {
		return
	}
	a.hookCtxMu.Lock()
	defer a.hookCtxMu.Unlock()
	a.pendingHookNotices = append(a.pendingHookNotices, notices...)
}

func (a *Agent) drainHookNotices() []string {
	a.hookCtxMu.Lock()
	defer a.hookCtxMu.Unlock()
	out := a.pendingHookNotices
	a.pendingHookNotices = nil
	return out
}

// hookNotices formats an outcome's user-facing notes (system messages and
// non-blocking hook failures) for display.
func hookNotices(out hooks.Outcome) []string {
	notices := append([]string(nil), out.SystemMessages...)
	for _, he := range out.HookErrors {
		notices = append(notices, "hook error: "+he.Summary)
	}
	return notices
}

// emitHookNotices streams an outcome's notes as display-only chunks.
func emitHookNotices(out hooks.Outcome, onChunk func(string)) {
	if onChunk == nil {
		return
	}
	for _, n := range hookNotices(out) {
		onChunk("\n*" + n + "*\n")
	}
}

// updatedPrompt decodes an UpdatedInput that replaces prompt text: either a
// JSON string or a {"prompt": "..."} object.
func updatedPrompt(raw []byte) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, true
	}
	var obj struct {
		Prompt *string `json:"prompt"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && obj.Prompt != nil {
		return *obj.Prompt, true
	}
	return "", false
}

// blockReason picks the most specific reason from a blocking outcome.
func blockReason(out hooks.Outcome, fallback string) string {
	for _, r := range []string{out.BlockReason, out.PermissionReason, out.StopReason} {
		if strings.TrimSpace(r) != "" {
			return r
		}
	}
	return fallback
}

// pendingCommand is a custom slash command expansion awaiting its
// UserPromptExpansion dispatch on the turn goroutine.
type pendingCommand struct {
	name string
	args string
}

// hookAgentState is the Agent's hook engine plus per-turn hook state.
type hookAgentState struct {
	hooks              *hooks.Engine
	hookStatus         hookStatus
	hookCtxMu          sync.Mutex
	pendingHookContext []string
	pendingHookNotices []string
	pendingCommand     *pendingCommand
	stopHookActive     bool
	consecStopBlocks   int
	// startHooksHeld marks a session whose start hooks wait for its first turn.
	startHooksHeld atomic.Bool
	// heldStartHooksDone closes once those hooks finish; nil when no turn has to wait for them. Turn goroutine only.
	heldStartHooksDone <-chan struct{}
	// reviewedHooksMu guards reviewedHooksFp: the /hooks route and the /hooks commands answer separate requests.
	reviewedHooksMu sync.Mutex
	// reviewedHooksFp is the project-hooks fingerprint /hooks last displayed, the only one /hooks trust accepts.
	reviewedHooksFp string
	// terminalEnv is the terminal of the local client that last drove the session.
	terminalEnv env.Terminal
}

func (a *Agent) noteReviewedHooks(fp string) {
	a.reviewedHooksMu.Lock()
	defer a.reviewedHooksMu.Unlock()
	a.reviewedHooksFp = fp
}

// reviewedHooks reports whether /hooks last displayed fp, and forgets an outdated review.
func (a *Agent) reviewedHooks(fp string) bool {
	a.reviewedHooksMu.Lock()
	defer a.reviewedHooksMu.Unlock()
	if a.reviewedHooksFp != fp {
		a.reviewedHooksFp = ""
		return false
	}
	return true
}
