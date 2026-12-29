package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/require"
)

func fakeConfig(t *testing.T, scenario string) Config {
	t.Helper()
	binary := fakeClaudeBinary(t, "TestClaudeSubprocess")
	return Config{Policy: allowClaude, Binary: binary, Workspace: filepath.Dir(binary), SessionID: "9fdd1f59-c989-4ff8-a5d9-777a9bfb23dd", Env: append(os.Environ(), "PW_CLAUDE_TEST_HELPER=1", "PW_CLAUDE_TEST_SCENARIO="+scenario), HookCommand: "unused",
		Authorize: func(context.Context, ToolRequest) (Decision, error) { return Decision{Behavior: "allow"}, nil }}
}

func fakeClaudeBinary(t *testing.T, subprocessTest string) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "claude")
	script := "#!/bin/sh\nexec '" + strings.ReplaceAll(executable, "'", "'\\''") + "' -test.run='" + strings.ReplaceAll(subprocessTest, "'", "'\\''") + "' -- \"$@\"\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return binary
}

func TestClaudeSubprocess(t *testing.T) {
	if os.Getenv("PW_CLAUDE_TEST_HELPER") != "1" {
		return
	}
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	args = args[1:]
	scenario := os.Getenv("PW_CLAUDE_TEST_SCENARIO")
	if len(args) == 1 && args[0] == "--version" {
		version := os.Getenv("PW_CLAUDE_TEST_VERSION")
		if path := os.Getenv("PW_CLAUDE_TEST_VERSION_FILE"); path != "" {
			data, err := os.ReadFile(path)
			if err != nil {
				os.Exit(3)
			}
			version = string(data)
		}
		if log := os.Getenv("PW_CLAUDE_TEST_VERSION_LOG"); log != "" {
			f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				os.Exit(3)
			}
			_, _ = f.WriteString("version\n")
			_ = f.Close()
		}
		if version == "" {
			os.Exit(1)
		}
		fmt.Println(version + " (Claude Code)")
		os.Exit(0)
	}
	if len(args) > 0 && args[0] == "auth" {
		if log := os.Getenv("PW_CLAUDE_TEST_AUTH_LOG"); log != "" {
			f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				os.Exit(3)
			}
			_, _ = f.WriteString("status\n")
			_ = f.Close()
			if state, _ := os.ReadFile(log + ".state"); len(state) > 0 {
				scenario = string(state)
			}
		}
		if held, ok := strings.CutPrefix(scenario, "held-"); ok {
			log := os.Getenv("PW_CLAUDE_TEST_AUTH_LOG")
			if os.WriteFile(log+".held", nil, 0600) != nil {
				os.Exit(3)
			}
			testwait.For(t, "the test to release the check", func() bool {
				_, err := os.Stat(log + ".release")
				return err == nil
			})
			scenario = held
		}
		switch scenario {
		case "slow-auth":
			time.Sleep(time.Minute) //nolint:forbidigo // outlasts the status timeout, which the test shortens.
		case "signed-out", "signed-out-zero":
			fmt.Println(`{"loggedIn":false,"authMethod":"none"}`)
			if scenario == "signed-out" {
				os.Exit(1)
			}
			os.Exit(0)
		case "auth-failure":
			os.Exit(2)
		case "malformed-auth":
			fmt.Println("invalid status")
			os.Exit(0)
		}
		method := "claude.ai"
		if scenario == "api-key" {
			method = "api_key"
		}
		fmt.Printf("{\"loggedIn\":true,\"authMethod\":%q}\n", method)
		os.Exit(0)
	}
	flag := func(name string) string {
		for i, arg := range args {
			if arg == name && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	if flag("--output-format") != "stream-json" || flag("--setting-sources") != "" {
		os.Exit(13)
	}
	if flag("--input-format") == "stream-json" && strings.Contains(strings.Join(args, " "), "--no-session-persistence") {
		runModelDiscoverySubprocess(t, scenario, flag)
		os.Exit(0)
	}
	if flag("--input-format") == "stream-json" {
		var input struct {
			Type    string `json:"type"`
			Message struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"message"`
		}
		if json.NewDecoder(os.Stdin).Decode(&input) != nil || input.Type != "user" || input.Message.Role != "user" || input.Message.Content != "hello" {
			os.Exit(20)
		}
	}
	completion := false
	for _, arg := range args {
		completion = completion || arg == "--no-session-persistence"
	}
	if completion {
		if flag("--tools") != "" || flag("--mcp-config") != `{"mcpServers":{}}` || flag("--resume") != "" || flag("--session-id") != "" || !strings.Contains(flag("--settings"), `"disableAllHooks":true`) {
			os.Exit(16)
		}
		if !strings.Contains(flag("--settings"), `"DISABLE_COMPACT":"1"`) {
			os.Exit(21)
		}
		prompt, err := io.ReadAll(os.Stdin)
		if err != nil || string(prompt) != "helper prompt" {
			os.Exit(17)
		}
		if flag("--model") != "sonnet" || flag("--effort") != "low" {
			os.Exit(18)
		}
		if scenario == "completion-system" {
			data, err := os.ReadFile(flag("--system-prompt-file"))
			if err != nil || string(data) != "helper instructions" {
				os.Exit(19)
			}
		}
	}
	if !completion {
		data, err := os.ReadFile(flag("--settings"))
		if err != nil || !strings.Contains(string(data), `"DISABLE_COMPACT":"1"`) {
			os.Exit(22)
		}
		if log := os.Getenv("PW_CLAUDE_TEST_SETTINGS_LOG"); log != "" {
			recorded, _ := json.Marshal(map[string]any{"settings": json.RawMessage(data), "NO_PROXY": os.Getenv("NO_PROXY"), "no_proxy": os.Getenv("no_proxy")})
			if os.WriteFile(log, recorded, 0600) != nil {
				os.Exit(23)
			}
		}
		var mcpConfig struct {
			MCPServers map[string]struct {
				Timeout int `json:"timeout"`
			} `json:"mcpServers"`
		}
		data, err = os.ReadFile(flag("--mcp-config"))
		if err != nil || json.Unmarshal(data, &mcpConfig) != nil || mcpConfig.MCPServers["pw"].Timeout != toolCallTimeoutMs {
			os.Exit(31)
		}
	}
	if scenario == "resume" && flag("--resume") == "" {
		os.Exit(14)
	}
	if scenario != "no-hook" && !completion {
		// macOS shows a process's environment to any other of the user's, a sandboxed one included, and the token opens the session's tools.
		if _, set := os.LookupEnv("PW_CODE_CLAUDE_HOOK_TOKEN"); set {
			os.Exit(32)
		}
		if err := ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"SessionStart"}`), io.Discard); err != nil {
			os.Exit(15)
		}
	}
	id := flag("--session-id")
	if id == "" {
		id = flag("--resume")
	}
	version, _, _ := strings.Cut(os.Getenv("PW_CLAUDE_TEST_VERSION"), " ")
	if reported, set := os.LookupEnv("PW_CLAUDE_TEST_INIT_VERSION"); set {
		version = reported
	}
	fmt.Printf("{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":%q,\"claude_code_version\":%q}\n", id, version)
	if scenario == "cancel" {
		ctx, cancel := signal.NotifyContext(t.Context(), os.Interrupt)
		defer cancel()
		<-ctx.Done()
		os.Exit(0)
	}
	if scenario == "hook-url-refused" {
		url := os.Getenv("PW_CODE_CLAUDE_HOOK_URL")
		refusal, _ := json.Marshal("PreToolUse:Bash hook error: [" + url + "]: failed; blocking because onFailure is \"block\"\nHTTP hook blocked: " + url + " does not match any pattern in allowedHttpHookUrls")
		fmt.Printf("{\"type\":\"user\",\"message\":{\"content\":[{\"type\":\"tool_result\",\"tool_use_id\":\"refused\",\"is_error\":true,\"content\":%s}]}}\n", refusal)
	}
	if scenario == "malformed" {
		fmt.Println("not json")
		os.Exit(0)
	}
	if scenario == "oversized" {
		fmt.Println(strings.Repeat("x", (16<<20)+1))
		os.Exit(0)
	}
	if scenario == "exit" {
		fmt.Fprint(os.Stderr, strings.Repeat("x", 9000))
		os.Exit(12)
	}
	fmt.Println(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}}`)
	if scenario == "missing-result" {
		os.Exit(0)
	}
	if scenario == "error" {
		fmt.Println(`{"type":"result","is_error":true,"errors":["usage limit reached"]}`)
		os.Exit(1)
	}
	fmt.Println(`{"type":"result","result":"hello","usage":{"input_tokens":4,"output_tokens":2}}`)
	os.Exit(0)
}

func TestCompleteIsolatedFromSessionToolsAndHooks(t *testing.T) {
	for _, scenario := range []string{"success", "completion-system", "api-key", "signed-out", "cancel", "malformed", "exit", "missing-result", "error"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := fakeConfig(t, scenario)
			cfg.Model, cfg.Effort = "sonnet", "low"
			cfg.Resume, cfg.TranscriptPath = true, "/must-not-resume"
			cfg.Tools = []string{"Bash"}
			cfg.MCPTools = []Tool{{Name: "must-not-execute"}}
			cfg.Authorize = nil
			if scenario == "completion-system" {
				cfg.SystemPrompt = "helper instructions"
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var events []Event
			err := Complete(ctx, cfg, "helper prompt", func(e Event) error {
				events = append(events, e)
				if scenario == "cancel" {
					cancel()
				}
				return nil
			})
			wantError := scenario != "success" && scenario != "completion-system"
			if (err != nil) != wantError {
				t.Fatalf("completion error=%v, want error=%v", err, wantError)
			}
			if !wantError && (len(events) != 3 || events[2].Usage.Input != 4 || events[2].Result != "hello") {
				t.Fatalf("completion events=%+v", events)
			}
			if (scenario == "api-key" || scenario == "signed-out") && len(events) > 0 {
				t.Fatal("started helper inference without subscription credentials")
			}
		})
	}
}

func TestEventDecodesProtocolSpecificEventFields(t *testing.T) {
	for _, input := range []string{
		`{"type":"system","subtype":"status","event":"ready"}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}}`,
		`{"type":"system","subtype":"status","response":"ready"}`,
		`{"type":"control_response","response":{"subtype":"success","request_id":"pw-input-1","response":{}}}`,
		`{"type":"user","isReplay":true,"uuid":"8de513c9-04fa-4f02-83dc-000000000001","message":{"role":"user","content":"continue"}}`,
	} {
		var event Event
		if err := json.Unmarshal([]byte(input), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "stream_event" && event.Event.Delta.Text != "hello" {
			t.Fatalf("lost streaming content: %+v", event)
		}
		if event.Type == "control_response" && event.Response.RequestID != "pw-input-1" {
			t.Fatalf("lost the answered request: %+v", event)
		}
		if event.Type == "user" {
			require.True(t, event.IsReplay)
			require.Equal(t, Blocks{{Type: "text", Text: "continue"}}, event.Message.Content)
		}
	}
	var event Event
	if err := json.Unmarshal([]byte(`{"type":"stream_event","event":"invalid"}`), &event); err == nil {
		t.Fatal("accepted a malformed streaming event")
	}
}

func TestSubscriptionStatusRecognizesSignedOutAccounts(t *testing.T) {
	for _, scenario := range []string{"signed-out", "signed-out-zero", "auth-failure", "malformed-auth", "api-key"} {
		t.Run(scenario, func(t *testing.T) {
			_, err := SubscriptionStatus(t.Context(), fakeConfig(t, scenario))
			wantSignIn := scenario == "signed-out" || scenario == "signed-out-zero"
			if err == nil || errors.Is(err, ErrSignInRequired) != wantSignIn {
				t.Fatalf("authentication error=%v, sign-in required=%v", err, wantSignIn)
			}
		})
	}
}

// countedAuthConfig logs each `claude auth status` run, which the returned func counts.
func countedAuthConfig(t *testing.T, scenario string) (Config, string, func() int) {
	t.Helper()
	cfg := fakeConfig(t, scenario)
	log := filepath.Join(t.TempDir(), "auth.log")
	cfg.Env = append(cfg.Env, "PW_CLAUDE_TEST_AUTH_LOG="+log)
	key := subscriptionCheckKey(cfg)
	t.Cleanup(func() {
		subscriptionChecks.Lock()
		delete(subscriptionChecks.latest, key)
		delete(subscriptionChecks.answered, key)
		subscriptionChecks.Unlock()
	})
	return cfg, log, func() int {
		data, _ := os.ReadFile(log)
		return strings.Count(string(data), "status\n")
	}
}

func TestCheckSubscriptionReusesARecentPass(t *testing.T) {
	cfg, log, checks := countedAuthConfig(t, "success")
	for range 2 {
		if err := CheckSubscription(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
	}
	if n := checks(); n != 1 {
		t.Fatalf("ran auth status %d times for two checks, want 1", n)
	}

	subscriptionChecks.Lock()
	subscriptionChecks.latest[subscriptionCheckKey(cfg)] = subscriptionCheck{started: time.Now().Add(-subscriptionCheckTTL), passed: true}
	subscriptionChecks.Unlock()
	if err := CheckSubscription(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if n := checks(); n != 2 {
		t.Fatalf("an expired pass ran auth status %d times in all, want 2", n)
	}

	if err := os.WriteFile(log+".state", []byte("signed-out"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := SubscriptionStatus(t.Context(), cfg); !errors.Is(err, ErrSignInRequired) {
		t.Fatalf("status error=%v, want sign-in required", err)
	}
	if err := CheckSubscription(t.Context(), cfg); !errors.Is(err, ErrSignInRequired) {
		t.Fatalf("a check after a signed-out status error=%v, want sign-in required", err)
	}
	if n := checks(); n != 4 {
		t.Fatalf("ran auth status %d times in all, want 4: a failed status must clear the pass", n)
	}
}

func TestConcurrentSubscriptionChecksShareOneStatusRun(t *testing.T) {
	cfg, _, checks := countedAuthConfig(t, "success")
	errs := make(chan error, 4)
	var wg sync.WaitGroup
	for range cap(errs) {
		wg.Go(func() { errs <- CheckSubscription(t.Context(), cfg) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := checks(); n != 1 {
		t.Fatalf("ran auth status %d times for concurrent checks, want 1", n)
	}
}

// waitedContext records that something waits for it to end, which CheckSubscription does only once it has joined or started a check.
type waitedContext struct {
	context.Context
	waited *atomic.Bool
}

func (c waitedContext) Done() <-chan struct{} {
	c.waited.Store(true)
	return c.Context.Done()
}

// joinHeldCheck holds a sign-in check open until request has joined it, then has Claude Code answer that check with scenario held and any later one with scenario next.
func joinHeldCheck(t *testing.T, cfg Config, log, held, next string, request func(context.Context) error) (earlier, later error) {
	t.Helper()
	require.NoError(t, os.WriteFile(log+".state", []byte("held-"+held), 0600))
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- CheckSubscription(t.Context(), cfg) }()
	testwait.For(t, "the first check to ask Claude Code", func() bool {
		_, err := os.Stat(log + ".held")
		return err == nil
	})
	var joined atomic.Bool
	go func() { second <- request(waitedContext{t.Context(), &joined}) }()
	testwait.For(t, "the second request to join the first check", joined.Load)

	require.NoError(t, os.WriteFile(log+".state", []byte(next), 0600))
	require.NoError(t, os.WriteFile(log+".release", nil, 0600))
	return <-first, <-second
}

func TestACheckBegunBeforeTheAccountChangedDoesNotAnswerALaterRequest(t *testing.T) {
	for name, tt := range map[string]struct {
		held, next string
		want       error
	}{
		"signed in meanwhile":               {held: "signed-out", next: "success"},
		"still signed out":                  {held: "signed-out", next: "signed-out", want: ErrSignInRequired},
		"API key to subscription meanwhile": {held: "api-key", next: "success"},
		"API key to signed out meanwhile":   {held: "api-key", next: "signed-out", want: ErrSignInRequired},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, log, checks := countedAuthConfig(t, "success")
			earlier, later := joinHeldCheck(t, cfg, log, tt.held, tt.next, func(ctx context.Context) error { return CheckSubscription(ctx, cfg) })
			require.ErrorIs(t, earlier, ErrNotSubscribed)
			require.ErrorIs(t, later, tt.want)
			require.Equal(t, 2, checks(), "the second request asks Claude Code again exactly once")
		})
	}
}

func TestAJoinedCheckThatSaysNothingAboutTheAccountIsNotRepeated(t *testing.T) {
	cfg, log, checks := countedAuthConfig(t, "success")
	earlier, later := joinHeldCheck(t, cfg, log, "auth-failure", "success", func(ctx context.Context) error { return CheckSubscription(ctx, cfg) })
	require.Error(t, earlier)
	require.Equal(t, earlier, later)
	require.Equal(t, 1, checks())
}

func TestSignInChecksThatOutlastTheMetadataLimitStillSayTheAccountIsSignedOut(t *testing.T) {
	timeout := metadataTimeout
	metadataTimeout = time.Nanosecond
	t.Cleanup(func() { metadataTimeout = timeout })
	cfg, log, checks := countedAuthConfig(t, "success")
	_, err := joinHeldCheck(t, cfg, log, "signed-out", "signed-out", func(ctx context.Context) error {
		_, err := DiscoverModels(ctx, cfg)
		return err
	})
	require.ErrorIs(t, err, ErrSignInRequired)
	require.Equal(t, 2, checks())
}

func TestSubscriptionCheckKeepsAPassWhenTheCallerGivesUp(t *testing.T) {
	cfg, _, checks := countedAuthConfig(t, "success")
	if err := CheckSubscription(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := SubscriptionStatus(ctx, cfg); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled status error=%v, want context.Canceled", err)
	}
	if err := CheckSubscription(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if n := checks(); n != 1 {
		t.Fatalf("ran auth status %d times, want 1: a canceled status must keep the pass", n)
	}
}

func TestFailedRequestChecksSignInAgain(t *testing.T) {
	cfg, _, checks := countedAuthConfig(t, "error")
	cfg.Model, cfg.Effort = "sonnet", "low"
	for range 2 {
		if err := Complete(t.Context(), cfg, "helper prompt", func(Event) error { return nil }); err == nil {
			t.Fatal("completion succeeded, want the scenario's error")
		}
	}
	if n := checks(); n != 2 {
		t.Fatalf("ran auth status %d times for two failed requests, want 2", n)
	}
}

func TestStalledSubscriptionCheckKeepsTheLastAnswer(t *testing.T) {
	timeout := subscriptionStatusTimeout
	t.Cleanup(func() { subscriptionStatusTimeout = timeout })
	cfg, log, _ := countedAuthConfig(t, "success")
	// Only a stall runs on the short timeout, which a slow machine can outlast before Claude Code answers.
	answers := func(scenario string) {
		t.Helper()
		subscriptionStatusTimeout = timeout
		require.NoError(t, os.WriteFile(log+".state", []byte(scenario), 0600))
	}
	stalls := func() {
		t.Helper()
		answers("slow-auth")
		subscriptionStatusTimeout = 200 * time.Millisecond
	}

	stalls()
	require.ErrorIs(t, CheckSubscription(t.Context(), cfg), ErrTimedOut, "a stall with no answer yet")

	answers("success")
	require.NoError(t, CheckSubscription(t.Context(), cfg))
	// A failed request makes the next check ask Claude Code again.
	_ = recheckAfterFailure(t.Context(), cfg, errors.New("request failed"))
	stalls()
	require.NoError(t, CheckSubscription(t.Context(), cfg), "a stall after a signed-in answer")
	require.False(t, recentlyPassed(subscriptionCheckKey(cfg)), "a stall is no pass, so the next check asks Claude Code again")
	_, err := SubscriptionStatus(t.Context(), cfg)
	require.ErrorIs(t, err, ErrTimedOut, "the status itself still reports the stall")

	answers("signed-out")
	require.ErrorIs(t, CheckSubscription(t.Context(), cfg), ErrSignInRequired)
	stalls()
	require.ErrorIs(t, CheckSubscription(t.Context(), cfg), ErrTimedOut, "a stall after a signed-out answer")
}

// stalledAccount is an account whose sign-in checks Claude Code leaves unanswered: each ends just past its limit, as one ending with it could still pass.
type stalledAccount struct {
	Config
	begun  atomic.Int32
	answer chan error
}

func newStalledAccount(t *testing.T) *stalledAccount {
	t.Helper()
	account := &stalledAccount{Config: fakeConfig(t, "success"), answer: make(chan error, 1)}
	account.Policy = func(context.Context) error {
		account.begun.Add(1)
		select {
		case err := <-account.answer:
			return err
		case <-time.After(subscriptionStatusTimeout + time.Nanosecond):
			return nil
		}
	}
	return account
}

// answers has the next check end at once with err, or pass when it is nil.
func (a *stalledAccount) answers(err error) { a.answer <- err }

// waits is how long a request of ctx's waits on the account's sign-in, how many checks that begins and how it ends.
func (a *stalledAccount) waits(ctx context.Context, request func(context.Context, Config) error) (time.Duration, int32, error) {
	start, begun := time.Now(), a.begun.Load()
	err := request(ctx, a.Config)
	return time.Since(start).Round(time.Second), a.begun.Load() - begun, err
}

func TestATurnWaitsOutOneStalledCheck(t *testing.T) {
	sameTurn := func(_, turn context.Context) context.Context { return turn }
	for name, test := range map[string]struct {
		later  func(outside, turn context.Context) context.Context // the context of the request after the turn's stalled check
		since  func(t *testing.T, account *stalledAccount)
		waited time.Duration
		checks int32
		want   error
	}{
		"the turn's next request": {later: sameTurn, want: ErrTimedOut},
		"the turn's next request, while another's check runs": {later: sameTurn, want: ErrTimedOut, since: func(t *testing.T, account *stalledAccount) {
			go func() { _ = CheckSubscription(t.Context(), account.Config) }()
			synctest.Wait()
		}},
		"the turn's next request, once another's check passed": {later: sameTurn, since: func(t *testing.T, account *stalledAccount) {
			account.answers(nil)
			require.NoError(t, CheckSubscription(t.Context(), account.Config))
		}},
		"a request outside the turn":                 {later: func(outside, _ context.Context) context.Context { return outside }, waited: subscriptionStatusTimeout, checks: 1, want: ErrTimedOut},
		"a turn begun within the turn, a subagent's": {later: func(_, turn context.Context) context.Context { return WaitOnceForSignIn(turn) }, waited: subscriptionStatusTimeout, checks: 1, want: ErrTimedOut},
		"work that outlives the turn":                {later: func(_, turn context.Context) context.Context { return WithoutSignInWait(turn) }, waited: subscriptionStatusTimeout, checks: 1, want: ErrTimedOut},
		"the next turn, once Claude Code answers": {later: func(outside, _ context.Context) context.Context { return WaitOnceForSignIn(outside) }, checks: 1,
			since: func(_ *testing.T, account *stalledAccount) { account.answers(nil) }},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				account := newStalledAccount(t)
				turn := WaitOnceForSignIn(t.Context())
				took, begun, err := account.waits(turn, CheckSubscription)
				require.ErrorIs(t, err, ErrTimedOut)
				require.Equal(t, subscriptionStatusTimeout, took)
				require.EqualValues(t, 1, begun)
				if test.since != nil {
					test.since(t, account)
				}
				took, begun, err = account.waits(test.later(t.Context(), turn), CheckSubscription)
				require.ErrorIs(t, err, test.want)
				require.Equal(t, test.waited, took)
				require.Equal(t, test.checks, begun)
				synctest.Sleep(2 * subscriptionStatusTimeout)
			})
		})
	}
}

func TestATurnAsksAgainWhenItsStalledCheckNoLongerStands(t *testing.T) {
	for name, since := range map[string]func(t *testing.T, turn context.Context, account *stalledAccount){
		"a request failed": func(t *testing.T, turn context.Context, account *stalledAccount) {
			_ = recheckAfterFailure(turn, account.Config, errors.New("request failed"))
		},
		"it is as old as a pass gets": func(*testing.T, context.Context, *stalledAccount) { synctest.Sleep(subscriptionCheckTTL) },
		"a later check found the account signed out": func(t *testing.T, _ context.Context, account *stalledAccount) {
			synctest.Sleep(time.Second)
			account.answers(ErrSignInRequired)
			require.ErrorIs(t, CheckSubscription(t.Context(), account.Config), ErrSignInRequired)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				account := newStalledAccount(t)
				turn := WaitOnceForSignIn(t.Context())
				require.ErrorIs(t, CheckSubscription(turn, account.Config), ErrTimedOut)
				since(t, turn, account)
				account.answers(ErrSignInRequired)
				_, begun, err := account.waits(turn, CheckSubscription)
				require.ErrorIs(t, err, ErrSignInRequired)
				require.EqualValues(t, 1, begun)
			})
		})
	}
}

func TestATurnsStalledCheckAnswersForItsAccountOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stalled, other := newStalledAccount(t), newStalledAccount(t)
		turn := WaitOnceForSignIn(t.Context())
		require.ErrorIs(t, CheckSubscription(turn, stalled.Config), ErrTimedOut)
		other.answers(nil)
		require.NoError(t, CheckSubscription(turn, other.Config))
		require.EqualValues(t, 1, other.begun.Load())
	})
}

func TestAStalledCheckLetsAnAccountLastSeenSignedInGoOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		account := newStalledAccount(t)
		account.answers(nil)
		require.NoError(t, CheckSubscription(t.Context(), account.Config))
		_ = recheckAfterFailure(t.Context(), account.Config, errors.New("request failed"))

		turn := WaitOnceForSignIn(t.Context())
		for i, request := range []struct {
			ask  func(context.Context, Config) error
			want error
		}{{CheckSubscription, nil}, {CheckSubscription, nil}, {ConfirmSubscription, ErrTimedOut}} {
			took, begun, err := account.waits(turn, request.ask)
			require.ErrorIs(t, err, request.want)
			if i == 0 {
				require.Equal(t, subscriptionStatusTimeout, took)
				continue
			}
			require.Zero(t, took)
			require.Zero(t, begun)
		}
	})
}

func TestARequestThatGivesUpLeavesItsStalledCheckToTheNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		account := newStalledAccount(t)
		turn, interrupt := context.WithTimeout(WaitOnceForSignIn(t.Context()), 5*time.Second)
		defer interrupt()
		took, _, err := account.waits(turn, CheckSubscription)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 5*time.Second, took)
		took, begun, err := account.waits(WaitOnceForSignIn(t.Context()), CheckSubscription)
		require.ErrorIs(t, err, ErrTimedOut)
		require.Equal(t, subscriptionStatusTimeout-5*time.Second, took)
		require.Zero(t, begun)
	})
}

func TestSubscriptionStatusTimeoutSaysWhatTimedOut(t *testing.T) {
	timeout := subscriptionStatusTimeout
	subscriptionStatusTimeout = 200 * time.Millisecond
	t.Cleanup(func() { subscriptionStatusTimeout = timeout })
	_, err := SubscriptionStatus(t.Context(), fakeConfig(t, "slow-auth"))
	if err == nil || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "sign-in status") {
		t.Fatalf("error=%v, want one naming the sign-in status check", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := SubscriptionStatus(ctx, fakeConfig(t, "slow-auth")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled caller's error=%v, want context.Canceled", err)
	}
}

func TestClaudeCodeInADeletedDirectorySaysTheDirectoryIsGone(t *testing.T) {
	cfg := fakeConfig(t, "success")
	cfg.Workspace = filepath.Join(t.TempDir(), "deleted")
	_, statusErr := SubscriptionStatus(t.Context(), cfg)
	runErr := runCLI(t.Context(), cfg, "hello", func(Event) error { return nil })
	for _, err := range []error{statusErr, runErr} {
		if err == nil || !strings.Contains(err.Error(), cfg.Workspace+", which no longer exists") {
			t.Errorf("error=%v, want one saying %s no longer exists", err, cfg.Workspace)
		}
	}
}

func TestSubscriptionStatusOfAClaudeThatCannotStartSaysOnlyWhy(t *testing.T) {
	cfg := fakeConfig(t, "success")
	if err := os.Chmod(cfg.Binary, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := SubscriptionStatus(t.Context(), cfg)
	if err == nil || !errors.Is(err, os.ErrPermission) || strings.Contains(err.Error(), "JSON") {
		t.Fatalf("error=%v, want only the failed start", err)
	}
}

func TestRunCLI(t *testing.T) {
	for _, scenario := range []string{"success", "resume", "api-key", "no-hook", "malformed", "oversized", "exit", "missing-result", "error"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := fakeConfig(t, scenario)
			cfg.Resume = scenario == "resume"
			var events []Event
			err := Run(t.Context(), cfg, "hello", func(e Event) error { events = append(events, e); return nil })
			wantError := scenario != "success" && scenario != "resume"
			if (err != nil) != wantError {
				t.Fatalf("Run() error=%v, wantError=%v", err, wantError)
			}
			if !wantError && (len(events) != 3 || events[2].Result != "hello") {
				t.Fatalf("events=%+v", events)
			}
			if scenario == "api-key" && len(events) != 0 {
				t.Fatal("started inference with API credentials")
			}
			if scenario == "exit" && len(err.Error()) > 8500 {
				t.Fatal("stderr diagnostics were not bounded")
			}
		})
	}
}

func TestRunInterrupt(t *testing.T) {
	cfg := fakeConfig(t, "cancel")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := Run(ctx, cfg, "hello", func(event Event) error {
		if event.Type == "system" {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
}

func TestPermissionHook(t *testing.T) {
	var got ToolRequest
	host, err := newPermissionHost(t.Context(), func(_ context.Context, input ToolRequest) (Decision, error) {
		got = input
		return Decision{Behavior: "deny", Message: "approval required"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	t.Setenv("PW_CODE_CLAUDE_HOOK_URL", host.url+"/hook")
	t.Setenv("PW_CODE_CLAUDE_HOOK_TOKEN", host.token)
	if err := ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"SessionStart"}`), io.Discard); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"make"},"tool_use_id":"call1"}`), &output); err != nil {
		t.Fatal(err)
	}
	var decision struct {
		Output struct {
			Decision string `json:"permissionDecision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(output.Bytes(), &decision); err != nil {
		t.Fatal(err)
	}
	if got.Name != "Bash" || got.ID != "call1" || decision.Output.Decision != "deny" {
		t.Fatalf("request=%+v, decision=%+v", got, decision)
	}
	t.Setenv("PW_CODE_CLAUDE_HOOK_TOKEN", "wrong")
	if err := ForwardHook(t.Context(), strings.NewReader(`{}`), io.Discard); err == nil {
		t.Fatal("accepted wrong token")
	}
	// The token's file, which pw passes now, wins over a variable an older pw passed.
	tokenFile := filepath.Join(t.TempDir(), "hook-token")
	if err := os.WriteFile(tokenFile, []byte(host.token), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PW_CODE_CLAUDE_HOOK_TOKEN_FILE", tokenFile)
	if err := ForwardHook(t.Context(), strings.NewReader(`{"hook_event_name":"SessionStart"}`), io.Discard); err != nil {
		t.Fatalf("the token's file: %v", err)
	}
	if err := os.WriteFile(tokenFile, []byte("wrong"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ForwardHook(t.Context(), strings.NewReader(`{}`), io.Discard); err == nil {
		t.Fatal("accepted a wrong token from its file")
	}
	t.Setenv("PW_CODE_CLAUDE_HOOK_TOKEN", host.token)
	t.Setenv("PW_CODE_CLAUDE_HOOK_TOKEN_FILE", filepath.Join(t.TempDir(), "missing"))
	if err := ForwardHook(t.Context(), strings.NewReader(`{}`), io.Discard); err == nil {
		t.Fatal("a missing token file fell back to the environment")
	}
	host.close()
	if err := ForwardHook(t.Context(), strings.NewReader(`{}`), io.Discard); err == nil {
		t.Fatal("lost permission host failed open")
	}
}

func TestPermissionHostRequiresStartup(t *testing.T) {
	host, err := newPermissionHost(t.Context(), func(context.Context, ToolRequest) (Decision, error) {
		t.Error("authorized before startup")
		return Decision{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, host.url+"/hook", strings.NewReader(`{"hook_event_name":"PreToolUse"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+host.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("status=%d", resp.StatusCode)
	}
}

func TestHookSubprocess(t *testing.T) {
	if os.Getenv("PW_CLAUDE_LIVE_HOOK") != "1" {
		return
	}
	if err := ForwardHook(t.Context(), os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}

func TestLiveClaudeCLI(t *testing.T) {
	if os.Getenv("PW_TEST_CLAUDE_LIVE") != "1" {
		t.Skip("set PW_TEST_CLAUDE_LIVE=1 to use a Claude subscription")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cfg := Config{Policy: allowClaude, Binary: binary, Workspace: t.TempDir(), SessionID: "8de513c9-04fa-4f02-83dc-" + fmt.Sprintf("%012x", time.Now().UnixMilli()&0xffffffffffff),
		Env: append(os.Environ(), "PW_CLAUDE_LIVE_HOOK=1"), HookCommand: "'" + executable + "' -test.run=TestHookSubprocess", Model: "haiku",
		Authorize: func(_ context.Context, r ToolRequest) (Decision, error) {
			t.Logf("tool: %s", r.Name)
			return Decision{Behavior: "allow", UpdatedInput: r.Input}, nil
		}}
	var result string
	err = Run(ctx, cfg, "Reply with exactly: pw-subscription-ok. Do not call any tools.", func(e Event) error {
		if e.Type == "result" {
			result = e.Result
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "pw-subscription-ok") {
		t.Fatalf("result=%q", result)
	}
}

func TestNativeClaudeProtocol(t *testing.T) {
	if os.Getenv("PW_TEST_CLAUDE_PROTOCOL") != "1" {
		t.Skip("set PW_TEST_CLAUDE_PROTOCOL=1 to test the installed Claude CLI with a synthetic model")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"Write", "AskUserQuestion", "Bash", "BashStop", "Read", "mcp__pw__ExitPlanMode", "mcp__pw__Stop", "mcp__pw__Boundary"} {
		t.Run(scenario, func(t *testing.T) {
			tool := scenario
			if scenario == "BashStop" {
				tool = "Bash"
			}
			workspace := t.TempDir()
			var called atomic.Bool
			var requests atomic.Int32
			var answered atomic.Bool
			var submitted atomic.Bool
			var advertised atomic.Bool
			var batchSeen, stopSeen, replayed atomic.Bool
			recorded := make(chan struct{})
			direction := UserMessage{UUID: uuid.NewString(), Content: []map[string]any{{"type": "text", "text": "streamed-direction-marker"}}}
			var updatedInstructions atomic.Bool
			target := filepath.Join(workspace, "created.txt")
			input := map[string]any{"file_path": target, "content": "from Claude"}
			if tool == "Read" {
				input = map[string]any{"file_path": target}
				if err := os.WriteFile(target, []byte("review evidence"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(tool, ToolPrefix) {
				input = map[string]any{"plan": "# Plan\n\nImplement and test."}
			}
			if tool == "AskUserQuestion" {
				input = map[string]any{"questions": []any{map[string]any{"question": "Which option?", "header": "Choice", "options": []any{map[string]any{"label": "Alpha", "description": "First option"}, map[string]any{"label": "Beta", "description": "Second option"}}, "multiSelect": false}}}
			}
			if tool == "Bash" {
				input = map[string]any{"command": "touch should-not-exist", "description": "Write a marker"}
			}
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"input_tokens":10}`)
					return
				}
				requestBody, _ := io.ReadAll(r.Body)
				if scenario == "mcp__pw__Boundary" && requests.Load() > 0 && (!bytes.Contains(requestBody, []byte("queued-direction-marker")) || !bytes.Contains(requestBody, []byte("streamed-direction-marker"))) {
					t.Error("batch context or direction did not reach the next model request")
				}
				if strings.HasPrefix(tool, ToolPrefix) {
					var request struct {
						Tools []struct {
							Name string `json:"name"`
						} `json:"tools"`
					}
					_ = json.Unmarshal(requestBody, &request)
					for _, available := range request.Tools {
						if available.Name == tool {
							advertised.Store(true)
						}
						if !strings.HasPrefix(available.Name, ToolPrefix) {
							t.Errorf("PW bridge exposed built-in tool %s", available.Name)
						}
					}
				}
				if bytes.Contains(requestBody, []byte("phase-two-prompt")) {
					updatedInstructions.Store(true)
				}
				if tool == "Read" {
					var request struct {
						Tools []struct {
							Name string `json:"name"`
						} `json:"tools"`
					}
					_ = json.Unmarshal(requestBody, &request)
					if !bytes.Contains(requestBody, []byte("reviewer-policy-test")) {
						t.Error("custom reviewer policy did not reach the model")
					}
					for _, available := range request.Tools {
						if available.Name == "Write" || available.Name == "Edit" || available.Name == "AskUserQuestion" {
							t.Errorf("restricted reviewer received tool %s", available.Name)
						}
					}
				}
				if tool == "AskUserQuestion" {
					var request struct {
						Messages []struct {
							Content json.RawMessage `json:"content"`
						} `json:"messages"`
					}
					_ = json.Unmarshal(requestBody, &request)
					for _, message := range request.Messages {
						var blocks []Block
						if json.Unmarshal(message.Content, &blocks) != nil {
							continue
						}
						for _, block := range blocks {
							if block.Type == "tool_result" && bytes.Contains(block.Content, []byte("Beta")) {
								answered.Store(true)
							}
						}
					}
				}
				n := requests.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				send := func(name string, data any) {
					encoded, _ := json.Marshal(data)
					fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, encoded)
				}
				send("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant", "model": "claude-haiku-4-5-20251001", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 10, "output_tokens": 1}}})
				reason := "end_turn"
				if n == 1 {
					reason = "tool_use"
					send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "toolu_test", "name": tool, "input": map[string]any{}}})
					encoded, _ := json.Marshal(input)
					send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(encoded)}})
				} else {
					send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
					send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "protocol-ok"}})
				}
				send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
				send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": reason, "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 10}})
				send("message_stop", map[string]any{"type": "message_stop"})
			}))
			defer model.Close()
			environment := []string{}
			for _, value := range os.Environ() {
				name, _, _ := strings.Cut(value, "=")
				if strings.HasPrefix(name, "ANTHROPIC_") || strings.HasPrefix(name, "CLAUDE_") || name == "CLAUDECODE" || name == "CLAUDE_CONFIG_DIR" {
					continue
				}
				environment = append(environment, value)
			}
			environment = append(environment, "ANTHROPIC_API_KEY=pw-protocol-test-not-a-credential", "ANTHROPIC_BASE_URL="+model.URL, "CLAUDE_CONFIG_DIR="+t.TempDir(), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "PW_CLAUDE_LIVE_HOOK=1")
			cfg := Config{Policy: allowClaude, Binary: binary, Workspace: workspace, Model: "haiku", SessionID: fmt.Sprintf("8de513c9-04fa-4f02-83dc-%012x", time.Now().UnixNano()&0xffffffffffff), Env: environment, HookCommand: "'" + executable + "' -test.run=TestHookSubprocess",
				Authorize: func(_ context.Context, request ToolRequest) (Decision, error) {
					called.Store(true)
					if request.Name != tool {
						return Decision{Behavior: "deny", Message: "unexpected tool"}, nil
					}
					if tool == "Bash" {
						return Decision{Behavior: "deny", Message: "user declined", Stop: scenario == "BashStop"}, nil
					}
					updated := request.Input
					if tool == "AskUserQuestion" {
						var v map[string]any
						_ = json.Unmarshal(updated, &v)
						v["answers"] = map[string]string{"Which option?": "Beta"}
						updated, _ = json.Marshal(v)
					}
					return Decision{Behavior: "allow", UpdatedInput: updated}, nil
				}}
			cfg.Instructions = "phase-one-prompt"
			if tool == "Read" {
				cfg.Tools, cfg.SystemPrompt, cfg.MaxTurns = []string{"Read", "Glob", "Grep", "Bash"}, "reviewer-policy-test", 3
			}
			if strings.HasPrefix(tool, ToolPrefix) {
				cfg.Tools = []string{}
				cfg.MCPTools = []Tool{{Name: strings.TrimPrefix(tool, ToolPrefix), Description: "Submit a plan for piko approval", Parameters: map[string]any{"type": "object", "properties": map[string]any{"plan": map[string]any{"type": "string"}}, "required": []string{"plan"}}, Execute: func(_ context.Context, request ToolRequest) (ToolResult, error) {
					submitted.Store(request.ID == "toolu_test" && bytes.Contains(request.Input, []byte("Implement and test")))
					return ToolResult{Text: "The user approved the plan and the session is now in auto mode.", EndTurn: scenario == "mcp__pw__Stop", EndReason: "PW stopped the tool turn"}, nil
				}}}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if scenario == "mcp__pw__Boundary" {
				cfg.Boundary = func(ctx context.Context, request BoundaryRequest) (Decision, error) {
					if request.Event == "PostToolBatch" {
						batchSeen.Store(true)
						if len(request.Calls) != 1 || request.Calls[0].ID != "toolu_test" {
							t.Errorf("batch does not name its tool call: %+v", request)
						}
						// The hook can overtake the output that carries the result, so piko waits for the result inside the boundary.
						select {
						case <-recorded:
						case <-ctx.Done():
							t.Error("the tool result was not recorded while its batch boundary waited")
						}
						if request.Send == nil {
							t.Error("the batch boundary cannot hand Claude Code direction")
						} else if err := request.Send(ctx, []UserMessage{direction}); err != nil {
							t.Errorf("hand Claude Code direction: %v", err)
						}
						return Decision{Context: "queued-direction-marker"}, nil
					}
					stopSeen.Store(request.LastAssistantMessage == "protocol-ok")
					return Decision{}, nil
				}
			}
			toolResultSeen := false
			err := runCLI(ctx, cfg, "Use the requested tool then reply.", func(e Event) error {
				if e.Type == "user" && e.IsReplay && e.UUID == direction.UUID {
					replayed.Store(true)
				}
				if e.Type == "user" {
					for _, block := range e.Message.Content {
						if block.Type == "tool_result" && block.ToolUseID == "toolu_test" && !toolResultSeen {
							toolResultSeen = true
							close(recorded)
						}
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if !called.Load() {
				t.Fatal("native tool bypassed permission host")
			}
			if scenario == "mcp__pw__Boundary" && (!batchSeen.Load() || !stopSeen.Load() || !replayed.Load() || requests.Load() != 2) {
				t.Fatalf("missing native boundary: batch=%v stop=%v direction=%v model requests=%d", batchSeen.Load(), stopSeen.Load(), replayed.Load(), requests.Load())
			}
			if strings.HasPrefix(tool, ToolPrefix) && (!toolResultSeen || !advertised.Load()) {
				t.Fatalf("PW bridge result or catalog missing: result=%v advertised=%v", toolResultSeen, advertised.Load())
			}
			if scenario == "mcp__pw__Stop" && (!submitted.Load() || requests.Load() != 1) {
				t.Fatalf("PW stop failed: executed=%v model requests=%d", submitted.Load(), requests.Load())
			}
			if tool == "Write" {
				data, err := os.ReadFile(target)
				if err != nil || string(data) != "from Claude" {
					t.Fatalf("write: %q %v", data, err)
				}
				cfg.Resume = true
				cfg.Instructions = "phase-two-prompt"
				resumed := false
				if err := runCLI(ctx, cfg, "Continue the conversation.", func(e Event) error {
					if e.Type == "system" && e.Subtype == "init" {
						resumed = e.SessionID == cfg.SessionID
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if !resumed {
					t.Fatal("native Claude did not resume the recorded session")
				}
				if !updatedInstructions.Load() {
					t.Fatal("resumed Claude retained stale permission instructions")
				}
			}
			if tool == "Bash" {
				if _, err := os.Stat(filepath.Join(workspace, "should-not-exist")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("denied command ran: %v", err)
				}
				if scenario == "BashStop" && requests.Load() != 1 {
					t.Fatal("Claude continued after a turn-ending denial")
				}
			}
			if tool == "AskUserQuestion" && !answered.Load() {
				t.Fatal("question answer did not reach the model")
			}
			if tool == "mcp__pw__ExitPlanMode" && !submitted.Load() {
				t.Fatal("native Claude did not invoke the pw plan tool")
			}
		})
	}
}

func TestClaudeCodeNeverStartsWithoutPassingItsPolicy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture is a shell script")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	marker := filepath.Join(t.TempDir(), "started")
	binary := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(binary, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0700))
	refused := errors.New("refused")
	deny := func(context.Context) error { return refused }
	_, err := SubscriptionStatus(t.Context(), Config{Binary: binary})
	require.ErrorIs(t, err, ErrNoPolicy)
	_, err = ContextWindow(t.Context(), Config{Binary: binary, Policy: deny})
	require.ErrorIs(t, err, refused)
	_, err = LoginCommand(t.Context(), "work", deny)
	require.ErrorIs(t, err, refused)
	require.NoFileExists(t, marker)
	names, err := Accounts()
	require.NoError(t, err)
	require.Equal(t, []string{"default"}, names, "a refused sign-in left an empty profile behind")
}
