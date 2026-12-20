// Package fakeagy is a scripted Antigravity CLI that speaks the Agent Client Protocol, which piko's tests run in place of agy.
package fakeagy

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parallelworks/piko/internal/antigravity"
)

const (
	// ScriptEnv names a JSON Script file.
	ScriptEnv = "PW_FAKE_AGY_SCRIPT"
	// LogEnv names a file the fake appends an Entry to, as JSON lines, for each request.
	LogEnv = "PW_FAKE_AGY_LOG"
	// SignedOutEnv makes every session request fail as signed out.
	SignedOutEnv = "PW_FAKE_AGY_SIGNED_OUT"
)

// Script says what the fake does with each prompt: the steps of the first rule whose When the prompt's last text block, the user's message, contains, else Default.
type Script struct {
	Rules   []Rule `json:"rules,omitempty"`
	Default []Step `json:"default,omitempty"`
}

type Rule struct {
	When  string `json:"when"`
	Steps []Step `json:"steps"`
}

// Step is one thing the fake does in a turn.
type Step struct {
	Say   string `json:"say,omitempty"`
	Think string `json:"think,omitempty"`
	// Call calls piko's tool of that name over MCP, as agy calls an eager tool.
	Call string          `json:"call,omitempty"`
	Args json.RawMessage `json:"args,omitempty"`
	// Unannounced skips the tool_call update a call normally comes with.
	Unannounced bool `json:"unannounced,omitempty"`
	// Batch announces these calls together, as the calls of one reply, then makes them one after another.
	Batch []Step `json:"batch,omitempty"`
	// Refuse, in a batch, reports the announced call failed with this text without making it, as agy answers a call it rejects.
	Refuse string `json:"refuse,omitempty"`
	// Own announces a tool of agy's own by this name, already completed with OwnResult, as one tool_call update and no other.
	Own       string `json:"own,omitempty"`
	OwnResult string `json:"ownResult,omitempty"`
	// Wait holds the turn until piko cancels it.
	Wait bool `json:"wait,omitempty"`
	// Fail fails the prompt with this message.
	Fail string `json:"fail,omitempty"`
}

// Entry is one request the fake received.
type Entry struct {
	Method  string `json:"method"`
	Session string `json:"session,omitempty"`
	From    string `json:"from,omitempty"`
	Prompt  string `json:"prompt,omitempty"`
	Option  string `json:"option,omitempty"`
	Value   string `json:"value,omitempty"`
	// System is the agent's system prompt when a conversation starts.
	System string `json:"system,omitempty"`
	// Result is a tool's result text, for a call the fake made.
	Result string `json:"result,omitempty"`
}

// ReadLog returns the entries the fake wrote to path.
func ReadLog(path string) ([]Entry, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var entry Entry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// Models are the models the fake offers, each with two thinking levels.
var Models = []string{"fake-pro", "fake-flash"}

// ContextUsed is how many tokens the fake reports a conversation takes of its context, which no turn's usage adds up to.
const ContextUsed = 4321

// Main runs `agy acp --gemini-dir <dir> --agent <name>` on stdio.
func Main(ctx context.Context) {
	flags := flag.NewFlagSet("agy", flag.ExitOnError)
	dir := flags.String("gemini-dir", "", "")
	_ = flags.String("agent", "", "")
	if len(os.Args) < 2 || os.Args[1] != "acp" {
		fmt.Fprintln(os.Stderr, "fake agy only runs acp")
		os.Exit(2)
	}
	_ = flags.Parse(os.Args[2:])
	f := &fake{dir: *dir, env: environ(), sessions: map[string]*session{}}
	f.conn = acp.NewAgentSideConnection(f, os.Stdout, os.Stdin)
	select {
	case <-f.conn.Done():
	case <-ctx.Done():
	}
}

type fake struct {
	dir string
	// env is the environment the fake started with.
	env      map[string]string
	conn     *acp.AgentSideConnection
	mu       sync.Mutex
	sessions map[string]*session
	next     atomic.Int64
	logMu    sync.Mutex
}

type session struct {
	model, effort string
	cancel        context.CancelFunc
}

func (f *fake) log(entry Entry) {
	path := f.env[LogEnv]
	if path == "" {
		return
	}
	f.logMu.Lock()
	defer f.logMu.Unlock()
	data, _ := json.Marshal(entry)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.Write(append(data, '\n'))
}

func (f *fake) conversationPath(id string) string {
	return filepath.Join(f.dir, "antigravity-cli", "conversations", id+".db")
}

func (f *fake) system() string {
	data, _ := os.ReadFile(filepath.Join(f.dir, "config", "agents", "piko.md"))
	_, body, _ := strings.Cut(strings.TrimPrefix(string(data), "---\n"), "\n---\n")
	return strings.TrimSpace(body)
}

func (f *fake) start(id string) (acp.SessionId, error) {
	if f.env[SignedOutEnv] == "1" {
		return "", acp.NewAuthRequired(nil)
	}
	if err := os.MkdirAll(filepath.Dir(f.conversationPath(id)), 0o700); err != nil {
		return "", err
	}
	f.mu.Lock()
	f.sessions[id] = &session{model: Models[0], effort: "high"}
	f.mu.Unlock()
	return acp.SessionId(id), nil
}

func (f *fake) newID() string {
	return "conv-" + strconv.FormatInt(int64(os.Getpid()), 10) + "-" + strconv.FormatInt(f.next.Add(1), 10)
}

func (f *fake) options(id string) []acp.SessionConfigOption {
	f.mu.Lock()
	s := f.sessions[id]
	f.mu.Unlock()
	models := acp.SessionConfigSelectOptionsUngrouped{}
	for _, model := range Models {
		models = append(models, acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(model), Name: "Fake " + model})
	}
	levels := acp.SessionConfigSelectOptionsUngrouped{{Value: "low", Name: "Low"}, {Value: "high", Name: "High"}}
	model, thought := acp.SessionConfigOptionCategoryModel, acp.SessionConfigOptionCategoryThoughtLevel
	return []acp.SessionConfigOption{
		{Select: &acp.SessionConfigOptionSelect{Id: "model", Name: "Model", Category: &model, CurrentValue: acp.SessionConfigValueId(s.model), Options: acp.SessionConfigSelectOptions{Ungrouped: &models}, Type: "select"}},
		{Select: &acp.SessionConfigOptionSelect{Id: "thought_level", Name: "Thinking Level", Category: &thought, CurrentValue: acp.SessionConfigValueId(s.effort), Options: acp.SessionConfigSelectOptions{Ungrouped: &levels}, Type: "select"}},
	}
}

var meta = acp.Meta{"antigravity": json.RawMessage(`{"tier":{"name":"Fake AI Ultra"}}`)}

func (f *fake) Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentInfo:       &acp.Implementation{Name: "Fake Antigravity", Version: "0.0.1"},
		AuthMethods:     []acp.AuthMethod{},
		AgentCapabilities: acp.AgentCapabilities{LoadSession: true, SessionCapabilities: acp.SessionCapabilities{
			Fork: &acp.SessionForkCapabilities{}, Resume: &acp.SessionResumeCapabilities{}, Close: &acp.SessionCloseCapabilities{},
		}},
	}, nil
}

func (f *fake) NewSession(context.Context, acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	id, err := f.start(f.newID())
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	if err := os.WriteFile(f.conversationPath(string(id)), []byte("{}"), 0o600); err != nil {
		return acp.NewSessionResponse{}, err
	}
	f.log(Entry{Method: "session/new", Session: string(id), System: f.system()})
	return acp.NewSessionResponse{SessionId: id, ConfigOptions: f.options(string(id)), Meta: meta}, nil
}

func (f *fake) UnstableForkSession(_ context.Context, req acp.UnstableForkSessionRequest) (acp.UnstableForkSessionResponse, error) {
	data, err := os.ReadFile(f.conversationPath(string(req.SessionId)))
	if err != nil {
		return acp.UnstableForkSessionResponse{}, acp.NewInternalError(map[string]string{"error": "Failed to read session"})
	}
	id, err := f.start(f.newID())
	if err != nil {
		return acp.UnstableForkSessionResponse{}, err
	}
	if err := os.WriteFile(f.conversationPath(string(id)), data, 0o600); err != nil {
		return acp.UnstableForkSessionResponse{}, err
	}
	f.log(Entry{Method: "session/fork", Session: string(id), From: string(req.SessionId), System: f.system()})
	return acp.UnstableForkSessionResponse{SessionId: id, ConfigOptions: f.options(string(id)), Meta: meta}, nil
}

func (f *fake) ResumeSession(_ context.Context, req acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	if _, err := os.Stat(f.conversationPath(string(req.SessionId))); err != nil {
		return acp.ResumeSessionResponse{}, acp.NewInternalError(map[string]string{"error": "Failed to read session"})
	}
	if _, err := f.start(string(req.SessionId)); err != nil {
		return acp.ResumeSessionResponse{}, err
	}
	f.log(Entry{Method: "session/resume", Session: string(req.SessionId)})
	return acp.ResumeSessionResponse{ConfigOptions: f.options(string(req.SessionId)), Meta: meta}, nil
}

func (f *fake) CloseSession(_ context.Context, req acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	f.mu.Lock()
	delete(f.sessions, string(req.SessionId))
	f.mu.Unlock()
	f.log(Entry{Method: "session/close", Session: string(req.SessionId)})
	return acp.CloseSessionResponse{}, nil
}

func (f *fake) SetSessionConfigOption(_ context.Context, req acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	set := req.ValueId
	if set == nil {
		return acp.SetSessionConfigOptionResponse{}, acp.NewInvalidParams(nil)
	}
	f.mu.Lock()
	s := f.sessions[string(set.SessionId)]
	if s != nil {
		switch set.ConfigId {
		case "model":
			s.model = string(set.Value)
		case "thought_level":
			s.effort = string(set.Value)
		}
	}
	f.mu.Unlock()
	if s == nil {
		return acp.SetSessionConfigOptionResponse{}, acp.NewRequestError(-32002, "Resource not found", nil)
	}
	f.log(Entry{Method: "session/set_config_option", Session: string(set.SessionId), Option: string(set.ConfigId), Value: string(set.Value)})
	return acp.SetSessionConfigOptionResponse{ConfigOptions: f.options(string(set.SessionId))}, nil
}

func (f *fake) Cancel(_ context.Context, req acp.CancelNotification) error {
	f.mu.Lock()
	s := f.sessions[string(req.SessionId)]
	f.mu.Unlock()
	if s != nil && s.cancel != nil {
		s.cancel()
	}
	f.log(Entry{Method: "session/cancel", Session: string(req.SessionId)})
	return nil
}

func (f *fake) Prompt(ctx context.Context, req acp.PromptRequest) (acp.PromptResponse, error) {
	id := string(req.SessionId)
	var text []string
	for _, block := range req.Prompt {
		if block.Text != nil {
			text = append(text, block.Text.Text)
		}
	}
	prompt := strings.Join(text, "\n")
	f.log(Entry{Method: "session/prompt", Session: id, Prompt: prompt})
	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	f.mu.Lock()
	s := f.sessions[id]
	if s != nil {
		s.cancel = cancel
	}
	f.mu.Unlock()
	if s == nil {
		return acp.PromptResponse{}, acp.NewRequestError(-32002, "Resource not found", nil)
	}
	last := ""
	if len(text) > 0 {
		last = text[len(text)-1]
	}
	steps, err := f.steps(last)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	update := func(u acp.SessionUpdate) {
		_ = f.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: req.SessionId, Update: u})
	}
	update(acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{SessionUpdate: "usage_update", Size: 500000, Used: ContextUsed}})
	for n, step := range steps {
		switch {
		case step.Say != "":
			update(acp.UpdateAgentMessageText(step.Say))
		case step.Think != "":
			update(acp.UpdateAgentThoughtText(step.Think))
		case step.Own != "":
			update(acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{SessionUpdate: "tool_call", ToolCallId: acp.ToolCallId(fmt.Sprintf("own_%s_%d", id, n)), Name: &step.Own, Title: step.Own,
				Kind: acp.ToolKindOther, Status: acp.ToolCallStatusCompleted, RawInput: json.RawMessage(`{}`), Content: []acp.ToolCallContent{acp.ToolContent(acp.TextBlock(step.OwnResult))}}})
		case step.Call != "":
			callID := acp.ToolCallId(fmt.Sprintf("call_%s_%d", id, n))
			if !step.Unannounced {
				announce(callID, step, update)
			}
			if err := f.call(turnCtx, id, callID, step, update); err != nil {
				return acp.PromptResponse{}, err
			}
		case len(step.Batch) > 0:
			ids := make([]acp.ToolCallId, len(step.Batch))
			for i, call := range step.Batch {
				ids[i] = acp.ToolCallId(fmt.Sprintf("call_%s_%d_%d", id, n, i))
				if !call.Unannounced {
					announce(ids[i], call, update)
				}
			}
			for i, call := range step.Batch {
				if call.Refuse != "" {
					update(acp.SessionUpdate{ToolCallUpdate: &acp.SessionToolCallUpdate{SessionUpdate: "tool_call_update", ToolCallId: ids[i],
						Status: acp.PatchSet(acp.ToolCallStatusFailed), Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(call.Refuse))})}})
					continue
				}
				if err := f.call(turnCtx, id, ids[i], call, update); err != nil {
					return acp.PromptResponse{}, err
				}
				if turnCtx.Err() != nil {
					break
				}
			}
		case step.Wait:
			<-turnCtx.Done()
		case step.Fail != "":
			return acp.PromptResponse{}, acp.NewInternalError(map[string]string{"error": step.Fail})
		}
		if turnCtx.Err() != nil {
			return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
		}
	}
	input, output := int64(100), int64(10)
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn, Usage: &acp.Usage{InputTokens: input, OutputTokens: output, TotalTokens: input + output}}, nil
}

func (f *fake) steps(message string) ([]Step, error) {
	path := f.env[ScriptEnv]
	if path == "" {
		return []Step{{Say: "ok"}}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var script Script
	if err := json.Unmarshal(data, &script); err != nil {
		return nil, err
	}
	for _, rule := range script.Rules {
		if strings.Contains(message, rule.When) {
			return rule.Steps, nil
		}
	}
	if script.Default != nil {
		return script.Default, nil
	}
	return []Step{{Say: "ok"}}, nil
}

// announce reports a call as agy does before it makes it, with the summary agy adds to its arguments.
func announce(callID acp.ToolCallId, step Step, update func(acp.SessionUpdate)) {
	function := antigravity.FunctionName(step.Call)
	args := step.Args
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	var announced map[string]any
	_ = json.Unmarshal(args, &announced)
	announced["toolSummary"] = "Run " + step.Call
	raw, _ := json.Marshal(announced)
	update(acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{SessionUpdate: "tool_call", ToolCallId: callID, Name: &function, Title: "Run " + function, Kind: acp.ToolKindOther, Status: acp.ToolCallStatusInProgress, RawInput: raw}})
}

// call runs one of piko's tools over the MCP server piko configured, reporting its result as agy does, and logs it.
func (f *fake) call(ctx context.Context, sessionID string, callID acp.ToolCallId, step Step, update func(acp.SessionUpdate)) error {
	result, err := f.run(ctx, callID, step, update)
	if err != nil {
		return err
	}
	f.log(Entry{Method: "tool", Session: sessionID, Value: step.Call, Result: result})
	return nil
}

func (f *fake) run(ctx context.Context, callID acp.ToolCallId, step Step, update func(acp.SessionUpdate)) (string, error) {
	var config struct {
		MCPServers map[string]struct {
			ServerURL string            `json:"serverUrl"`
			Headers   map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	data, err := os.ReadFile(filepath.Join(f.dir, "config", "mcp_config.json"))
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return "", err
	}
	server, ok := config.MCPServers["pw"]
	if !ok {
		return "", errors.New("piko configured no tool server")
	}
	function := antigravity.FunctionName(step.Call)
	args := step.Args
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "fake-agy", Version: "0"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: server.ServerURL, HTTPClient: &http.Client{Transport: headerTransport(server.Headers)}, MaxRetries: -1}
	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return "", err
	}
	defer cs.Close()
	var arguments map[string]any
	_ = json.Unmarshal(args, &arguments)
	result, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: strings.TrimPrefix(function, antigravity.ToolPrefix), Arguments: arguments})
	if err != nil {
		if ctx.Err() != nil {
			return "", nil
		}
		return "", err
	}
	var text []string
	for _, content := range result.Content {
		if t, ok := content.(*mcp.TextContent); ok {
			text = append(text, t.Text)
		}
	}
	joined := strings.Join(text, "\n")
	status := acp.ToolCallStatusCompleted
	if result.IsError {
		status = acp.ToolCallStatusFailed
	}
	if !step.Unannounced {
		update(acp.SessionUpdate{ToolCallUpdate: &acp.SessionToolCallUpdate{SessionUpdate: "tool_call_update", ToolCallId: callID,
			Status: acp.PatchSet(status), Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(joined))})}})
	}
	return joined, nil
}

func environ() map[string]string {
	env := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	return env
}

type headerTransport map[string]string

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for name, value := range h {
		r.Header.Set(name, value)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (f *fake) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, nil
}

func (f *fake) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, nil
}

func (f *fake) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionDelete)
}

func (f *fake) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, nil
}

func (f *fake) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, nil
}
