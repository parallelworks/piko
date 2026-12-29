// Package fakeclaude plays the claude CLI for piko's tests and the local dev stack's daemon, as told by PW_CLAUDE_* variables.
package fakeclaude

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/piko/internal/claudecode"
)

// LimitSummaryEnv carries the instruction piko adds to a turn that hit its limit, which marks the finalizing request.
const LimitSummaryEnv = "PW_CLAUDE_LIMIT_SUMMARY"

// ReviewerMarker is the line piko's approval reviewer's system prompt starts with; package code's autoReviewMarker must equal it.
const ReviewerMarker = "piko approval review"

// Call is one tool call PW_CLAUDE_SHARED_CALLS asks the fake to make.
type Call struct {
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	Replay    bool            `json:"replay,omitempty"`
	HookInput json.RawMessage `json:"hook_input,omitempty"`
}

// Main answers one claude invocation and exits.
func Main(ctx context.Context) {
	args := os.Args[1:]
	env := environ()
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println(version(env) + " (Claude Code)")
		os.Exit(0)
	}
	limitSummary := env[LimitSummaryEnv]
	if limitSummary == "" {
		fmt.Fprintln(os.Stderr, LimitSummaryEnv+" is not set")
		os.Exit(26)
	}
	if env["PW_DELEGATED_USAGE_HELPER"] == "1" {
		limitDelegatedWork(env, args)
	}
	if path := env["PW_CLAUDE_PROFILE_LOG"]; path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			os.Exit(9)
		}
		_ = json.NewEncoder(f).Encode(map[string]any{"profile": env["CLAUDE_CONFIG_DIR"], "args": args})
		_ = f.Close()
	}
	if args[0] == "auth" {
		signedOut := filepath.Join(env["CLAUDE_CONFIG_DIR"], "signed-out")
		if slices.Equal(args, []string{"auth", "logout"}) {
			// A gated logout holds the removal open until the test releases it.
			if gate := env["PW_CLAUDE_TEST_LOGOUT_GATE"]; gate != "" {
				_ = os.WriteFile(filepath.Join(gate, "started"), nil, 0600)
				for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
					if _, err := os.Stat(filepath.Join(gate, "release")); err == nil {
						break
					}
				}
			}
			_ = os.WriteFile(signedOut, nil, 0600)
			os.Exit(0)
		}
		_, err := os.Stat(signedOut)
		// A gated check holds what it read until the test releases it, as one still answering while the user signs in.
		if gate := env["PW_CLAUDE_AUTH_GATE"]; gate != "" {
			if os.WriteFile(filepath.Join(gate, "started"), nil, 0600) != nil {
				os.Exit(24)
			}
			awaitFile(filepath.Join(gate, "release"))
		}
		if err == nil || env["PW_CLAUDE_AUTH_SIGNED_OUT"] == "1" {
			fmt.Println(`{"loggedIn":false,"authMethod":"none"}`)
			os.Exit(1)
		}
		fmt.Printf("{\"loggedIn\":true,\"authMethod\":%q}\n", cmp.Or(env["PW_CLAUDE_AUTH_METHOD"], "claude.ai"))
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
	if path := env["PW_CLAUDE_POLICY_LOG"]; path != "" && !metadata {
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
		if path := env["PW_CLAUDE_COMPLETION_LOG"]; path != "" {
			system, _ := os.ReadFile(flag("--system-prompt-file"))
			f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				os.Exit(12)
			}
			_ = json.NewEncoder(f).Encode(map[string]string{"profile": env["CLAUDE_CONFIG_DIR"], "prompt": string(prompt), "system": string(system), "model": flag("--model"), "effort": flag("--effort")})
			_ = f.Close()
		}
		if events := env["PW_CLAUDE_COMPLETION_EVENTS"]; events != "" && claim(env["PW_CLAUDE_COMPLETION_ONCE"]) {
			fmt.Println(events)
		}
		if message := env["PW_CLAUDE_COMPLETION_ERROR"]; message != "" {
			class := cmp.Or(env["PW_CLAUDE_COMPLETION_ERROR_CLASS"], "unknown")
			fmt.Printf("{\"type\":\"assistant\",\"error\":%q,\"message\":{\"content\":[{\"type\":\"text\",\"text\":%q}]}}\n", class, message)
			fmt.Printf("{\"type\":\"result\",\"is_error\":true,\"errors\":[%q]}\n", message)
			os.Exit(1)
		}
		text := env["PW_CLAUDE_COMPLETION_REPLY"]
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
		// A gated query reports the interrupt a teardown sends and holds its answer until the test
		// releases it, as the real CLI keeps writing its config directory while it unwinds.
		if gate := env["PW_CLAUDE_METADATA_GATE"]; gate != "" {
			interrupted, stop := signal.NotifyContext(ctx, os.Interrupt)
			defer stop()
			if os.WriteFile(filepath.Join(gate, "started"), nil, 0600) != nil {
				os.Exit(22)
			}
			<-interrupted.Done()
			if os.WriteFile(filepath.Join(gate, "interrupted"), nil, 0600) != nil {
				os.Exit(23)
			}
			awaitFile(filepath.Join(gate, "release"))
		}
		if path := env["PW_CLAUDE_MODELS_COUNT"]; path != "" {
			f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
			if err != nil {
				os.Exit(4)
			}
			_, _ = f.WriteString("fetch\n")
			_ = f.Close()
		}
		if env["PW_CLAUDE_MODELS_ERROR"] == "1" {
			fmt.Printf("{\"type\":\"control_response\",\"response\":{\"subtype\":\"error\",\"request_id\":%q,\"error\":\"catalog unavailable\"}}\n", request.RequestID)
			os.Exit(0)
		}
		models := env["PW_CLAUDE_MODELS_JSON"]
		if models == "" {
			models = `[{"value":"default","displayName":"Default (recommended)","resolvedModel":"claude-opus-test"},{"value":"opus","displayName":"Opus test","resolvedModel":"claude-opus-test"},{"value":"claude-sonnet-test","displayName":"Sonnet test","supportsEffort":true,"supportedEffortLevels":["low","high"]}]`
		}
		fmt.Printf("{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":%q,\"response\":{\"models\":%s}}}\n", request.RequestID, models)
		if usage := env["PW_CLAUDE_USAGE_JSON"]; usage != "" {
			if json.NewDecoder(os.Stdin).Decode(&request) != nil || request.Request.Subtype != "get_usage" || !request.Request.Skip {
				os.Exit(5)
			}
			fmt.Printf("{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":%q,\"response\":%s}}\n", request.RequestID, usage)
		}
		if window := env["PW_CLAUDE_CONTEXT_WINDOW"]; window != "" {
			// Discovery stops the process after initialize; only a context lookup asks again.
			if json.NewDecoder(os.Stdin).Decode(&request) != nil {
				os.Exit(0)
			}
			if request.Request.Subtype != "get_context_usage" {
				os.Exit(6)
			}
			if path := env["PW_CLAUDE_CONTEXT_LOG"]; path != "" {
				f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
				if err != nil {
					os.Exit(7)
				}
				_, _ = fmt.Fprintf(f, "%s %s\n", env["CLAUDE_CONFIG_DIR"], flag("--model"))
				_ = f.Close()
			}
			fmt.Printf("{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":%q,\"response\":{\"maxTokens\":%s}}}\n", request.RequestID, window)
		}
		os.Exit(0)
	}

	streamed := make(chan json.RawMessage, 16)
	if flag("--input-format") == "stream-json" {
		var input struct {
			Type           string          `json:"type"`
			ClientComposed bool            `json:"client_composed"`
			Origin         json.RawMessage `json:"origin"`
			Message        struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		frames := json.NewDecoder(os.Stdin)
		if frames.Decode(&input) != nil || input.Type != "user" {
			os.Exit(13)
		}
		go readInput(frames, streamed)
		if path := env["PW_CLAUDE_INPUT_LOG"]; path != "" {
			if os.WriteFile(path, input.Message.Content, 0600) != nil {
				os.Exit(14)
			}
		}
		if path := env["PW_CLAUDE_EXCHANGE_LOG"]; path != "" {
			f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				os.Exit(16)
			}
			_ = json.NewEncoder(f).Encode(map[string]any{"input": input.Message.Content, "resume": flag("--resume"), "clientComposed": input.ClientComposed, "origin": input.Origin})
			_ = f.Close()
		}
	}
	if path := env["PW_CLAUDE_SYSTEM_LOG"]; path != "" {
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
		root := env["CLAUDE_CONFIG_DIR"]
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
	hooks, err := newHookRunner(env, flag("--settings"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(28)
	}
	hook, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": id, "transcript_path": transcript})
	if _, err := hooks.run(ctx, "SessionStart", hook); err != nil {
		os.Exit(2)
	}

	fmt.Printf("{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":%q,\"claude_code_version\":%q}\n", id, version(env))
	if events := env["PW_CLAUDE_STREAM_EVENTS"]; events != "" && claim(env["PW_CLAUDE_STREAM_ONCE"]) {
		var frames []json.RawMessage
		if json.Unmarshal([]byte(events), &frames) != nil {
			os.Exit(21)
		}
		for _, frame := range frames {
			fmt.Println(string(frame))
		}
	}
	if message := env["PW_CLAUDE_CONTEXT_ERROR"]; message != "" && claim(env["PW_CLAUDE_CONTEXT_ONCE"]) {
		fmt.Printf("{\"type\":\"assistant\",\"error\":\"invalid_request\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":%q}]}}\n", message)
		fmt.Printf("{\"type\":\"result\",\"is_error\":true,\"errors\":[%q]}\n", message)
		os.Exit(1)
	}
	if env["PW_CLAUDE_INPUT_PARTIAL"] == "1" && claim(env["PW_CLAUDE_PARTIAL_ONCE"]) {
		ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
		defer stop()
		fmt.Printf("{\"type\":\"stream_event\",\"event\":{\"type\":\"message_start\",\"message\":{\"id\":\"partial-%d\"}}}\n", os.Getpid())
		if started := env["PW_CLAUDE_PARTIAL_STARTED"]; started != "" {
			if os.WriteFile(started, nil, 0600) != nil {
				os.Exit(18)
			}
		} else {
			fmt.Println(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"partial answer"}}}`)
		}
		<-ctx.Done()
		if gate := env["PW_CLAUDE_CANCEL_GATE"]; gate != "" {
			awaitFile(gate)
		}
		fmt.Println(`{"type":"result","is_error":true,"usage":{"input_tokens":4,"output_tokens":2}}`)
		os.Exit(0)
	}
	if env["PW_CLAUDE_INPUT_ERROR"] == "1" {
		fmt.Println(`{"type":"assistant","error":"invalid_request","message":{"content":[{"type":"text","text":"image rejected"}]}}`)
		fmt.Println(`{"type":"result","is_error":true,"errors":["image rejected"]}`)
		os.Exit(1)
	}
	policy, _ := os.ReadFile(flag("--system-prompt-file"))
	finalizing := strings.Contains(string(policy), limitSummary)
	if scenario := env["PW_CLAUDE_FINAL_SCENARIO"]; finalizing && scenario != "" {
		if scenario == "tools" {
			input := `{"command":"touch forbidden-finalizer-action"}`
			fmt.Printf("{\"type\":\"assistant\",\"message\":{\"id\":\"final-%d\",\"content\":[{\"type\":\"tool_use\",\"id\":\"forbidden\",\"name\":\"mcp__pw__Bash\",\"input\":%s}]}}\n", os.Getpid(), input)
			hook, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_use_id": "forbidden", "tool_name": "mcp__pw__Bash", "tool_input": json.RawMessage(input)})
			approval, err := hooks.run(ctx, "PreToolUse", hook)
			if err != nil || !strings.Contains(string(approval), `"permissionDecision":"deny"`) {
				os.Exit(24)
			}
			fmt.Println(`{"type":"result","subtype":"error_max_turns","is_error":true,"errors":["maximum turns reached"]}`)
		} else {
			fmt.Println(`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["finalizer authentication failed"]}`)
		}
		os.Exit(1)
	}
	if calls := env["PW_CLAUDE_SHARED_CALLS"]; calls != "" && !finalizing && claim(env["PW_CLAUDE_SHARED_ONCE"]) {
		stopped, err := runSharedTools(ctx, env, hooks, calls, streamed)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(8)
		}
		if stopped {
			fmt.Println(`{"type":"result","usage":{"input_tokens":4,"output_tokens":2}}`)
			os.Exit(0)
		}
	}
	if env["PW_CLAUDE_TOOL_HISTORY_TEST"] == "1" {
		fmt.Println(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"claude_call","name":"Read","input":{"file_path":"historical.txt"}}]}}`)
		fmt.Println(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"claude_call","content":"claude-tool-result-marker"}]}}`)
	}
	text := "first"
	if resumed {
		text = "resumed"
	}
	if scenario := env["PW_CLAUDE_REVIEW_TEST"]; scenario != "" {
		policy, err := os.ReadFile(flag("--system-prompt-file"))
		if err != nil || !strings.HasPrefix(string(policy), ReviewerMarker+"\n") || flag("--tools") != "" || flag("--max-turns") != "9" || flag("--permission-mode") != "default" || flag("--system-prompt-snapshot") != "off" {
			fmt.Fprintln(os.Stderr, "reviewer policy, tools or limits were not preserved")
			os.Exit(3)
		}
		text = `{"outcome":"` + scenario + `","risk_level":"low","user_authorization":"high","rationale":"subscription review"}`
	}
	answer := hooks.stream("Stop")
	fmt.Fprintf(answer, "{\"type\":\"stream_event\",\"event\":{\"type\":\"message_start\",\"message\":{\"id\":\"answer-%d\"}}}\n", os.Getpid())
	fmt.Fprintf(answer, "{\"type\":\"assistant\",\"message\":{\"id\":\"answer-%d\",\"usage\":{\"input_tokens\":4,\"output_tokens\":2},\"content\":[{\"type\":\"text\",\"text\":%q}]}}\n", os.Getpid(), text)
	fmt.Fprintln(answer, `{"type":"stream_event","event":{"type":"message_stop"}}`)
	stop, _ := json.Marshal(map[string]string{"hook_event_name": "Stop", "last_assistant_message": text})
	if _, err := hooks.run(ctx, "Stop", stop); err != nil {
		os.Exit(15)
	}
	if env["PW_CLAUDE_REPEAT_STOP"] == "1" {
		if _, err := hooks.run(ctx, "Stop", stop); err != nil {
			os.Exit(19)
		}
	}
	fmt.Printf("{\"type\":\"result\",\"result\":%q,\"usage\":{\"input_tokens\":4,\"output_tokens\":2}}\n", text)
	if env["PW_CLAUDE_IGNORE_STREAMED"] != "" {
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

// environ is the fake's environment, read once.
func environ() map[string]string {
	env := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	return env
}

// limitDelegatedWork makes a delegated task's request hit the work account's usage limit.
func limitDelegatedWork(env map[string]string, args []string) {
	for i, arg := range args {
		if arg != "--system-prompt-file" || i+1 >= len(args) {
			continue
		}
		prompt, err := os.ReadFile(args[i+1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(27)
		}
		if strings.Contains(string(prompt), "You are a subagent handling one delegated task.") {
			env["PW_CLAUDE_SHARED_CALLS"] = ""
			if filepath.Base(env["CLAUDE_CONFIG_DIR"]) == "work" {
				env["PW_CLAUDE_STREAM_EVENTS"] = fmt.Sprintf(`[{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d}}]`, time.Now().Add(3*time.Hour).Unix())
				env["PW_CLAUDE_CONTEXT_ERROR"] = "You've hit your limit"
			}
		}
		return
	}
}

// awaitFile waits for the test to create path, which releases an interrupted fake.
func awaitFile(path string) {
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	fmt.Fprintln(os.Stderr, "timed out waiting for the interrupted fixture release")
	os.Exit(20)
}

// readInput plays Claude Code's stdin reader: it answers control requests at once and holds user messages for the next request.
func readInput(frames *json.Decoder, streamed chan<- json.RawMessage) {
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

// replayInput echoes the messages that arrived during a batch, as Claude Code does when its next request carries them.
func replayInput(env map[string]string, streamed <-chan json.RawMessage) error {
	if env["PW_CLAUDE_IGNORE_STREAMED"] != "" {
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
			if path := env["PW_CLAUDE_STREAMED_LOG"]; path != "" {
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

func claim(path string) bool {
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

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func runSharedTools(ctx context.Context, env map[string]string, hooks *hookRunner, encoded string, streamed <-chan json.RawMessage) (bool, error) {
	var calls []Call
	if err := json.Unmarshal([]byte(encoded), &calls); err != nil {
		return false, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	token, err := os.ReadFile(env["PW_CODE_CLAUDE_HOOK_TOKEN_FILE"])
	if err != nil {
		return false, err
	}
	client := &http.Client{Transport: roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		return transport.RoundTrip(request)
	})}
	server := strings.TrimSuffix(env["PW_CODE_CLAUDE_HOOK_URL"], "/hook")
	session, err := mcp.NewClient(&mcp.Implementation{Name: "claude-protocol-fixture", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server + "/mcp", HTTPClient: client, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err != nil {
		return false, err
	}
	defer session.Close()
	var blocks []map[string]any
	for i, call := range calls {
		blocks = append(blocks, map[string]any{"type": "tool_use", "id": fmt.Sprintf("shared-%d-%d", os.Getpid(), i), "name": claudecode.ToolName(call.Name), "input": call.Input})
	}
	messageID := fmt.Sprintf("tools-%d", os.Getpid())
	if env["PW_CLAUDE_MISSING_RESPONSE_ID"] == "1" {
		messageID = ""
	} else {
		message := map[string]any{"id": messageID}
		if usage := env["PW_CLAUDE_TOOL_USAGE"]; usage != "" {
			message["usage"] = json.RawMessage(usage)
		}
		if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "stream_event", "event": map[string]any{"type": "message_start", "message": message}}); err != nil {
			return false, err
		}
	}
	for i, block := range blocks {
		if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "stream_event", "event": map[string]any{"type": "content_block_start", "index": i, "content_block": block}}); err != nil {
			return false, err
		}
		if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "stream_event", "event": map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(calls[i].Input)}}}); err != nil {
			return false, err
		}
	}
	parts := [][]map[string]any{blocks}
	if env["PW_CLAUDE_SPLIT_BLOCKS"] == "1" {
		parts = nil
		for _, block := range blocks {
			parts = append(parts, []map[string]any{block})
		}
	}
	for _, part := range parts {
		if err := json.NewEncoder(hooks.stream("PreToolUse")).Encode(map[string]any{"type": "assistant", "message": map[string]any{"id": messageID, "content": part}}); err != nil {
			return false, err
		}
	}
	if err := json.NewEncoder(hooks.stream("PreToolUse")).Encode(map[string]any{"type": "stream_event", "event": map[string]any{"type": "message_stop"}}); err != nil {
		return false, err
	}
	var batch []map[string]any
	// Claude Code passes on read-only calls' results as they finish, so a later call's can come first.
	var reversed []map[string]any
	for i, call := range calls {
		id := blocks[i]["id"].(string)
		name := claudecode.ToolName(call.Name)
		hookInput := call.Input
		if len(call.HookInput) > 0 {
			hookInput = call.HookInput
		}
		input, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_use_id": id, "tool_name": name, "tool_input": hookInput})
		result := &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "tool refused"}}}
		approval, err := hooks.run(ctx, "PreToolUse", input)
		allowed, args := false, call.Input
		switch {
		case err != nil:
			result.Content = []mcp.Content{&mcp.TextContent{Text: err.Error()}}
		case len(approval) == 0:
			// No verdict leaves the call to Claude Code's own permission flow, which the fixture lets through.
			allowed = true
		default:
			var decision struct {
				Output struct {
					Permission string          `json:"permissionDecision"`
					Input      json.RawMessage `json:"updatedInput"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal(approval, &decision); err != nil {
				return false, err
			}
			allowed = decision.Output.Permission == "allow"
			if len(decision.Output.Input) > 0 {
				args = decision.Output.Input
			}
		}
		if allowed {
			attempts := 1
			if call.Replay {
				attempts++
			}
			for range attempts {
				result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: strings.TrimPrefix(claudecode.ToolName(call.Name), claudecode.ToolPrefix), Arguments: args, Meta: mcp.Meta{"claudecode/toolUseId": id}})
				if err != nil {
					return false, err
				}
			}
		}
		var content []map[string]any
		for _, block := range result.Content {
			switch block := block.(type) {
			case *mcp.TextContent:
				content = append(content, map[string]any{"type": "text", "text": block.Text})
			case *mcp.ImageContent:
				content = append(content, map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": block.MIMEType, "data": base64.StdEncoding.EncodeToString(block.Data)}})
			}
		}
		resultEvent := map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": content, "is_error": result.IsError}}}}
		// Only the last result is held for the batch hook, so waiting for the ones before it isn't enough.
		stream := hooks.stream("PostToolBatch")
		if i < len(calls)-1 {
			stream = os.Stdout
		}
		if env["PW_CLAUDE_RESULTS_REVERSED"] == "1" {
			reversed = append([]map[string]any{resultEvent}, reversed...)
		} else if err := json.NewEncoder(stream).Encode(resultEvent); err != nil {
			return false, err
		}
		batch = append(batch, map[string]any{"tool_name": name, "tool_use_id": id, "tool_input": call.Input, "tool_response": content})
		input, _ = json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "tool_use_id": id, "tool_name": name, "tool_input": call.Input, "tool_response": content})
		// A failed PostToolUse hook only tells Claude; the tool already ran.
		completed, err := hooks.run(ctx, "PostToolUse", input)
		if err != nil || len(completed) == 0 {
			continue
		}
		var stop struct {
			Continue *bool `json:"continue"`
		}
		if err := json.Unmarshal(completed, &stop); err != nil {
			return false, err
		}
		if stop.Continue != nil && !*stop.Continue {
			return true, nil
		}
	}
	for _, resultEvent := range reversed {
		if err := json.NewEncoder(hooks.stream("PostToolBatch")).Encode(resultEvent); err != nil {
			return false, err
		}
	}
	input, err := json.Marshal(map[string]any{"hook_event_name": "PostToolBatch", "tool_calls": batch})
	if err != nil {
		return false, err
	}
	completed, err := hooks.run(ctx, "PostToolBatch", input)
	if err != nil {
		// A failed PostToolBatch hook stops the loop before the next model request.
		return true, nil
	}
	var stop struct {
		Continue *bool `json:"continue"`
		Output   struct {
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if len(completed) > 0 {
		if err := json.Unmarshal(completed, &stop); err != nil {
			return false, err
		}
	}
	if path := env["PW_CLAUDE_BATCH_CONTEXT_LOG"]; path != "" {
		if err := os.WriteFile(path, []byte(stop.Output.AdditionalContext), 0600); err != nil {
			return false, err
		}
	}
	if stop.Continue != nil && !*stop.Continue {
		return true, nil
	}
	return false, replayInput(env, streamed)
}
