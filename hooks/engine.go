package hooks

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// PromptCompleter runs one non-streaming LLM completion (prompt hooks).
type PromptCompleter interface {
	Complete(ctx context.Context, model, prompt string) (string, error)
}

// AgentRunner runs a bounded read-only mini agent and returns its verdict
// (agent hooks).
type AgentRunner interface {
	RunHookAgent(ctx context.Context, prompt string) (ok bool, reason string, err error)
}

// MCPCaller invokes an MCP tool (mcp_tool hooks). nil until MCP lands.
type MCPCaller interface {
	CallTool(ctx context.Context, server, tool string, args []byte) (string, error)
}

// Deps is everything the engine needs from the host; nil optional deps make
// the corresponding hook type fail non-blocking with a clear message.
type Deps struct {
	// Workspace is the project directory, where the session launched; Cwd is where it works, which a worktree moves.
	Workspace      string
	Cwd            string
	SessionID      string
	TranscriptPath string
	PermissionMode func() string

	Completer PromptCompleter
	Agent     AgentRunner
	MCP       MCPCaller

	LookupEnv  func(string) (string, bool)
	Env        func([]string) []string // rewrites the environment command hooks inherit
	HTTPClient *http.Client
	Logf       func(format string, args ...any)

	// OnHookStart runs as a sync dispatch begins so the host can name the
	// running hook; the dispatch calls the func it returns when it ends.
	// Cleared for async dispatches.
	OnHookStart func(event string, displays []string) (end func())
}

// Engine dispatches lifecycle events to configured hooks. Config changes take
// effect only via ReplaceConfig (/hooks trust, /hooks reload) or the next run.
type Engine struct {
	*engineState
	agentAtDispatch func() AgentRunner
}

type engineState struct {
	deps  Deps
	async sync.WaitGroup
	// asyncCtx bounds background hooks so Shutdown can kill stragglers instead
	// of orphaning them past CLI exit.
	asyncCtx    context.Context
	asyncCancel context.CancelFunc

	mu       sync.Mutex
	cfg      Config
	activity []string
}

func NewEngine(ctx context.Context, cfg Config, deps Deps) *Engine {
	if deps.HTTPClient == nil {
		// Refuse cross-origin redirects: they forward custom secret headers and
		// re-POST the payload to an unconfigured host.
		deps.HTTPClient = &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				first := via[0].URL
				if req.URL.Scheme != first.Scheme || req.URL.Host != first.Host {
					return fmt.Errorf("refusing cross-origin redirect to %s", req.URL.Host)
				}
				return nil
			},
		}
	}
	// Async hooks fire-and-forget and are only waited on at Shutdown, so they
	// detach from the request ctx's cancellation while keeping its values;
	// Shutdown cancels them explicitly.
	asyncCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	return &Engine{engineState: &engineState{cfg: cfg, deps: deps, asyncCtx: asyncCtx, asyncCancel: cancel}}
}

// WithAgentAtDispatch shares hook state but captures the dispatching agent's restrictions before async work is scheduled.
func (e *Engine) WithAgentAtDispatch(f func() AgentRunner) *Engine {
	if e == nil || e.depsSnapshot().Agent == nil {
		return e
	}
	return &Engine{engineState: e.engineState, agentAtDispatch: f}
}

// config reads the config under the lock so ReplaceConfig can't race readers.
func (e *Engine) config() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg
}

// ReplaceConfig swaps the hook config in place; the engine pointer stays stable
// so subagents holding it and in-flight async hooks are unaffected.
func (e *Engine) ReplaceConfig(cfg Config) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cfg = cfg
}

// Enabled reports whether any hook could ever fire.
func (e *Engine) Enabled() bool {
	if e == nil {
		return false
	}
	cfg := e.config()
	return !cfg.Disabled && len(cfg.Events) > 0
}

// Disabled reports whether disableAllHooks turned the whole config off.
func (e *Engine) Disabled() bool {
	return e != nil && e.config().Disabled
}

// HasHooks lets wiring skip payload construction for unconfigured events.
func (e *Engine) HasHooks(ev Event) bool {
	if e == nil {
		return false
	}
	cfg := e.config()
	return !cfg.Disabled && len(cfg.Events[ev]) > 0
}

// MissesInside reports whether a tool event's hook matches tool but not wrapper, so that it would miss a call of tool
// that runs inside wrapper.
func (e *Engine) MissesInside(tool, wrapper string) bool {
	return e.anyToolHook(func(m matcher) bool { return m.matches(tool) && !m.matches(wrapper) })
}

// Watches reports whether a hook of any tool event, PostToolUse included, matches tool.
func (e *Engine) Watches(tool string) bool {
	return e.anyToolHook(func(m matcher) bool { return m.matches(tool) })
}

func (e *Engine) anyToolHook(match func(matcher) bool) bool {
	if e == nil {
		return false
	}
	cfg := e.config()
	if cfg.Disabled {
		return false
	}
	for ev, groups := range cfg.Events {
		if spec, _ := Spec(ev); spec.MatcherField != "tool_name" {
			continue
		}
		for _, g := range groups {
			if match(g.m) {
				return true
			}
		}
	}
	return false
}

// SetSession updates the session identity after /clear or resume.
func (e *Engine) SetSession(sessionID, transcriptPath string) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.deps.SessionID = sessionID
	e.deps.TranscriptPath = transcriptPath
}

// SetCwd moves where hooks run and the cwd they read after the session enters or leaves a worktree; the project directory stays where the session launched.
func (e *Engine) SetCwd(cwd string) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.deps.Cwd = cwd
}

func (d Deps) cwd() string {
	return cmp.Or(d.Cwd, d.Workspace)
}

// Dispatch runs the event's hooks in parallel and merges their results; a nil
// engine or unconfigured event is a zero-cost pass-through. Individual hook
// failures land in Outcome.HookErrors, not the error return.
func (e *Engine) Dispatch(ctx context.Context, ev Event, in Input) (Outcome, error) {
	if e == nil {
		return Outcome{Continue: true}, nil
	}
	return e.dispatch(ctx, ev, in, e.depsSnapshot())
}

// dispatch takes an explicit deps snapshot so async dispatches can pin the
// session identity at call time (a /clear cycle must not leak the new
// session_id into the old session's SessionEnd payload).
func (e *Engine) dispatch(ctx context.Context, ev Event, in Input, deps Deps) (Outcome, error) {
	if e == nil {
		return Outcome{Continue: true}, nil
	}
	cfg := e.config()
	if cfg.Disabled || len(cfg.Events[ev]) == 0 {
		return Outcome{Continue: true}, nil
	}
	defs := cfg.select_(ev, in.MatchValue)
	if len(defs) == 0 {
		return Outcome{Continue: true}, nil
	}

	payload, err := deps.envelope(ev, in)
	if err != nil {
		return Outcome{Continue: true}, err
	}
	spec, _ := Spec(ev)

	var syncDefs []HookDef
	for _, def := range defs {
		if def.Async {
			e.runAsync(ev, def, payload)
			continue
		}
		syncDefs = append(syncDefs, def)
	}

	if len(syncDefs) > 0 && deps.OnHookStart != nil {
		displays := make([]string, len(syncDefs))
		for i, d := range syncDefs {
			displays[i] = d.Display()
		}
		if end := deps.OnHookStart(string(ev), displays); end != nil {
			defer end()
		}
	}

	// Results stay in config order (deterministic context/reason merging); the
	// completion counter feeds only the updatedInput last-finished rule.
	results := make([]hookResult, len(syncDefs))
	if len(syncDefs) == 1 {
		results[0] = e.runOne(ctx, deps, cfg, spec, syncDefs[0], payload)
	} else {
		var (
			mu       sync.Mutex
			wg       sync.WaitGroup
			finished int
		)
		for i, def := range syncDefs {
			wg.Go(func() {
				res := e.runOne(ctx, deps, cfg, spec, def, payload)
				mu.Lock()
				res.finished = finished
				finished++
				mu.Unlock()
				results[i] = res
			})
		}
		wg.Wait()
	}

	out := merge(results)
	e.recordActivity(ev, out)
	return out, nil
}

// depsSnapshot copies deps under the lock so SetSession can't race dispatches.
func (e *Engine) depsSnapshot() Deps {
	e.mu.Lock()
	d := e.deps
	e.mu.Unlock()
	if e.agentAtDispatch != nil {
		d.Agent = e.agentAtDispatch()
	}
	return d
}

func (e *Engine) runOne(ctx context.Context, deps Deps, cfg Config, spec EventSpec, def HookDef, payload []byte) (result hookResult) {
	hctx, cancel := context.WithTimeout(ctx, def.effectiveTimeout(spec))
	defer cancel()

	// Hooks run on bare wg.Go/async goroutines, so a panic in a buggy MCP tool
	// or the nested verifier agent's tool dispatch would crash the whole CLI.
	// Turn it into a non-blocking (fail-closed for guards) hook error instead.
	defer func() {
		if p := recover(); p != nil {
			result = interpret(spec.Name, def, execResult{err: fmt.Errorf("hook panicked: %v", p)})
		}
	}()

	var r execResult
	switch def.kind() {
	case "command":
		r = runCommand(hctx, deps, def, payload)
	case "http":
		// Env expansion is a user-level privilege: a project-layer hook must not
		// interpolate secrets the user allowlisted for their own hooks. The
		// per-hook allowlist gets the same gate.
		var allowed []string
		if def.userLevel {
			allowed = append(append(allowed, cfg.AllowedEnvVars...), def.AllowedEnvVars...)
		}
		r = runHTTP(hctx, deps, allowed, def, payload)
	case "mcp_tool":
		r = runMCPTool(hctx, deps, def, payload)
	case "prompt":
		r = runPrompt(hctx, deps, def, payload)
	case "agent":
		r = runAgent(hctx, deps, def, payload)
	}
	return interpret(spec.Name, def, r)
}

// effectiveTimeout resolves the timeout: explicit def value, then a shorter
// kind-specific default for LLM-backed hooks, then the event default.
func (d HookDef) effectiveTimeout(spec EventSpec) time.Duration {
	if d.Timeout > 0 {
		return time.Duration(d.Timeout * float64(time.Second))
	}
	ev := spec.timeout()
	switch d.kind() {
	case "prompt":
		return min(30*time.Second, ev)
	case "agent":
		return min(60*time.Second, ev)
	}
	return ev
}

// runAsync fires a command hook in the background, detached from turn
// cancellation but bounded by the engine's shutdown context. The exit is
// recorded in the /hooks activity log.
func (e *Engine) runAsync(ev Event, def HookDef, payload []byte) {
	spec, _ := Spec(ev)
	deps := e.depsSnapshot()
	e.async.Go(func() {
		hctx, cancel := context.WithTimeout(e.asyncCtx, def.effectiveTimeout(spec))
		defer cancel()
		r := runCommand(hctx, deps, def, payload)
		e.appendActivity(string(ev) + " (async) " + def.Display() + " → exit " + strconv.Itoa(r.exitCode))
		if deps.Logf != nil {
			deps.Logf("async hook %s (%s): exit %d", def.Display(), ev, r.exitCode)
		}
	})
}

// DispatchAsync runs an informational event's hooks in the background; the
// outcome is only logged. Shutdown waits for these like async command hooks.
func (e *Engine) DispatchAsync(ev Event, in Input) {
	e.DispatchAsyncOutcome(ev, in, nil)
}

// DispatchAsyncOutcome is DispatchAsync with the merged outcome delivered to
// fn on the background goroutine. Session identity is snapshotted at call time
// so a session cycle can't race the payload.
func (e *Engine) DispatchAsyncOutcome(ev Event, in Input, fn func(Outcome)) {
	if !e.HasHooks(ev) {
		return
	}
	spec, _ := Spec(ev)
	deps := e.depsSnapshot()
	// Background dispatches must not flash "running hook" into the host UI.
	deps.OnHookStart = nil
	// The outer bound must accommodate the slowest selected hook, not just the
	// event default, or a larger per-hook timeout is silently clamped.
	timeout := spec.timeout()
	for _, def := range e.config().select_(ev, in.MatchValue) {
		if t := def.effectiveTimeout(spec); t > timeout {
			timeout = t
		}
	}
	e.async.Go(func() {
		ctx, cancel := context.WithTimeout(e.asyncCtx, timeout)
		defer cancel()
		out, _ := e.dispatch(ctx, ev, in, deps)
		if fn != nil {
			fn(out)
		}
	})
}

// Shutdown waits (bounded) for in-flight async hooks at CLI exit, then cancels
// stragglers so their process groups are killed rather than orphaned.
func (e *Engine) Shutdown(grace time.Duration) {
	if e == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		e.async.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(grace):
		e.asyncCancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
	e.asyncCancel()
}

const maxActivityEntries = 50

func (e *Engine) recordActivity(ev Event, out Outcome) {
	entry := string(ev)
	switch {
	case !out.Continue:
		entry += " → stop: " + out.StopReason
	case out.Permission == PermissionDeny || out.Block:
		entry += " → block: " + firstLine([]byte(out.BlockReason+out.PermissionReason))
	case out.Permission != "":
		entry += " → " + string(out.Permission)
	case len(out.HookErrors) > 0:
		entry += " → error: " + out.HookErrors[0].Summary
	default:
		entry += " → ok"
	}
	e.appendActivity(entry)
}

func (e *Engine) appendActivity(entry string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.activity = append(e.activity, time.Now().Format("15:04:05")+" "+entry)
	if len(e.activity) > maxActivityEntries {
		e.activity = e.activity[len(e.activity)-maxActivityEntries:]
	}
}

// Activity returns the recent-dispatch log for /hooks.
func (e *Engine) Activity() []string {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.activity...)
}

// BindingInfo is one configured hook, for the /hooks listing.
type BindingInfo struct {
	Event   Event
	Matcher string
	Display string
	Type    string
	Timeout float64
	Source  string
}

// Bindings lists all configured hooks in event-registry order.
func (e *Engine) Bindings() []BindingInfo {
	if e == nil {
		return nil
	}
	return e.config().Bindings()
}

// Bindings lists the config's hooks in event-registry order.
func (cfg Config) Bindings() []BindingInfo {
	var out []BindingInfo
	for _, spec := range Specs {
		for _, g := range cfg.Events[spec.Name] {
			for _, d := range g.Hooks {
				out = append(out, BindingInfo{
					Event:   spec.Name,
					Matcher: g.Matcher,
					Display: d.Display(),
					Type:    d.kind(),
					Timeout: d.Timeout,
					Source:  d.source,
				})
			}
		}
	}
	return out
}
