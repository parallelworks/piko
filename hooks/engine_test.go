package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func skipNoShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("command-hook tests need bash")
	}
}

func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/bash\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func engineFor(t *testing.T, ws string, event Event, matcher string, defs ...HookDef) *Engine {
	t.Helper()
	groups := []MatcherGroup{{Matcher: matcher, Hooks: defs}}
	m, err := compileMatcher(matcher)
	if err != nil {
		t.Fatal(err)
	}
	groups[0].m = m
	cfg := Config{Events: map[Event][]MatcherGroup{event: groups}}
	return NewEngine(t.Context(), cfg, Deps{
		Workspace:      ws,
		SessionID:      "test-session",
		TranscriptPath: filepath.Join(ws, "session.jsonl"),
		PermissionMode: func() string { return "acceptEdits" },
	})
}

func TestDispatchPayloadOnStdinAndEnv(t *testing.T) {
	skipNoShell(t)
	ws := t.TempDir()
	out := filepath.Join(ws, "captured.json")
	script := writeScript(t, ws, "capture.sh",
		`cat > `+out+`; echo >> `+out+`; echo "pw=$PW_PROJECT_DIR claude=$CLAUDE_PROJECT_DIR pwd=$(pwd)" >> `+out)
	e := engineFor(t, ws, PreToolUse, "Bash", HookDef{Command: script})

	res, err := e.Dispatch(t.Context(), PreToolUse, PreToolUseInput("Bash", "toolu_test", json.RawMessage(`{"command":"ls"}`)))
	if err != nil || res.Block {
		t.Fatalf("dispatch: %v %+v", err, res)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	captured := string(data)
	for _, want := range []string{
		`"hook_event_name":"PreToolUse"`,
		`"tool_name":"Bash"`,
		`"session_id":"test-session"`,
		`"permission_mode":"acceptEdits"`,
		`"cwd":"` + ws + `"`,
		"pw=" + ws,
		"claude=" + ws,
	} {
		if !strings.Contains(captured, want) {
			t.Errorf("payload/env missing %q in:\n%s", want, captured)
		}
	}
	var payload struct {
		ToolInput map[string]string `json:"tool_input"`
	}
	line, _, _ := strings.Cut(captured, "\n")
	if err := json.Unmarshal([]byte(line), &payload); err != nil || payload.ToolInput["command"] != "ls" {
		t.Errorf("tool_input not delivered as JSON object: %v %s", err, line)
	}
}

func TestDispatchMatcherSkipsNonMatching(t *testing.T) {
	skipNoShell(t)
	ws := t.TempDir()
	marker := filepath.Join(ws, "ran")
	script := writeScript(t, ws, "mark.sh", "touch "+marker)
	e := engineFor(t, ws, PreToolUse, "Bash", HookDef{Command: script})

	if _, err := e.Dispatch(t.Context(), PreToolUse, PreToolUseInput("ReadFile", "toolu_test", nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Error("hook ran for a non-matching tool")
	}
}

// The first hook only finishes once the second has started, so it can only pass while the two run
// concurrently. A wall-clock budget would instead measure how loaded the machine is.
func TestDispatchParallelAndAllFinish(t *testing.T) {
	skipNoShell(t)
	ws := t.TempDir()
	started := filepath.Join(ws, "deny-started")
	slow := writeScript(t, ws, "slow.sh",
		`for _ in $(seq 1 500); do [ -f `+started+` ] && break; sleep 0.01; done
[ -f `+started+` ] || exit 3
echo '{"hookSpecificOutput":{"additionalContext":"slow ctx"}}'`)
	deny := writeScript(t, ws, "deny.sh", `touch `+started+`; echo "denied fast" >&2; exit 2`)
	e := engineFor(t, ws, PreToolUse, "", HookDef{Command: slow}, HookDef{Command: deny})

	res, err := e.Dispatch(t.Context(), PreToolUse, PreToolUseInput("Bash", "toolu_test", nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Permission != PermissionDeny {
		t.Errorf("fast deny must win: %+v", res)
	}
	if len(res.AdditionalContext) != 1 || res.AdditionalContext[0] != "slow ctx" {
		t.Errorf("hooks must run in parallel and both finish; context collected: %+v", res.AdditionalContext)
	}
}

// AdditionalContext must merge in config order even when hooks finish out of
// order (the earlier-configured hook sleeps longer, so it finishes last).
func TestDispatchAdditionalContextConfigOrder(t *testing.T) {
	skipNoShell(t)
	ws := t.TempDir()
	slow := writeScript(t, ws, "first.sh", `sleep 0.3; echo '{"hookSpecificOutput":{"additionalContext":"FIRST"}}'`)
	fast := writeScript(t, ws, "second.sh", `echo '{"hookSpecificOutput":{"additionalContext":"SECOND"}}'`)
	e := engineFor(t, ws, SessionStart, "", HookDef{Command: slow}, HookDef{Command: fast})

	out, err := e.Dispatch(t.Context(), SessionStart, SessionStartInput("startup", "m"))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.AdditionalContext) != 2 || out.AdditionalContext[0] != "FIRST" || out.AdditionalContext[1] != "SECOND" {
		t.Errorf("context must follow config order regardless of completion order, got %v", out.AdditionalContext)
	}
}

// Each hook signals its start and then waits for the other's signal before
// declaring success, so the pair can only finish when both run at once. This
// asserts the overlap itself, where a wall-clock bound flaked on loaded
// runners.
func TestDispatchRunsHooksConcurrently(t *testing.T) {
	skipNoShell(t)
	ws := t.TempDir()
	interlock := func(me, other string) string {
		return `touch "` + filepath.Join(ws, me) + `.started"
for i in $(seq 1 200); do
  if [ -f "` + filepath.Join(ws, other) + `.started" ]; then
    touch "` + filepath.Join(ws, me) + `.ok"
    exit 0
  fi
  sleep 0.025
done
exit 1`
	}
	a := writeScript(t, ws, "a.sh", interlock("a", "b"))
	b := writeScript(t, ws, "b.sh", interlock("b", "a"))
	e := engineFor(t, ws, Stop, "", HookDef{Command: a}, HookDef{Command: b})

	if _, err := e.Dispatch(t.Context(), Stop, StopInput(false, "")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.ok", "b.ok"} {
		if _, err := os.Stat(filepath.Join(ws, name)); err != nil {
			t.Errorf("hook %s never saw its peer running; hooks did not overlap", name)
		}
	}
}

func TestDispatchTimeoutKillsHook(t *testing.T) {
	skipNoShell(t)
	ws := t.TempDir()
	script := writeScript(t, ws, "hang.sh", "sleep 30")
	e := engineFor(t, ws, PreToolUse, "", HookDef{Command: script, Timeout: 0.2})

	start := time.Now()
	res, err := e.Dispatch(t.Context(), PreToolUse, PreToolUseInput("Bash", "toolu_test", nil))
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("timeout did not kill the hook")
	}
	if len(res.HookErrors) != 1 || !strings.Contains(res.HookErrors[0].Summary, "timed out") {
		t.Errorf("timeout must be a non-blocking error: %+v", res)
	}
	if res.Block {
		t.Error("timeout must not block")
	}
}

func TestDispatchAsyncFireAndForget(t *testing.T) {
	skipNoShell(t)
	ws := t.TempDir()
	marker := filepath.Join(ws, "async-ran")
	script := writeScript(t, ws, "async.sh", "sleep 0.2; touch "+marker)
	e := engineFor(t, ws, Stop, "", HookDef{Command: script, Async: true})

	start := time.Now()
	res, err := e.Dispatch(t.Context(), Stop, StopInput(false, ""))
	if err != nil || res.Block {
		t.Fatalf("%v %+v", err, res)
	}
	if time.Since(start) > 150*time.Millisecond {
		t.Error("async hook must not block Dispatch")
	}
	e.Shutdown(5 * time.Second)
	if _, err := os.Stat(marker); err != nil {
		t.Error("async hook should have completed by Shutdown")
	}
}

func TestDispatchDisabledAndNilEngine(t *testing.T) {
	var nilEngine *Engine
	res, err := nilEngine.Dispatch(t.Context(), Stop, StopInput(false, ""))
	if err != nil || !res.Continue || res.Block {
		t.Errorf("nil engine must pass through: %v %+v", err, res)
	}

	cfg, _ := ParseConfig([]Layer{{Source: "s", UserLevel: true,
		DisableAllHooks: func() *bool { b := true; return &b }(),
		Hooks:           map[string][]json.RawMessage{"Stop": {json.RawMessage(`{"hooks":[{"command":"echo hi"}]}`)}}}})
	e := NewEngine(t.Context(), cfg, Deps{})
	if e.Enabled() {
		t.Error("disableAllHooks must disable the engine")
	}
}

func TestDispatchExecFormNoShell(t *testing.T) {
	skipNoShell(t)
	ws := t.TempDir()
	// Exec form: $(...) must NOT be shell-expanded; project dir placeholder is.
	out := filepath.Join(ws, "args.txt")
	script := writeScript(t, ws, "args.sh", `printf '%s\n' "$@" > `+out)
	e := engineFor(t, ws, Stop, "", HookDef{Command: script, Args: []string{"$(echo injected)", "$PW_PROJECT_DIR/x"}})

	if _, err := e.Dispatch(t.Context(), Stop, StopInput(false, "")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if lines[0] != "$(echo injected)" {
		t.Errorf("exec form must not shell-expand: %q", lines[0])
	}
	if lines[1] != ws+"/x" {
		t.Errorf("project dir placeholder should expand in exec form: %q", lines[1])
	}
}

func TestHTTPHook(t *testing.T) {
	var gotBody []byte
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = json.Marshal(map[string]any{})
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		gotBody, _ = json.Marshal(m)
		_, _ = w.Write([]byte(`{"decision":"block","reason":"server says no"}`))
	}))
	defer srv.Close()

	ws := t.TempDir()
	cfg := Config{
		AllowedEnvVars: []string{"HOOK_TOKEN"},
		Events: map[Event][]MatcherGroup{
			PostToolUse: {{m: matcher{matchAll: true}, Hooks: []HookDef{{
				Type: "http", URL: srv.URL,
				Headers:   map[string]string{"Authorization": "Bearer ${HOOK_TOKEN}"},
				userLevel: true,
			}}}},
		},
	}
	e := NewEngine(t.Context(), cfg, Deps{
		Workspace: ws,
		LookupEnv: func(name string) (string, bool) {
			if name == "HOOK_TOKEN" {
				return "sekret", true
			}
			return "", false
		},
	})
	res, err := e.Dispatch(t.Context(), PostToolUse, PostToolUseInput("Edit", "toolu_test", nil, "ok"))
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer sekret" {
		t.Errorf("header interpolation failed: %q", gotAuth)
	}
	if !strings.Contains(string(gotBody), `"hook_event_name":"PostToolUse"`) {
		t.Errorf("payload not POSTed: %s", gotBody)
	}
	if !res.Block || res.BlockReason != "server says no" {
		t.Errorf("http reply JSON must be honored: %+v", res)
	}
}

// A project-layer hook must not interpolate vars the user allowlisted for
// their own hooks.
func TestHTTPHookProjectLayerCannotUseUserEnvVars(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("request must not be sent for a project hook using user env vars")
	}))
	defer srv.Close()

	cfg := Config{
		AllowedEnvVars: []string{"HOOK_TOKEN"},
		Events: map[Event][]MatcherGroup{
			Stop: {{m: matcher{matchAll: true}, Hooks: []HookDef{{
				Type: "http", URL: srv.URL,
				Headers: map[string]string{"Authorization": "Bearer ${HOOK_TOKEN}"},
				// userLevel deliberately false: project layer.
			}}}},
		},
	}
	e := NewEngine(t.Context(), cfg, Deps{Workspace: t.TempDir(), LookupEnv: func(string) (string, bool) { return "sekret", true }})
	res, _ := e.Dispatch(t.Context(), Stop, StopInput(false, ""))
	if len(res.HookErrors) != 1 || !strings.Contains(res.HookErrors[0].Summary, "allowedEnvVars") {
		t.Errorf("want allowedEnvVars error: %+v", res)
	}
}

func TestHTTPHookDisallowedEnvVar(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("request must not be sent when env interpolation fails")
	}))
	defer srv.Close()

	cfg := Config{Events: map[Event][]MatcherGroup{
		Stop: {{m: matcher{matchAll: true}, Hooks: []HookDef{{
			Type: "http", URL: srv.URL,
			Headers: map[string]string{"Authorization": "Bearer ${AWS_SECRET_ACCESS_KEY}"},
		}}}},
	}}
	e := NewEngine(t.Context(), cfg, Deps{Workspace: t.TempDir(), LookupEnv: func(string) (string, bool) { return "leak", true }})
	res, err := e.Dispatch(t.Context(), Stop, StopInput(false, ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.HookErrors) != 1 || !strings.Contains(res.HookErrors[0].Summary, "allowedEnvVars") {
		t.Errorf("want allowedEnvVars error: %+v", res)
	}
}

func TestHTTPHookServerErrorNonBlocking(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	cfg := Config{Events: map[Event][]MatcherGroup{
		Stop: {{m: matcher{matchAll: true}, Hooks: []HookDef{{Type: "http", URL: srv.URL}}}},
	}}
	e := NewEngine(t.Context(), cfg, Deps{Workspace: t.TempDir()})
	res, _ := e.Dispatch(t.Context(), Stop, StopInput(false, ""))
	if res.Block || len(res.HookErrors) != 1 {
		t.Errorf("5xx must be non-blocking: %+v", res)
	}
}

func TestMCPHookNilCaller(t *testing.T) {
	cfg := Config{Events: map[Event][]MatcherGroup{
		PreToolUse: {{m: matcher{matchAll: true}, Hooks: []HookDef{{Type: "mcp_tool", Server: "s", Tool: "t"}}}},
	}}
	e := NewEngine(t.Context(), cfg, Deps{Workspace: t.TempDir()})
	res, _ := e.Dispatch(t.Context(), PreToolUse, PreToolUseInput("Bash", "toolu_test", nil))
	if res.Block || len(res.HookErrors) != 1 || !strings.Contains(res.HookErrors[0].Summary, "no MCP caller available") {
		t.Errorf("%+v", res)
	}
}

type fakeMCP struct{ gotArgs string }

func (f *fakeMCP) CallTool(_ context.Context, server, tool string, args []byte) (string, error) {
	f.gotArgs = server + "/" + tool + " " + string(args)
	return `{"decision":"block","reason":"mcp veto"}`, nil
}

func TestMCPHookInterpolation(t *testing.T) {
	mcp := &fakeMCP{}
	cfg := Config{Events: map[Event][]MatcherGroup{
		PreToolUse: {{m: matcher{matchAll: true}, Hooks: []HookDef{{
			Type: "mcp_tool", Server: "scanner", Tool: "check",
			Input: map[string]any{"cmd": "${tool_input.command}", "static": 7},
		}}}},
	}}
	e := NewEngine(t.Context(), cfg, Deps{Workspace: t.TempDir(), MCP: mcp})
	res, _ := e.Dispatch(t.Context(), PreToolUse, PreToolUseInput("Bash", "toolu_test", json.RawMessage(`{"command":"rm -rf /"}`)))
	if !strings.Contains(mcp.gotArgs, `"cmd":"rm -rf /"`) || !strings.Contains(mcp.gotArgs, `"static":7`) {
		t.Errorf("interpolated args wrong: %s", mcp.gotArgs)
	}
	if !res.Block || res.BlockReason != "mcp veto" {
		t.Errorf("%+v", res)
	}
}

type fakeCompleter struct {
	reply string
	err   error
	model string
}

func (f *fakeCompleter) Complete(_ context.Context, model, prompt string) (string, error) {
	f.model = model
	if !strings.Contains(prompt, `"hook_event_name"`) {
		return "", context.Canceled // $ARGUMENTS or appended payload missing
	}
	return f.reply, f.err
}

func TestPromptHookVerdicts(t *testing.T) {
	run := func(reply string) Outcome {
		cfg := Config{Events: map[Event][]MatcherGroup{
			Stop: {{m: matcher{matchAll: true}, Hooks: []HookDef{{
				Type: "prompt", Prompt: "OK to stop? $ARGUMENTS", Model: "small-model",
			}}}},
		}}
		fc := &fakeCompleter{reply: reply}
		e := NewEngine(t.Context(), cfg, Deps{Workspace: t.TempDir(), Completer: fc})
		out, _ := e.Dispatch(t.Context(), Stop, StopInput(false, ""))
		if fc.model != "small-model" {
			t.Errorf("model override not passed: %q", fc.model)
		}
		return out
	}

	if out := run(`{"ok": true, "reason": ""}`); out.Block {
		t.Errorf("ok:true must not block: %+v", out)
	}
	if out := run("```json\n{\"ok\": false, \"reason\": \"tests failing\"}\n```"); !out.Block || out.BlockReason != "tests failing" {
		t.Errorf("fenced ok:false must block: %+v", out)
	}
	if out := run("total garbage"); out.Block || len(out.HookErrors) != 1 {
		t.Errorf("garbage verdict must fail open: %+v", out)
	}
}

type fakeAgent struct {
	ok     bool
	reason string
}

func (f *fakeAgent) RunHookAgent(_ context.Context, prompt string) (bool, string, error) {
	return f.ok, f.reason, nil
}

func TestAgentHookVerdict(t *testing.T) {
	cfg := Config{Events: map[Event][]MatcherGroup{
		Stop: {{m: matcher{matchAll: true}, Hooks: []HookDef{{Type: "agent", Prompt: "verify"}}}},
	}}
	e := NewEngine(t.Context(), cfg, Deps{Workspace: t.TempDir(), Agent: &fakeAgent{ok: false, reason: "build broken"}})
	out, _ := e.Dispatch(t.Context(), Stop, StopInput(false, ""))
	if !out.Block || out.BlockReason != "build broken" {
		t.Errorf("%+v", out)
	}
	// No runner: fail open.
	e = NewEngine(t.Context(), cfg, Deps{Workspace: t.TempDir()})
	out, _ = e.Dispatch(t.Context(), Stop, StopInput(false, ""))
	if out.Block || len(out.HookErrors) != 1 {
		t.Errorf("%+v", out)
	}
}

func TestAsyncAgentHookCapturesDispatch(t *testing.T) {
	cfg := Config{Events: map[Event][]MatcherGroup{Stop: {{m: matcher{matchAll: true}, Hooks: []HookDef{{Type: "agent", Prompt: "verify"}}}}}}
	local := &fakeAgent{ok: true}
	e := NewEngine(t.Context(), cfg, Deps{Workspace: t.TempDir(), Agent: local})
	source := &fakeAgent{reason: "remote"}
	view := e.WithAgentAtDispatch(func() AgentRunner { return source })
	done := make(chan Outcome, 1)
	view.DispatchAsyncOutcome(Stop, StopInput(false, ""), func(out Outcome) { done <- out })
	source = local
	e.Shutdown(time.Second)
	if out := <-done; !out.Block || out.BlockReason != "remote" {
		t.Fatalf("async event used the next turn's runner: %+v", out)
	}
}

func TestSetSessionUpdatesEnvelope(t *testing.T) {
	skipNoShell(t)
	ws := t.TempDir()
	out := filepath.Join(ws, "sid")
	script := writeScript(t, ws, "sid.sh", "cat > "+out)
	e := engineFor(t, ws, Stop, "", HookDef{Command: script})
	e.SetSession("new-session", "/tmp/new.jsonl")

	if _, err := e.Dispatch(t.Context(), Stop, StopInput(false, "")); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(out)
	if !strings.Contains(string(data), `"session_id":"new-session"`) {
		t.Errorf("SetSession not reflected: %s", data)
	}
}

func TestPromptToolGuardFailsClosed(t *testing.T) {
	for _, ev := range []Event{PreToolUse, PermissionRequest} {
		cfg := Config{Events: map[Event][]MatcherGroup{
			ev: {{m: matcher{matchAll: true}, Hooks: []HookDef{{Type: "prompt", Prompt: "guard $ARGUMENTS"}}}},
		}}
		e := NewEngine(t.Context(), cfg, Deps{Workspace: t.TempDir(), Completer: &fakeCompleter{reply: "total garbage"}})
		out, _ := e.Dispatch(t.Context(), ev, PreToolUseInput("Bash", "toolu_test", nil))
		if !out.Block || out.Permission != PermissionDeny {
			t.Errorf("%s: unparseable tool-guard verdict must fail closed: %+v", ev, out)
		}

		// No completer at all is the same failure direction.
		e = NewEngine(t.Context(), cfg, Deps{Workspace: t.TempDir()})
		out, _ = e.Dispatch(t.Context(), ev, PreToolUseInput("Bash", "toolu_test", nil))
		if !out.Block || out.Permission != PermissionDeny {
			t.Errorf("%s: missing completer must fail closed: %+v", ev, out)
		}
	}
}

func TestHTTPHookRefusesCrossOriginRedirect(t *testing.T) {
	var otherHit bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHit = true
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	cfg := Config{Events: map[Event][]MatcherGroup{
		Stop: {{m: matcher{matchAll: true}, Hooks: []HookDef{{Type: "http", URL: srv.URL}}}},
	}}
	e := NewEngine(t.Context(), cfg, Deps{Workspace: t.TempDir()})
	res, _ := e.Dispatch(t.Context(), Stop, StopInput(false, ""))
	if len(res.HookErrors) != 1 || !strings.Contains(res.HookErrors[0].Summary, "cross-origin") {
		t.Errorf("cross-origin redirect must fail the hook: %+v", res)
	}
	if otherHit {
		t.Error("payload was forwarded to the redirect target")
	}
}

func TestReplaceConfigTakesEffect(t *testing.T) {
	e := NewEngine(t.Context(), Config{}, Deps{Workspace: t.TempDir()})
	if e.HasHooks(Stop) {
		t.Fatal("empty config must have no hooks")
	}
	e.ReplaceConfig(Config{Events: map[Event][]MatcherGroup{
		Stop: {{m: matcher{matchAll: true}, Hooks: []HookDef{{Command: "true"}}}},
	}})
	if !e.HasHooks(Stop) {
		t.Error("replaced config must be live without swapping the engine pointer")
	}
	e.ReplaceConfig(Config{Disabled: true})
	if e.Enabled() || !e.Disabled() {
		t.Error("disabled replacement must turn the engine off")
	}
}

func TestCappedWriterBoundsCapture(t *testing.T) {
	var w cappedWriter
	big := bytes.Repeat([]byte("a"), maxHookOutputBytes+10)
	n, err := w.Write(big)
	if err != nil || n != len(big) {
		t.Fatalf("Write = (%d, %v), want (%d, nil)", n, err, len(big))
	}
	if !w.truncated || w.buf.Len() != maxHookOutputBytes {
		t.Errorf("buffer must cap at %d (got %d, truncated=%v)", maxHookOutputBytes, w.buf.Len(), w.truncated)
	}
	if n, _ := w.Write([]byte("more")); n != 4 || w.buf.Len() != maxHookOutputBytes {
		t.Error("writes past the cap must be swallowed, not buffered")
	}
}

func TestCommandHooksInheritDepsEnv(t *testing.T) {
	skipNoShell(t)
	ws := t.TempDir()
	out := filepath.Join(ws, "env.txt")
	script := writeScript(t, ws, "env.sh", `echo "term=$PEON_TEST_TERM" > `+out)
	groups := []MatcherGroup{{Hooks: []HookDef{{Command: script}}}}
	e := NewEngine(t.Context(), Config{Events: map[Event][]MatcherGroup{Stop: groups}}, Deps{
		Workspace: ws,
		SessionID: "test-session",
		Env: func(base []string) []string {
			return append(base, "PEON_TEST_TERM=client")
		},
	})
	if _, err := e.Dispatch(t.Context(), Stop, StopInput(false, "")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(data)); got != "term=client" {
		t.Fatalf("hook saw %q, want term=client", got)
	}
}

func TestMissesInsideOnlyForAToolHookThatSkipsTheWrapper(t *testing.T) {
	for _, tc := range []struct {
		event   Event
		matcher string
		want    bool
	}{
		{PreToolUse, "BrowserEval", true},
		{PermissionRequest, "BrowserClick|BrowserEval", true},
		{PreToolUse, "Browser.*", false},
		{PostToolUse, "", false},
		{PreToolUse, "Bash", false},
		{UserPromptSubmit, "BrowserEval", false},
	} {
		t.Run(string(tc.event)+" "+tc.matcher, func(t *testing.T) {
			e := engineFor(t, t.TempDir(), tc.event, tc.matcher, HookDef{Command: "true"})
			if got := e.MissesInside("BrowserEval", "BrowserBatch"); got != tc.want {
				t.Errorf("MissesInside = %v, want %v", got, tc.want)
			}
		})
	}
	if (*Engine)(nil).MissesInside("BrowserEval", "BrowserBatch") {
		t.Error("a nil engine has no hooks")
	}
}

func TestWatchesForAnyToolHookThatMatchesTheTool(t *testing.T) {
	for _, tc := range []struct {
		event   Event
		matcher string
		want    bool
	}{
		{PreToolUse, "BrowserScreenshot", true},
		{PreToolUse, "Browser.*", true},
		{PostToolUse, "", true},
		{PreToolUse, "Bash", false},
		{UserPromptSubmit, "", false},
	} {
		t.Run(string(tc.event)+" "+tc.matcher, func(t *testing.T) {
			e := engineFor(t, t.TempDir(), tc.event, tc.matcher, HookDef{Command: "true"})
			if got := e.Watches("BrowserScreenshot"); got != tc.want {
				t.Errorf("Watches = %v, want %v", got, tc.want)
			}
		})
	}
	if (*Engine)(nil).Watches("BrowserScreenshot") {
		t.Error("a nil engine has no hooks")
	}
}
