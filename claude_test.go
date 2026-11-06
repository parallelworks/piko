package code

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/internal/testwait"
	"github.com/stretchr/testify/require"
)

func TestClaudeBackendModels(t *testing.T) {
	for _, tt := range []struct {
		backend, model string
		resume         bool
		want           string
		fails          bool
	}{
		{"claude-code", "", false, "claude-code/default", false},
		{"claude-code", "sonnet", false, "claude-code/sonnet", false},
		{"claude-code", "claude-code/opus", false, "claude-code/opus", false},
		{"claude-code", "", true, "", false},
		{"native", "owner:provider/model", false, "owner:provider/model", false},
		{"native", "", true, "", false},
		{"unknown", "", false, "", true},
		{"native", "claude-code/opus", false, "", true},
		{"claude-code", "org:provider/model", false, "", true},
		{"claude-code", "claude-code/", false, "", true},
	} {
		t.Run(tt.backend+tt.model, func(t *testing.T) {
			got, err := backendModel(tt.backend, tt.model, tt.resume)
			if (err != nil) != tt.fails || got != tt.want {
				t.Fatalf("model=%q error=%v", got, err)
			}
		})
	}
}

func TestClaudePermissions(t *testing.T) {
	setTestHome(t)
	installClaudeTestBinary(t)
	for _, tt := range []struct {
		name                     string
		mode                     permissions.Mode
		tool, input              string
		remote, confirm, allowed bool
	}{
		{"edit", permissions.ModeAcceptEdits, "WriteFile", `{"path":"file.txt","content":"ok"}`, false, false, true},
		{"read-only edit", permissions.ModeReadOnly, "WriteFile", `{"path":"file.txt","content":"ok"}`, false, true, false},
		{"shell declined", permissions.ModeAcceptEdits, "Bash", `{"command":"printf shell-ok"}`, false, false, false},
		{"shell approved", permissions.ModeAcceptEdits, "Bash", `{"command":"printf shell-ok"}`, false, true, true},
		{"remote ignores allowlist", permissions.ModeAcceptEdits, "Bash", `{"command":"printf shell-ok"}`, true, false, false},
		{"remote auto stays within ceiling", permissions.ModeAuto, "Bash", `{"command":"printf shell-ok"}`, true, false, false},
		{"background shell", permissions.ModeBypass, "Bash", `{"command":"printf shell-ok","run_in_background":true}`, false, true, true},
		{"outside declined", permissions.ModeAcceptEdits, "ReadFile", `{"path":"/outside/file"}`, false, false, false},
		{"configuration declined", permissions.ModeAcceptEdits, "WriteFile", `{"path":".agents/settings.json","content":"{}"}`, false, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := NewAgent(AgentConfig{Model: "claude-code/default", Workspace: t.TempDir(), Mode: tt.mode, Rules: []permissions.Rule{{Raw: "Bash(printf *)", Source: permissions.SourceUser}}})
			defer a.Close(t.Context())
			a.engine.SetRemoteTurn(tt.remote)
			a.engine.SetRemoteCeiling(permissions.ModeAcceptEdits)
			a.SetInteractiveCallbacks(func(context.Context, string, string, string) ConfirmResult { return ConfirmResult{Allowed: tt.confirm} }, nil, nil)
			if tt.name != "remote ignores allowlist" {
				a.engine.SetRules(nil)
			}
			result, outcome := executeClaudeTestCall(t, a, tt.tool, tt.input)
			if (!outcome.stopsTurn && !strings.HasPrefix(result.Text, "Error:")) != tt.allowed {
				t.Fatalf("allowed=%v result=%+v", tt.allowed, result)
			}
		})
	}
}

func executeClaudeTestTool(t *testing.T, agent *Agent, name, args string) claudecode.ToolResult {
	t.Helper()
	result, _ := executeClaudeTestCall(t, agent, name, args)
	return result
}

func executeClaudeTestCall(t *testing.T, agent *Agent, name, args string) (claudecode.ToolResult, toolCallOutcome) {
	t.Helper()
	var outcome toolCallOutcome
	cfg := agent.claudeConfigWithTools(t.Context(), func(_ claudecode.ToolRequest, result toolCallOutcome) { outcome = result })
	tool := findClaudeTestTool(t, cfg, name)
	request := claudecode.ToolRequest{Name: claudecode.ToolPrefix + name, ID: "test-call", Input: json.RawMessage(args)}
	decision, err := agent.claudePermission(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, "allow", decision.Behavior)
	result, err := tool.Execute(t.Context(), request)
	require.NoError(t, err)
	return result, outcome
}

func findClaudeTestTool(t *testing.T, cfg claudecode.Config, name string) claudecode.Tool {
	t.Helper()
	for _, tool := range cfg.MCPTools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q is not advertised", name)
	return claudecode.Tool{}
}

func TestClaudeQuestion(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Model: "claude-code/default", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	defer a.Close(t.Context())
	asked := 0
	a.SetInteractiveCallbacks(nil, func(_ context.Context, questions []serverapi.AskQuestion) (AskAnswer, error) {
		asked++
		if len(questions) != 2 || questions[0].Question != "Which?" || questions[0].Header != "Choice" || len(questions[0].Options) != 2 || !questions[1].MultiSelect {
			t.Fatalf("questions=%+v", questions)
		}
		return AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: "Which?", Picked: []string{"Beta"}}, {Question: "Checks?", Picked: []string{"Lint", "Test"}}}}, nil
	}, nil)
	result := executeClaudeTestTool(t, a, "AskUserQuestion", `{"questions":[`+
		`{"question":"Which?","header":"Choice","options":[{"label":"Alpha"},{"label":"Beta"}]},`+
		`{"question":"Checks?","header":"Checks","multiSelect":true,"options":[{"label":"Lint"},{"label":"Test"}]}]}`)
	require.Contains(t, result.Text, "Beta")
	require.Contains(t, result.Text, "Lint, Test")
	require.Equal(t, 1, asked)
	require.Len(t, a.decisions.snapshot()["test-call"].Answers, 2)
}

func TestClaudeQuestionSendsWhatWasAnswered(t *testing.T) {
	beta := serverapi.AskQuestionAnswer{Question: "Which?", Picked: []string{"Beta"}}
	blank := serverapi.AskQuestionAnswer{Question: "When?"}
	for _, tc := range []struct {
		name   string
		answer AskAnswer
		want   string
	}{
		{"one left blank", AskAnswer{Answers: []serverapi.AskQuestionAnswer{beta, blank}}, `"Which?"="Beta"`},
		{"none answered", AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: "Which?"}, blank}}, "The user did not answer the questions."},
		{"chat", AskAnswer{Answers: []serverapi.AskQuestionAnswer{beta, blank}, Chat: true}, serverapi.AskChatResultPrefix},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			a := NewAgent(AgentConfig{Model: "claude-code/default", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
			defer a.Close(t.Context())
			a.SetInteractiveCallbacks(nil, func(context.Context, []serverapi.AskQuestion) (AskAnswer, error) { return tc.answer, nil }, nil)
			result := executeClaudeTestTool(t, a, "AskUserQuestion", `{"questions":[`+
				`{"question":"Which?","options":[{"label":"Alpha"},{"label":"Beta"}]},{"question":"When?"}]}`)
			require.Contains(t, result.Text, tc.want)
		})
	}
}

func TestClaudeCapabilityGuards(t *testing.T) {
	installClaudeTestBinary(t)
	rig := newClientTestRig(t)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "accept-edits"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Allocation: new("budget")}, false); err == nil {
		t.Fatal("accepted a platform allocation for a Claude subscription")
	}
	if _, err := ls.agent.HandleSlashCommand(t.Context(), "model", "owner:provider/model"); err != nil {
		t.Fatal(err)
	}
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("claude-code/sonnet")}, false); err != nil {
		t.Fatal(err)
	}
	if ls.agent.Model() != "claude-code/sonnet" {
		t.Fatalf("model=%q", ls.agent.Model())
	}
}

func TestClaudeAgentSubprocess(t *testing.T) {
	if os.Getenv("PW_CLAUDE_AGENT_HELPER") != "1" {
		return
	}
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	args = args[1:]
	if path := os.Getenv("PW_CLAUDE_PROFILE_LOG"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			os.Exit(9)
		}
		_ = json.NewEncoder(f).Encode(map[string]any{"profile": os.Getenv("CLAUDE_CONFIG_DIR"), "args": args})
		_ = f.Close()
	}
	if args[0] == "auth" {
		signedOut := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "signed-out")
		if slices.Equal(args, []string{"auth", "logout"}) {
			// A gated logout holds the removal open until the test releases it.
			if gate := os.Getenv("PW_CLAUDE_TEST_LOGOUT_GATE"); gate != "" {
				_ = os.WriteFile(filepath.Join(gate, "started"), nil, 0600)
				for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) { //nolint:forbidigo // a separate process polling for the test's release
					if _, err := os.Stat(filepath.Join(gate, "release")); err == nil {
						break
					}
				}
			}
			_ = os.WriteFile(signedOut, nil, 0600)
			os.Exit(0)
		}
		if _, err := os.Stat(signedOut); err == nil || os.Getenv("PW_CLAUDE_AUTH_SIGNED_OUT") == "1" {
			fmt.Println(`{"loggedIn":false,"authMethod":"none"}`)
			os.Exit(1)
		}
		fmt.Println(`{"loggedIn":true,"authMethod":"claude.ai"}`)
		os.Exit(0)
	}
	flag := func(name string) string {
		for i, arg := range args {
			if arg == name {
				return args[i+1]
			}
		}
		return ""
	}
	metadata := flag("--input-format") == "stream-json" && slices.Contains(args, "--no-session-persistence")
	if path := os.Getenv("PW_CLAUDE_POLICY_LOG"); path != "" && !metadata {
		settings := []byte(flag("--settings"))
		if !json.Valid(settings) {
			settings, _ = os.ReadFile(string(settings))
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			os.Exit(25)
		}
		_ = json.NewEncoder(file).Encode(json.RawMessage(settings))
		_ = file.Close()
	}
	for _, arg := range args {
		if arg != "--no-session-persistence" || flag("--input-format") == "stream-json" {
			continue
		}
		if flag("--tools") != "" || flag("--mcp-config") != `{"mcpServers":{}}` || flag("--resume") != "" || flag("--session-id") != "" || !strings.Contains(flag("--settings"), `"disableAllHooks":true`) {
			os.Exit(10)
		}
		prompt, err := io.ReadAll(os.Stdin)
		if err != nil {
			os.Exit(11)
		}
		if path := os.Getenv("PW_CLAUDE_COMPLETION_LOG"); path != "" {
			system, _ := os.ReadFile(flag("--system-prompt-file"))
			f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				os.Exit(12)
			}
			_ = json.NewEncoder(f).Encode(map[string]string{"profile": os.Getenv("CLAUDE_CONFIG_DIR"), "prompt": string(prompt), "system": string(system), "model": flag("--model"), "effort": flag("--effort")})
			_ = f.Close()
		}
		if events := os.Getenv("PW_CLAUDE_COMPLETION_EVENTS"); events != "" {
			fmt.Println(events)
		}
		text := os.Getenv("PW_CLAUDE_COMPLETION_REPLY")
		if text == "" {
			text = "helper reply"
		}
		fmt.Printf("{\"type\":\"assistant\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":%q}]}}\n", text)
		fmt.Printf("{\"type\":\"result\",\"result\":%q,\"usage\":{\"input_tokens\":4,\"cache_read_input_tokens\":3,\"cache_creation_input_tokens\":2,\"output_tokens\":2}}\n", text)
		os.Exit(0)
	}
	if metadata {
		var request struct {
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
				Skip    bool   `json:"skip_behaviors"`
			} `json:"request"`
		}
		if json.NewDecoder(os.Stdin).Decode(&request) != nil {
			os.Exit(3)
		}
		if path := os.Getenv("PW_CLAUDE_MODELS_COUNT"); path != "" {
			f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
			if err != nil {
				os.Exit(4)
			}
			_, _ = f.WriteString("fetch\n")
			_ = f.Close()
		}
		if os.Getenv("PW_CLAUDE_MODELS_ERROR") == "1" {
			fmt.Printf("{\"type\":\"control_response\",\"response\":{\"subtype\":\"error\",\"request_id\":%q,\"error\":\"catalog unavailable\"}}\n", request.RequestID)
			os.Exit(0)
		}
		models := os.Getenv("PW_CLAUDE_MODELS_JSON")
		if models == "" {
			models = `[{"value":"default","displayName":"Default (recommended)","resolvedModel":"claude-opus-test"},{"value":"claude-sonnet-test","displayName":"Sonnet test","supportsEffort":true,"supportedEffortLevels":["low","high"]}]`
		}
		fmt.Printf("{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":%q,\"response\":{\"models\":%s}}}\n", request.RequestID, models)
		if usage := os.Getenv("PW_CLAUDE_USAGE_JSON"); usage != "" {
			if json.NewDecoder(os.Stdin).Decode(&request) != nil || request.Request.Subtype != "get_usage" || !request.Request.Skip {
				os.Exit(5)
			}
			fmt.Printf("{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":%q,\"response\":%s}}\n", request.RequestID, usage)
		}
		if window := os.Getenv("PW_CLAUDE_CONTEXT_WINDOW"); window != "" {
			// Discovery stops the process after initialize; only a context lookup asks again.
			if json.NewDecoder(os.Stdin).Decode(&request) != nil {
				os.Exit(0)
			}
			if request.Request.Subtype != "get_context_usage" {
				os.Exit(6)
			}
			if path := os.Getenv("PW_CLAUDE_CONTEXT_LOG"); path != "" {
				f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
				if err != nil {
					os.Exit(7)
				}
				_, _ = fmt.Fprintf(f, "%s %s\n", os.Getenv("CLAUDE_CONFIG_DIR"), flag("--model"))
				_ = f.Close()
			}
			fmt.Printf("{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":%q,\"response\":{\"maxTokens\":%s}}}\n", request.RequestID, window)
		}
		os.Exit(0)
	}

	streamed := make(chan json.RawMessage, 16)
	if flag("--input-format") == "stream-json" {
		var input struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		frames := json.NewDecoder(os.Stdin)
		if frames.Decode(&input) != nil || input.Type != "user" {
			os.Exit(13)
		}
		go readClaudeInput(frames, streamed)
		if path := os.Getenv("PW_CLAUDE_INPUT_LOG"); path != "" {
			if os.WriteFile(path, input.Message.Content, 0600) != nil {
				os.Exit(14)
			}
		}
		if path := os.Getenv("PW_CLAUDE_EXCHANGE_LOG"); path != "" {
			f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				os.Exit(16)
			}
			_ = json.NewEncoder(f).Encode(map[string]any{"input": input.Message.Content, "resume": flag("--resume")})
			_ = f.Close()
		}
	}
	if path := os.Getenv("PW_CLAUDE_SYSTEM_LOG"); path != "" {
		data, err := os.ReadFile(flag("--system-prompt-file"))
		if err != nil || os.WriteFile(path, data, 0600) != nil {
			os.Exit(18)
		}
	}
	id := flag("--session-id")
	resumed := false
	transcript := ""
	if id == "" {
		id = flag("--resume")
		resumed = true
		if filepath.IsAbs(id) {
			transcript = id
			id = strings.TrimSuffix(filepath.Base(id), ".jsonl")
		}
	}
	if transcript == "" {
		root := os.Getenv("CLAUDE_CONFIG_DIR")
		if root == "" {
			home, _ := os.UserHomeDir()
			root = filepath.Join(home, ".claude")
		}
		transcript = filepath.Join(root, "projects", "test", id+".jsonl")
	}
	if os.MkdirAll(filepath.Dir(transcript), 0700) != nil {
		os.Exit(7)
	}
	file, err := os.OpenFile(transcript, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		os.Exit(7)
	}
	_, _ = file.WriteString("fixture\n")
	_ = file.Close()
	hook, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": id, "transcript_path": transcript})
	if err := claudecode.ForwardHook(t.Context(), bytes.NewReader(hook), io.Discard); err != nil {
		os.Exit(2)
	}

	fmt.Printf("{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":%q}\n", id)
	if events := os.Getenv("PW_CLAUDE_STREAM_EVENTS"); events != "" && claimClaudeFixture(os.Getenv("PW_CLAUDE_STREAM_ONCE")) {
		var frames []json.RawMessage
		if json.Unmarshal([]byte(events), &frames) != nil {
			os.Exit(21)
		}
		for _, frame := range frames {
			fmt.Println(string(frame))
		}
	}
	if message := os.Getenv("PW_CLAUDE_CONTEXT_ERROR"); message != "" && claimClaudeFixture(os.Getenv("PW_CLAUDE_CONTEXT_ONCE")) {
		fmt.Printf("{\"type\":\"assistant\",\"error\":\"invalid_request\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":%q}]}}\n", message)
		fmt.Printf("{\"type\":\"result\",\"is_error\":true,\"errors\":[%q]}\n", message)
		os.Exit(1)
	}
	if os.Getenv("PW_CLAUDE_INPUT_PARTIAL") == "1" && claimClaudeFixture(os.Getenv("PW_CLAUDE_PARTIAL_ONCE")) {
		ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt)
		defer stop()
		fmt.Printf("{\"type\":\"stream_event\",\"event\":{\"type\":\"message_start\",\"message\":{\"id\":\"partial-%d\"}}}\n", os.Getpid())
		if started := os.Getenv("PW_CLAUDE_PARTIAL_STARTED"); started != "" {
			if os.WriteFile(started, nil, 0600) != nil {
				os.Exit(18)
			}
		} else {
			fmt.Println(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"partial answer"}}}`)
		}
		<-ctx.Done()
		if gate := os.Getenv("PW_CLAUDE_CANCEL_GATE"); gate != "" {
			testwait.For(t, "the interrupted fixture release", func() bool { _, err := os.Stat(gate); return err == nil })
		}
		fmt.Println(`{"type":"result","is_error":true,"usage":{"input_tokens":4,"output_tokens":2}}`)
		os.Exit(0)
	}
	if os.Getenv("PW_CLAUDE_INPUT_ERROR") == "1" {
		fmt.Println(`{"type":"assistant","error":"invalid_request","message":{"content":[{"type":"text","text":"image rejected"}]}}`)
		fmt.Println(`{"type":"result","is_error":true,"errors":["image rejected"]}`)
		os.Exit(1)
	}
	policy, _ := os.ReadFile(flag("--system-prompt-file"))
	finalizing := strings.Contains(string(policy), limitSummaryInstruction)
	if scenario := os.Getenv("PW_CLAUDE_FINAL_SCENARIO"); finalizing && scenario != "" {
		if scenario == "tools" {
			input := `{"command":"touch forbidden-finalizer-action"}`
			fmt.Printf("{\"type\":\"assistant\",\"message\":{\"id\":\"final-%d\",\"content\":[{\"type\":\"tool_use\",\"id\":\"forbidden\",\"name\":\"mcp__pw__Bash\",\"input\":%s}]}}\n", os.Getpid(), input)
			hook, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_use_id": "forbidden", "tool_name": "mcp__pw__Bash", "tool_input": json.RawMessage(input)})
			var approval bytes.Buffer
			if err := claudecode.ForwardHook(t.Context(), bytes.NewReader(hook), &approval); err != nil || !strings.Contains(approval.String(), `"permissionDecision":"deny"`) {
				os.Exit(24)
			}
			fmt.Println(`{"type":"result","subtype":"error_max_turns","is_error":true,"errors":["maximum turns reached"]}`)
		} else {
			fmt.Println(`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["finalizer authentication failed"]}`)
		}
		os.Exit(1)
	}
	if calls := os.Getenv("PW_CLAUDE_SHARED_CALLS"); calls != "" && !finalizing && claimClaudeFixture(os.Getenv("PW_CLAUDE_SHARED_ONCE")) {
		stopped, err := runClaudeSharedToolsFixture(t.Context(), calls, streamed)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(8)
		}
		if stopped {
			fmt.Println(`{"type":"result","usage":{"input_tokens":4,"output_tokens":2}}`)
			os.Exit(0)
		}
	}
	if os.Getenv("PW_CLAUDE_TOOL_HISTORY_TEST") == "1" {
		fmt.Println(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"claude_call","name":"Read","input":{"file_path":"historical.txt"}}]}}`)
		fmt.Println(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"claude_call","content":"claude-tool-result-marker"}]}}`)
	}
	text := "first"
	if resumed {
		text = "resumed"
	}
	if scenario := os.Getenv("PW_CLAUDE_REVIEW_TEST"); scenario != "" {
		policy, err := os.ReadFile(flag("--system-prompt-file"))
		if err != nil || !strings.Contains(string(policy), "automatic approval reviewer for pw code") || flag("--tools") != "" || flag("--max-turns") != "9" || flag("--permission-mode") != "default" || flag("--system-prompt-snapshot") != "off" {
			fmt.Fprintln(os.Stderr, "reviewer policy, tools or limits were not preserved")
			os.Exit(3)
		}
		text = `{"outcome":"` + scenario + `","risk_level":"low","user_authorization":"high","rationale":"subscription review"}`
	}
	fmt.Printf("{\"type\":\"stream_event\",\"event\":{\"type\":\"message_start\",\"message\":{\"id\":\"answer-%d\"}}}\n", os.Getpid())
	fmt.Printf("{\"type\":\"assistant\",\"message\":{\"id\":\"answer-%d\",\"usage\":{\"input_tokens\":4,\"output_tokens\":2},\"content\":[{\"type\":\"text\",\"text\":%q}]}}\n", os.Getpid(), text)
	fmt.Println(`{"type":"stream_event","event":{"type":"message_stop"}}`)
	stop, _ := json.Marshal(map[string]string{"hook_event_name": "Stop", "last_assistant_message": text})
	if err := claudecode.ForwardHook(t.Context(), bytes.NewReader(stop), io.Discard); err != nil {
		os.Exit(15)
	}
	if os.Getenv("PW_CLAUDE_REPEAT_STOP") == "1" {
		if err := claudecode.ForwardHook(t.Context(), bytes.NewReader(stop), io.Discard); err != nil {
			os.Exit(19)
		}
	}
	fmt.Printf("{\"type\":\"result\",\"result\":%q,\"usage\":{\"input_tokens\":4,\"output_tokens\":2}}\n", text)
	if os.Getenv("PW_CLAUDE_IGNORE_STREAMED") != "" {
		// Claude Code answers a message it still holds once its input ends.
		held := 0
		for range streamed {
			held++
		}
		if held > 0 {
			fmt.Println(`{"type":"assistant","message":{"id":"late-answer","content":[{"type":"text","text":"late answer"}]}}`)
			fmt.Println(`{"type":"result","result":"late answer"}`)
		}
	}
	os.Exit(0)
}

// readClaudeInput plays Claude Code's stdin reader: it answers control requests at once and holds user messages for the next request.
func readClaudeInput(frames *json.Decoder, streamed chan<- json.RawMessage) {
	defer close(streamed)
	for {
		var frame json.RawMessage
		if frames.Decode(&frame) != nil {
			return
		}
		var head struct {
			Type      string `json:"type"`
			RequestID string `json:"request_id"`
		}
		if json.Unmarshal(frame, &head) != nil {
			return
		}
		switch head.Type {
		case "control_request":
			fmt.Printf("{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":%q,\"response\":{}}}\n", head.RequestID)
		case "user":
			streamed <- frame
		}
	}
}

// replayClaudeInput echoes the messages that arrived during a batch, as Claude Code does when its next request carries them.
func replayClaudeInput(streamed <-chan json.RawMessage) error {
	if os.Getenv("PW_CLAUDE_IGNORE_STREAMED") != "" {
		return nil
	}
	for {
		select {
		case frame, ok := <-streamed:
			if !ok {
				return nil
			}
			var message struct {
				UUID    string          `json:"uuid"`
				Message json.RawMessage `json:"message"`
			}
			if err := json.Unmarshal(frame, &message); err != nil {
				return err
			}
			if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "user", "isReplay": true, "uuid": message.UUID, "parent_tool_use_id": nil, "message": message.Message}); err != nil {
				return err
			}
			if path := os.Getenv("PW_CLAUDE_STREAMED_LOG"); path != "" {
				f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
				if err != nil {
					return err
				}
				err = json.NewEncoder(f).Encode(message.Message)
				if closeErr := f.Close(); err == nil {
					err = closeErr
				}
				if err != nil {
					return err
				}
			}
		default:
			return nil
		}
	}
}

func claimClaudeFixture(path string) bool {
	if path == "" {
		return true
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(err) {
		return false
	}
	if err != nil {
		os.Exit(17)
	}
	_ = f.Close()
	return true
}

func TestClaudeDaemonResume(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	id := NewSessionId()
	ls, err := rig.server.createSession(id, serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "accept-edits"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	for range ls.agent.RunTurnStreaming(t.Context(), "hello") {
	}
	header, messages, _, err := LoadSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if header.ClaudeSessionID == "" || len(messages) != 2 {
		t.Fatalf("header=%+v messages=%v", header, messages)
	}
	externalID := header.ClaudeSessionID
	rig.server.shutdownAll("other")
	s := newAppServer(t.Context(), rig.sdk, "test")
	defer s.shutdownAll("other")
	resumed, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: rig.ws}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	for range resumed.agent.RunTurnStreaming(t.Context(), "again") {
	}
	header, messages, _, err = LoadSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if header.ClaudeSessionID != externalID || len(messages) != 4 || fmt.Sprint(messages[3].Content) != "resumed" {
		t.Fatalf("id=%q messages=%+v", header.ClaudeSessionID, messages)
	}
}

func TestClaudeDaemonTurnsResumeTheNativeSession(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	runner := rig.runner(t, ls.id)
	var ids []string
	for _, prompt := range []string{"first", "second"} {
		if _, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), prompt, nil)); done == nil {
			t.Fatalf("turn %q did not finish", prompt)
		}
		ids = append(ids, headerCopy(ls.agent).ClaudeSessionID)
		if messages := ls.agent.snapshotMessages(); messageTurnEnd(messages[len(messages)-1]) == nil {
			t.Fatalf("turn %q did not record its end", prompt)
		}
	}
	if ids[0] == "" || ids[0] != ids[1] {
		t.Fatalf("native sessions = %q", ids)
	}
}

func installClaudeTestBinary(t *testing.T) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\nexec '"+strings.ReplaceAll(executable, "'", "'\\''")+"' -test.run=TestClaudeAgentSubprocess -- \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PW_CLAUDE_AGENT_HELPER", "1")
}
