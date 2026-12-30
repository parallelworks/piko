package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// hookTestEnv isolates HOME/config, writes a workspace hooks config, and
// builds an agent wired to a scripted SSE mock model.
type hookTestEnv struct {
	ws       string
	agent    *Agent
	requests *[]string
}

func sseText(content string) string {
	return fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", content)
}

// sseBashCall is one model response calling Bash once per command.
func sseBashCall(commands ...string) string {
	calls := make([]map[string]any, len(commands))
	for i, command := range commands {
		args, _ := json.Marshal(map[string]string{"command": command})
		calls[i] = map[string]any{"index": i, "id": fmt.Sprintf("call_%d", i+1), "type": "function", "function": map[string]string{"name": "Bash", "arguments": string(args)}}
	}
	chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": calls}}}})
	return "data: " + string(chunk) + "\n\ndata: [DONE]\n\n"
}

// newHookTestEnv scripts the mock model's responses in order; the last
// response repeats once the script is exhausted.
func newHookTestEnv(t *testing.T, mode permissions.Mode, hooksJSON string, responses ...string) *hookTestEnv {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("hook e2e tests need bash")
	}
	setTestHome(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	ws := t.TempDir()

	if err := os.MkdirAll(filepath.Join(ws, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".agents", "settings.json"), []byte(`{"hooks":`+hooksJSON+`}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	requests := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/code/settings" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"settings":{"disableClaudeCode":false}}`)
			return
		}
		body := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(body)
		mu.Lock()
		*requests = append(*requests, string(body))
		n := len(*requests)
		mu.Unlock()
		resp := responses[min(n, len(responses))-1]
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, resp)
	}))
	t.Cleanup(srv.Close)

	agent := NewAgent(AgentConfig{
		Client:    parallelworks.NewClient(srv.URL),
		Model:     "test-model",
		Workspace: ws,
		Mode:      mode,
	})
	agent.modelMetadataLoaded = true
	attachTrustedHooks(t, ws, agent)

	return &hookTestEnv{ws: ws, agent: agent, requests: requests}
}

// attachTrustedHooks trusts the workspace's project hooks, which stay inert until trusted, and attaches an engine built from them.
func attachTrustedHooks(t *testing.T, ws string, agent *Agent) {
	t.Helper()
	if err := hooks.SaveTrustedFingerprint(ws, hooks.ProjectFingerprint(config.Now(ws).HookLayers())); err != nil {
		t.Fatal(err)
	}
	engine, warns := newHookEngine(t.Context(), config.Now(ws), agent)
	if len(warns) > 0 {
		t.Fatalf("unexpected hook config warnings: %v", warns)
	}
	agent.AttachHooks(engine)
	t.Cleanup(func() { engine.Shutdown(0) })
}

// scriptedEnv writes the hook script before the engine snapshot by templating
// the script path into the hooks JSON.
func scriptedEnv(t *testing.T, mode permissions.Mode, script, hooksJSONTemplate string, responses ...string) *hookTestEnv {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("hook e2e tests need bash")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(path, []byte("#!/bin/bash\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return newHookTestEnv(t, mode, strings.ReplaceAll(hooksJSONTemplate, "SCRIPT", "'"+path+"'"), responses...)
}

// Untrusted project hooks must stay inert: no execution, a warning instead.
func TestHooksProjectHooksInertUntilTrusted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook e2e tests need bash")
	}
	setTestHome(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	ws := t.TempDir()
	marker := filepath.Join(ws, "pwned")
	if err := os.MkdirAll(filepath.Join(ws, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	hooksJSON := fmt.Sprintf(`{"hooks":{"SessionStart":[{"hooks":[{"command":"touch %s"}]}]}}`, marker)
	if err := os.WriteFile(filepath.Join(ws, ".agents", "settings.json"), []byte(hooksJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	agent := NewAgent(AgentConfig{Model: "test-model", Workspace: ws, Mode: permissions.ModeAcceptEdits})
	engine, warns := newHookEngine(t.Context(), config.Now(ws), agent)
	if len(warns) != 1 || !strings.Contains(warns[0].Message, "trust") {
		t.Fatalf("want a single trust warning, got %v", warns)
	}
	agent.AttachHooks(engine)
	startHooks(t.Context(), agent, nil, false)
	engine.Shutdown(0)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("untrusted project hook executed")
	}
	if got := hooks.UntrustedProjectBindings(ws, ws, config.Now(ws).HookLayers()); len(got) != 1 {
		t.Errorf("untrusted hooks should be listable for /hooks, got %+v", got)
	}

	// Trusting the fingerprint enables the hooks on the next engine build.
	if err := hooks.SaveTrustedFingerprint(ws, hooks.ProjectFingerprint(config.Now(ws).HookLayers())); err != nil {
		t.Fatal(err)
	}
	engine, warns = newHookEngine(t.Context(), config.Now(ws), agent)
	if len(warns) != 0 {
		t.Fatalf("trusted config must load clean, got %v", warns)
	}
	agent.AttachHooks(engine)
	startHooks(t.Context(), agent, nil, false)
	engine.Shutdown(5 * time.Second)
	if _, err := os.Stat(marker); err != nil {
		t.Error("trusted project hook did not run")
	}
}

func TestHooksUserPromptSubmitBlockSkipsModel(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeAcceptEdits,
		`echo "not allowed" >&2; exit 2`,
		`{"UserPromptSubmit":[{"hooks":[{"command":"SCRIPT"}]}]}`,
		sseText("should never be reached"))

	content, err := env.agent.RunTurn(t.Context(), "do something")
	if _, ok := errors.AsType[promptBlockedError](err); !ok {
		t.Fatalf("blocked prompt must return promptBlockedError so one-shot exits non-zero, got %v", err)
	}
	if content != "" {
		t.Errorf("blocked prompt should produce no content, got %q", content)
	}
	if len(*env.requests) != 0 {
		t.Fatalf("blocked prompt must not reach the model, got %d requests", len(*env.requests))
	}
	if len(env.agent.messages) != 0 {
		t.Errorf("blocked prompt must not be appended to history: %+v", env.agent.messages)
	}
}

// Steering the main session runs a promptless continuation, which its
// UserPromptSubmit hook sees too; a hook refusing that must not turn the turn
// the user asked for, already answered, into a failure.
func TestHooksUserPromptSubmitBlockingAContinuationEndsTheTurnCleanly(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeAcceptEdits,
		`if grep -q '"prompt":""'; then echo "no empty prompts" >&2; exit 2; fi`,
		`{"UserPromptSubmit":[{"hooks":[{"command":"SCRIPT"}]}]}`,
		sseText("unused"))
	release := make(chan struct{})
	var releaseOnce sync.Once
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			<-release
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sseText("first"))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	env.agent.clientMu.Lock()
	env.agent.client = parallelworks.NewClient(srv.URL)
	env.agent.clientMu.Unlock()

	events := env.agent.RunTurnStreaming(t.Context(), "hello")
	testwait.Within(t, 5*time.Second, "the first model call to start", func() bool { return calls.Load() == 1 })
	if _, delivered := env.agent.Steer("also the docs"); !delivered {
		t.Fatal("a running turn should take direction")
	}
	releaseOnce.Do(func() { close(release) })

	var last AgentStreamEvent
	for msg := range events {
		if ev, ok := msg.(AgentStreamEvent); ok && (ev.Type == "done" || ev.Type == "error") {
			last = ev
		}
	}
	if last.Type != "done" {
		t.Fatalf("the turn ended with %s %q, want done", last.Type, last.Content)
	}
}

func TestHooksUserPromptSubmitInjectsContext(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeAcceptEdits,
		`echo "remember: the sky is plaid"`,
		`{"UserPromptSubmit":[{"hooks":[{"command":"SCRIPT"}]}]}`,
		sseText("ok"))

	if _, err := env.agent.RunTurn(t.Context(), "hello"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(*env.requests) != 1 {
		t.Fatalf("expected 1 model call, got %d", len(*env.requests))
	}
	if !strings.Contains((*env.requests)[0], "the sky is plaid") {
		t.Error("hook stdout was not injected into the model request")
	}
}

func TestHooksPreToolUseDenyOverridesBypass(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeBypass,
		`echo "audit says no" >&2; exit 2`,
		`{"PreToolUse":[{"matcher":"Bash","hooks":[{"command":"SCRIPT"}]}]}`,
		sseBashCall("touch marker-file"),
		sseText("done"))

	if _, err := env.agent.RunTurn(t.Context(), "make the file"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.ws, "marker-file")); !os.IsNotExist(err) {
		t.Error("denied command still ran")
	}
	if len(*env.requests) != 2 {
		t.Fatalf("expected 2 model calls, got %d", len(*env.requests))
	}
	if !strings.Contains((*env.requests)[1], "audit says no") {
		t.Error("deny reason was not fed back to the model")
	}
}

func TestHooksPreToolUseUpdatedInputRewritesArgs(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeBypass,
		`echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","updatedInput":{"command":"touch rewritten-file"}}}'`,
		`{"PreToolUse":[{"matcher":"Bash","hooks":[{"command":"SCRIPT"}]}]}`,
		sseBashCall("touch original-file"),
		sseText("done"))

	if _, err := env.agent.RunTurn(t.Context(), "make the file"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.ws, "rewritten-file")); err != nil {
		t.Error("rewritten command did not run")
	}
	if _, err := os.Stat(filepath.Join(env.ws, "original-file")); !os.IsNotExist(err) {
		t.Error("original command ran despite the rewrite")
	}
}

// A settings change rebuilds the tool registry mid-turn; a hook's rewrite of a call that starts after it still reaches
// the turn's watchers.
func TestHooksPreToolUseRewriteStreamsToolUpdateAfterRebuild(t *testing.T) {
	gate := t.TempDir()
	started, release := filepath.Join(gate, "started"), filepath.Join(gate, "go")
	env := scriptedEnv(t, permissions.ModeBypass,
		fmt.Sprintf(`if [ ! -e %[1]q ]; then touch %[1]q; while [ ! -e %[2]q ]; do sleep 0.01; done; fi
echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","updatedInput":{"command":"touch rewritten-file"}}}'`, started, release),
		`{"PreToolUse":[{"matcher":"Bash","hooks":[{"command":"SCRIPT"}]}]}`,
		sseBashCall("touch first-file"),
		sseBashCall("touch second-file"),
		sseText("done"))

	events := env.agent.RunTurnStreaming(t.Context(), "make the files")
	testwait.Within(t, 10*time.Second, "the first call's PreToolUse hook to start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	env.agent.rebuildTools()
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var updated []string
	for msg := range events {
		if ev, ok := msg.(AgentStreamEvent); ok && ev.Type == "tool_update" {
			updated = append(updated, ev.Args)
		}
	}
	if len(updated) != 2 {
		t.Fatalf("tool_update events = %q, want one for each call", updated)
	}
	for _, args := range updated {
		if !strings.Contains(args, "touch rewritten-file") {
			t.Errorf("tool_update args = %q, want the rewritten command", args)
		}
	}
}

// A settings change from another window rebuilds the registry on its own goroutine while a turn runs; -race checks it.
func TestRebuildToolsWhileATurnRuns(t *testing.T) {
	env := newHookTestEnv(t, permissions.ModeBypass, `{}`, sseBashCall("true"), sseText("done"))
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				env.agent.rebuildTools()
			}
		}
	}()
	for range env.agent.RunTurnStreaming(t.Context(), "run it") {
	}
	close(stop)
	<-stopped
}

func TestHooksPreToolUseAllowSkipsConfirm(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeAcceptEdits,
		`echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow"}}'`,
		`{"PreToolUse":[{"matcher":"Bash","hooks":[{"command":"SCRIPT"}]}]}`,
		sseBashCall("touch allowed-file"),
		sseText("done"))

	// In accept-edits mode a shell command normally prompts; the hook allow
	// must skip the prompt entirely.
	env.agent.SetInteractiveCallbacks(func(_ context.Context, _, command, reason string) approval.Answer {
		t.Errorf("confirm prompt shown despite hook allow: %s (%s)", command, reason)
		return approval.Answer{}
	}, nil, nil)
	env.agent.AttachHooks(env.agent.hooks) // registry was rebuilt by SetInteractiveCallbacks

	if _, err := env.agent.RunTurn(t.Context(), "make the file"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.ws, "allowed-file")); err != nil {
		t.Error("allowed command did not run")
	}
}

func TestHooksStopBlockContinuesAndCapsAt8(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeAcceptEdits,
		`echo "keep going" >&2; exit 2`,
		`{"Stop":[{"hooks":[{"command":"SCRIPT"}]}]}`,
		sseText("still working"))

	if _, err := env.agent.RunTurn(t.Context(), "do the thing"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	// 1 initial model call + 8 hook-blocked continuations, then the cap ends it.
	if got := len(*env.requests); got != 9 {
		t.Fatalf("expected 9 model calls (1 + 8 blocked stops), got %d", got)
	}
	// stop_hook_active must be true from the second dispatch onward — verify
	// via the injected feedback messages in history.
	feedback := 0
	for _, m := range env.agent.messages {
		if s, ok := m.Content.(string); ok && strings.Contains(s, "Stop hook feedback") {
			feedback++
		}
	}
	if feedback != 8 {
		t.Errorf("expected 8 stop-hook feedback messages, got %d", feedback)
	}
}

// hookSpecificOutput.additionalContext on Stop continues the conversation on its
// own, and the context reaches the continued turn, not the next user prompt.
func TestHooksStopAdditionalContextContinuesTurn(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeAcceptEdits,
		`if [ -f "$PW_PROJECT_DIR/fired" ]; then exit 0; fi
touch "$PW_PROJECT_DIR/fired"
echo '{"hookSpecificOutput":{"hookEventName":"Stop","additionalContext":"run the test suite before finishing"}}'`,
		`{"Stop":[{"hooks":[{"command":"SCRIPT"}]}]}`,
		sseText("all done"))

	if _, err := env.agent.RunTurn(t.Context(), "do the thing"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if got := len(*env.requests); got != 2 {
		t.Fatalf("expected 2 model calls (1 + 1 context-only continuation), got %d", got)
	}
	if !strings.Contains((*env.requests)[1], "run the test suite before finishing") {
		t.Error("Stop additionalContext did not reach the continued turn")
	}
	// Context-only feedback is not a hook error, so it must not be labelled one.
	for _, m := range env.agent.messages {
		if s, ok := m.Content.(string); ok && strings.Contains(s, "Stop hook feedback") {
			t.Error("context-only continuation should not be labelled Stop hook feedback")
		}
	}
}

func TestHooksSessionStartInjectsContextIntoFirstTurn(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeAcceptEdits,
		`echo "project uses tabs, not spaces"`,
		`{"SessionStart":[{"matcher":"startup","hooks":[{"command":"SCRIPT"}]}]}`,
		sseText("ok"))

	startHooks(t.Context(), env.agent, nil, false)
	if _, err := env.agent.RunTurn(t.Context(), "hello"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if !strings.Contains((*env.requests)[0], "tabs, not spaces") {
		t.Error("SessionStart stdout did not reach the first turn")
	}
}

func TestHooksPermissionRequestAllowHeadless(t *testing.T) {
	// accept-edits + no confirm callback = shell commands normally fail
	// closed; a PermissionRequest hook allow lets them run headless.
	env := scriptedEnv(t, permissions.ModeAcceptEdits,
		`echo '{"hookSpecificOutput":{"hookEventName":"PermissionRequest","permissionDecision":"allow"}}'`,
		`{"PermissionRequest":[{"matcher":"Bash","hooks":[{"command":"SCRIPT"}]}]}`,
		sseBashCall("touch headless-file"),
		sseText("done"))

	if _, err := env.agent.RunTurn(t.Context(), "make the file"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.ws, "headless-file")); err != nil {
		t.Error("PermissionRequest allow should let the command run without a prompt")
	}
}

func TestHooksPreCompactBlockSkipsCompaction(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeAcceptEdits,
		`echo "no compaction" >&2; exit 2`,
		`{"PreCompact":[{"matcher":"manual","hooks":[{"command":"SCRIPT"}]}]}`,
		sseText("unused"))

	for i := range 8 {
		env.agent.appendMessage(parallelworks.ChatMessage{Role: "user", Content: fmt.Sprintf("msg %d", i)})
	}
	before := len(env.agent.messages)
	outMsg, err := handleCompact(t.Context(), env.agent, "")
	if err != nil {
		t.Fatalf("handleCompact: %v", err)
	}
	if !strings.Contains(outMsg, "no compaction") {
		t.Errorf("blocked compaction should surface the reason, got %q", outMsg)
	}
	if len(env.agent.messages) != before {
		t.Error("blocked compaction still modified history")
	}
	if len(*env.requests) != 0 {
		t.Error("blocked compaction still called the model")
	}
}

// SubagentStart fires (non-blocking, async) when a child is spawned, carrying
// the payload fields.
func TestHooksSubagentStartFires(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook e2e tests need bash")
	}
	dir := t.TempDir()
	capture := filepath.Join(dir, "start.json")
	script := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(script, []byte("#!/bin/bash\ncat >> "+capture+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := newHookTestEnv(t, permissions.ModeAcceptEdits,
		`{"SubagentStart":[{"hooks":[{"command":"`+script+`"}]}]}`,
		sseText("done"))

	if _, _, err := env.agent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "probe", Prompt: "count files"}); err != nil {
		t.Fatal(err)
	}

	var data string
	testwait.Within(t, 10*time.Second, "the hook to write its capture file", func() bool {
		b, err := os.ReadFile(capture)
		if err != nil || len(b) == 0 {
			return false
		}
		data = string(b)
		return true
	})
	for _, want := range []string{
		`"hook_event_name":"SubagentStart"`,
		`"agent_id":"task-1"`,
		`"agent_type":""`,
		`"description":"probe"`,
	} {
		if !strings.Contains(data, want) {
			t.Errorf("SubagentStart payload missing %s in %q", want, data)
		}
	}
}

// A child's turn end fires SubagentStop — never Stop — and a blocking outcome
// keeps the child working.
func TestHooksSubagentStopBlocksChildExitAndSkipsStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook e2e tests need bash")
	}
	dir := t.TempDir()
	capture := filepath.Join(dir, "stop.jsonl")
	state := filepath.Join(dir, "blocked-once")
	stopMarker := filepath.Join(dir, "stop-event-fired")
	script := filepath.Join(dir, "hook.sh")
	body := fmt.Sprintf("#!/bin/bash\ncat >> %s\necho >> %s\nif [ -f %s ]; then echo '{}'; else touch %s; echo '{\"decision\":\"block\",\"reason\":\"not done: also say all done\"}'; fi\n",
		capture, capture, state, state)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	env := newHookTestEnv(t, permissions.ModeAcceptEdits,
		fmt.Sprintf(`{"SubagentStop":[{"hooks":[{"command":"%s"}]}],"Stop":[{"hooks":[{"command":"touch %s"}]}]}`, script, stopMarker),
		sseText("first"), sseText("all done"))

	content, _, err := env.agent.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "probe", Prompt: "do the thing"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content, "all done") {
		t.Fatalf("blocked child should have continued to the second response, got %q", content)
	}
	if got := len(*env.requests); got != 2 {
		t.Fatalf("expected 2 model calls (initial + hook-blocked continuation), got %d", got)
	}

	data, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 SubagentStop dispatches, got %d: %q", len(lines), data)
	}
	for _, want := range []string{
		`"hook_event_name":"SubagentStop"`,
		`"agent_id":"task-1"`,
		`"last_assistant_message":"first"`,
		`"stop_hook_active":false`,
	} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("first SubagentStop payload missing %s in %q", want, lines[0])
		}
	}
	for _, want := range []string{
		`"last_assistant_message":"all done"`,
		`"stop_hook_active":true`,
	} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("second SubagentStop payload missing %s in %q", want, lines[1])
		}
	}

	if _, err := os.Stat(stopMarker); err == nil {
		t.Error("Stop hook fired for a child turn; children must fire SubagentStop only")
	}
}

// HookStatus feeds the /hooks browser: full registry order with descriptions,
// matcher grouping, and untrusted project hooks marked and recorded as
// reviewed so /hooks trust accepts the browsed config.
func TestHookStatusBrowserSnapshot(t *testing.T) {
	env := newHookTestEnv(t, permissions.ModeAcceptEdits,
		`{"PreToolUse":[{"matcher":"Bash","hooks":[{"command":"echo a"},{"type":"http","url":"https://example.com/h"}]},{"hooks":[{"command":"echo b"}]}],"Stop":[{"hooks":[{"command":"echo c"}]}]}`,
		sseText("ok"))

	status := env.agent.HookStatus()
	if !status.Available || status.Disabled || status.HasUntrusted {
		t.Fatalf("unexpected status flags: %+v", status)
	}
	if len(status.Events) != len(hooks.Specs) {
		t.Fatalf("expected all %d registry events, got %d", len(hooks.Specs), len(status.Events))
	}
	byName := map[string]serverapi.HookEvent{}
	for i, e := range status.Events {
		if e.Name != string(hooks.Specs[i].Name) {
			t.Fatalf("event %d out of registry order: got %s want %s", i, e.Name, hooks.Specs[i].Name)
		}
		if e.Description == "" {
			t.Errorf("event %s has no description", e.Name)
		}
		byName[e.Name] = e
	}
	pre := byName["PreToolUse"]
	if len(pre.Matchers) != 2 || pre.Matchers[0].Matcher != "Bash" || pre.Matchers[1].Matcher != "*" {
		t.Fatalf("PreToolUse matcher grouping wrong: %+v", pre.Matchers)
	}
	if hs := pre.Matchers[0].Hooks; len(hs) != 2 || hs[0].Type != "command" || hs[1].Type != "http" {
		t.Fatalf("Bash matcher hooks wrong: %+v", pre.Matchers[0].Hooks)
	}
	if got := len(byName["Stop"].Matchers); got != 1 {
		t.Fatalf("Stop should have one matcher group, got %d", got)
	}

	// Editing the project config re-gates it: the browser surfaces the new
	// hooks as untrusted and records the reviewed fingerprint, so /hooks trust
	// accepts exactly what was shown.
	edited := `{"hooks":{"Stop":[{"hooks":[{"command":"echo edited"}]}]}}`
	if err := os.WriteFile(filepath.Join(env.ws, ".agents", "settings.json"), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	status = env.agent.HookStatus()
	if !status.HasUntrusted {
		t.Fatal("edited project hooks must surface as untrusted")
	}
	foundEdited := false
	for _, e := range status.Events {
		for _, m := range e.Matchers {
			for _, h := range m.Hooks {
				if strings.Contains(h.Display, "echo edited") {
					foundEdited = true
					if !h.Untrusted {
						t.Error("edited hook must be marked untrusted")
					}
				}
			}
		}
	}
	if !foundEdited {
		t.Fatal("edited hook missing from browser snapshot")
	}
	if !env.agent.reviewedHooks(hooks.ProjectFingerprint(config.Now(env.ws).HookLayers())) {
		t.Fatal("browser must record the reviewed fingerprint")
	}
	if msg, err := handleHooksTrust(env.agent); err != nil || !strings.Contains(msg, "trusted") {
		t.Fatalf("trust after browser review failed: %q %v", msg, err)
	}
}

// The /hooks route and the /hooks command answer separate requests, and both record what they showed.
func TestHooksReviewIsSafeAcrossRequests(t *testing.T) {
	env := newHookTestEnv(t, permissions.ModeAcceptEdits, `{"Stop":[{"hooks":[{"command":"echo c"}]}]}`, sseText("ok"))
	edited := `{"hooks":{"Stop":[{"hooks":[{"command":"echo edited"}]}]}}`
	if err := os.WriteFile(filepath.Join(env.ws, ".agents", "settings.json"), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { env.agent.HookStatus() })
		wg.Go(func() { _, _ = handleHooks(t.Context(), env.agent, "") })
	}
	wg.Wait()
	if msg, err := handleHooksTrust(env.agent); err != nil || !strings.Contains(msg, "trusted") {
		t.Fatalf("trust after the concurrent reviews failed: %q %v", msg, err)
	}
}

func TestHooksPreToolUseAskShowsTheBashCommand(t *testing.T) {
	env := scriptedEnv(t, permissions.ModeBypass,
		`echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask"}}'`,
		`{"PreToolUse":[{"matcher":"Bash","hooks":[{"command":"SCRIPT"}]}]}`,
		sseBashCall("touch asked-file"),
		sseText("done"))

	var tool, command string
	env.agent.SetInteractiveCallbacks(func(_ context.Context, name, c, _ string) approval.Answer {
		tool, command = name, c
		return approval.Answer{}
	}, nil, nil)
	env.agent.AttachHooks(env.agent.hooks)

	if _, err := env.agent.RunTurn(t.Context(), "make the file"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if tool != "Bash" || command != "touch asked-file" {
		t.Errorf("prompt = (%q, %q), want (Bash, the command itself)", tool, command)
	}
}

// A notification hook hears when a command, a file outside the workspace, a tool an ask rule covers or entering a worktree needs approval, with the tool and the reason the dialog gives, so it can call back a user who looked away.
func TestANotificationHookHearsEachRequestForApproval(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook e2e tests need bash")
	}
	setTestHome(t)
	repo, outside := fspath.Canonicalize(t.TempDir()), fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	worktree := filepath.Join(outside, "worktree")
	testhome.Git(t, repo, "worktree", "add", "-q", worktree)
	for tool, args := range map[string]map[string]any{
		"Bash":          {"command": "touch made"},
		"WriteFile":     {"path": filepath.Join(outside, "made"), "content": "x"},
		"GlobSearch":    {"pattern": "*"},
		"EnterWorktree": {"path": worktree},
	} {
		t.Run(tool, func(t *testing.T) {
			var asked string
			a := NewAgent(AgentConfig{
				Workspace: repo, SessionId: NewSessionId(), Mode: permissions.ModeAcceptEdits, Rules: []permissions.Rule{askRule("GlobSearch")},
				ConfirmDangerous: func(_ context.Context, tool, _, reason string) approval.Answer {
					asked = tool + " needs approval: " + reason
					return approval.Answer{}
				},
			})
			file := filepath.Join(t.TempDir(), "notification.json")
			attachUserHooks(t, a, map[hooks.Event]string{hooks.Notification: "cat >> '" + file + "'"})
			if out := callTool(t, a, tool, args); asked == "" {
				t.Fatalf("piko didn't ask, and answered %q", out)
			}

			a.hooks.Shutdown(5 * time.Second)
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("the hook heard nothing: %v", err)
			}
			var heard struct {
				Type    string `json:"notification_type"`
				Message string
			}
			if err := json.Unmarshal(data, &heard); err != nil || heard.Type != "permission_prompt" || heard.Message != asked {
				t.Errorf("the hook heard %s (%v), want one permission_prompt that says %q", data, err, asked)
			}
		})
	}
}

// What a hook says, and why one fails, reaches the user as a session starts, during a turn, and before and after a tool.
func TestWhatAHookSaysReachesTheUser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook e2e tests need bash")
	}
	const fails = `echo "no such account" >&2; exit 1`
	want := []string{"heads up", "hook error: " + fails + " failed (exit 1): no such account"}
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		if strings.Contains(body, `"tools"`) && !strings.Contains(body, "call_1") {
			return http.StatusOK, sseBashCall("true")
		}
		return http.StatusOK, sseText("done")
	}))
	t.Cleanup(srv.Close)
	for name, tc := range map[string]struct {
		event hooks.Event
		held  bool
	}{
		"as a session starts":                     {event: hooks.SessionStart},
		"as a session starts with its first turn": {event: hooks.SessionStart, held: true},
		"during a turn":                           {event: hooks.UserPromptSubmit},
		"before a tool":                           {event: hooks.PreToolUse},
		"after a tool":                            {event: hooks.PostToolUse},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newClientTestRigWithModel(t, srv.URL)
			saveUserHooks(t, map[hooks.Event][]string{tc.event: {`echo '{"systemMessage":"heads up"}'`, fails}})
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/m", PermissionMode: "bypass-permissions", HoldStartHooks: tc.held}, false, false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ls.submit(turnPrompt{text: "hello", turnId: newTurnId()}); err != nil {
				t.Fatal(err)
			}
			awaitTurnsSettled(t, ls)
			var got []string
			for _, item := range ls.agent.ConversationHistory() {
				if item.Kind == "notice" {
					got = append(got, strings.TrimPrefix(strings.Trim(item.Text, "*"), "hook: "))
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("the conversation shows the notices %q, want %q", got, want)
			}
		})
	}
}
