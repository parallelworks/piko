package claudecode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/bridgetool"
	"github.com/parallelworks/piko/procgroup"
	"golang.org/x/sync/singleflight"
)

// privateDir is a new folder for a Claude Code process's own files, such as the settings naming its hooks and the token reaching pw's server, under pw's state directory: a sandboxed command can write the temp folder, and on macOS read it.
func privateDir(prefix string) (string, error) {
	return appdirs.MkdirStateTemp("code-claude", prefix)
}

type Decision struct {
	Behavior       string          `json:"behavior"`
	Message        string          `json:"message,omitempty"`
	UpdatedInput   json.RawMessage `json:"updatedInput,omitempty"`
	ExecutionInput json.RawMessage `json:"-"`
	Stop           bool            `json:"-"`
	Context        string          `json:"-"`
}

type (
	Tool        = bridgetool.Tool
	ToolImage   = bridgetool.Image
	ToolResult  = bridgetool.Result
	ToolRequest = bridgetool.Request
)

const ToolPrefix = "mcp__pw__"

const DeferredToolResult = "PW is joining this task at the batch boundary."

type BoundaryRequest struct {
	Event                string
	Calls                []ToolRequest
	LastAssistantMessage string
	Deferred             bool
	// Send hands the running Claude Code user messages that its next request carries; only a PostToolBatch boundary has one.
	Send func(context.Context, []UserMessage) error
}

type Config struct {
	Binary         string
	Env            []string
	Workspace      string
	Model          string
	Effort         string
	SessionID      string
	TranscriptPath string
	SessionStarted func(string, string)
	Resume         bool
	Instructions   string
	SystemPrompt   string
	Tools          []string
	MaxTurns       int
	MaxRetries     *int
	MCPTools       []Tool
	HookCommand    string
	AddDirs        []string
	Authorize      func(context.Context, ToolRequest) (Decision, error)
	Boundary       func(context.Context, BoundaryRequest) (Decision, error)
	// Policy runs before every launch of Claude Code; a Config without one never launches it.
	Policy Policy
}

// Policy reports whether Claude Code may run now.
type Policy func(context.Context) error

var ErrNoPolicy = errors.New("Claude Code cannot start without a policy check")

type diagnosticBuffer struct{ buffer bytes.Buffer }

func (b *diagnosticBuffer) String() string { return b.buffer.String() }

func (b *diagnosticBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if remaining := 8192 - b.buffer.Len(); remaining > 0 {
		_, _ = b.buffer.Write(p[:min(len(p), remaining)])
	}
	return n, nil
}

type Block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// Blocks reads message content, which Claude Code writes as plain text when it replays a text prompt.
type Blocks []Block

func (b *Blocks) UnmarshalJSON(data []byte) error {
	var text string
	if json.Unmarshal(data, &text) == nil {
		*b = nil
		if text != "" {
			*b = Blocks{{Type: "text", Text: text}}
		}
		return nil
	}
	return json.Unmarshal(data, (*[]Block)(b))
}

type stopReason string

func (s *stopReason) UnmarshalJSON(data []byte) error {
	// Optional diagnostics must not make an otherwise valid frame unusable.
	var reason string
	_ = json.Unmarshal(data, &reason)
	*s = stopReason(reason)
	return nil
}

type Event struct {
	Type            string  `json:"type"`
	Subtype         string  `json:"subtype"`
	SessionID       string  `json:"session_id"`
	Version         string  `json:"claude_code_version"`
	UUID            string  `json:"uuid"`
	IsReplay        bool    `json:"isReplay"`
	ParentToolUseID *string `json:"parent_tool_use_id"`
	Response        struct {
		RequestID string `json:"request_id"`
	} `json:"response"`
	Result        string          `json:"result"`
	StopReason    stopReason      `json:"stop_reason,omitempty"`
	IsError       bool            `json:"is_error"`
	Error         json.RawMessage `json:"error"`
	Errors        []string        `json:"errors"`
	Attempt       int             `json:"attempt"`
	MaxRetries    int             `json:"max_retries"`
	RetryDelayMS  int64           `json:"retry_delay_ms"`
	ErrorStatus   int             `json:"error_status"`
	RateLimitInfo *RateLimitInfo  `json:"rate_limit_info"`
	Message       struct {
		Content    Blocks      `json:"content"`
		ID         string      `json:"id"`
		Model      string      `json:"model"`
		StopReason stopReason  `json:"stop_reason,omitempty"`
		Usage      *TokenUsage `json:"usage"`
	} `json:"message"`
	Event struct {
		Type         string `json:"type"`
		Index        int    `json:"index"`
		ContentBlock Block  `json:"content_block"`
		Message      struct {
			ID    string      `json:"id"`
			Model string      `json:"model"`
			Usage *TokenUsage `json:"usage"`
		} `json:"message"`
		Usage *TokenUsageUpdate `json:"usage"`
		Delta struct {
			Type        string     `json:"type"`
			Text        string     `json:"text"`
			Thinking    string     `json:"thinking"`
			PartialJSON string     `json:"partial_json"`
			StopReason  stopReason `json:"stop_reason,omitempty"`
		} `json:"delta"`
	} `json:"event"`
	Usage      TokenUsage `json:"usage"`
	ModelUsage map[string]struct {
		ContextWindow int64 `json:"contextWindow"`
	} `json:"modelUsage"`
}

type TokenUsage struct {
	Input       int64 `json:"input_tokens"`
	Output      int64 `json:"output_tokens"`
	CacheRead   int64 `json:"cache_read_input_tokens"`
	CacheCreate int64 `json:"cache_creation_input_tokens"`
}

type TokenUsageUpdate struct {
	Input       *int64 `json:"input_tokens"`
	Output      *int64 `json:"output_tokens"`
	CacheRead   *int64 `json:"cache_read_input_tokens"`
	CacheCreate *int64 `json:"cache_creation_input_tokens"`
}

func (u *TokenUsageUpdate) Apply(previous TokenUsage) TokenUsage {
	if u.Input != nil {
		previous.Input = *u.Input
	}
	if u.Output != nil {
		previous.Output = *u.Output
	}
	if u.CacheRead != nil {
		previous.CacheRead = *u.CacheRead
	}
	if u.CacheCreate != nil {
		previous.CacheCreate = *u.CacheCreate
	}
	return previous
}

// APIFailure reports an assistant frame Claude Code wrote for a failed request rather than model output.
func (e Event) APIFailure() bool {
	return e.Type == "assistant" && len(e.Error) > 0 && string(e.Error) != "null"
}

// APIRetry reports Claude Code announcing a retry of a failed request; ErrorStatus is zero for a dropped connection.
func (e Event) APIRetry() bool {
	return e.Type == "system" && e.Subtype == "api_retry"
}

func (e *Event) UnmarshalJSON(data []byte) error {
	type wireEvent Event
	frame := struct {
		*wireEvent
		Event    json.RawMessage `json:"event"`
		Response json.RawMessage `json:"response"`
	}{wireEvent: (*wireEvent)(e)}
	if err := json.Unmarshal(data, &frame); err != nil {
		return err
	}
	switch e.Type {
	case "stream_event":
		return json.Unmarshal(frame.Event, &e.Event)
	case "control_response":
		return json.Unmarshal(frame.Response, &e.Response)
	}
	return nil
}

func environment(cfg Config) []string {
	if cfg.Env != nil {
		return cfg.Env
	}
	return os.Environ()
}

func runtimeSettings(cfg Config) map[string]any {
	variables := map[string]string{"DISABLE_COMPACT": "1"}
	if cfg.MaxRetries != nil {
		variables["CLAUDE_CODE_MAX_RETRIES"] = strconv.Itoa(max(0, *cfg.MaxRetries))
		variables["CLAUDE_CODE_RETRY_WATCHDOG"] = "0"
	}
	return map[string]any{
		"env":                       variables,
		"disableAllHooks":           true,
		"disableClaudeAiConnectors": true,
		"autoMemoryEnabled":         false,
		"syncClaudeAiPlugins":       false,
	}
}

func command(ctx context.Context, cfg Config, args ...string) (*exec.Cmd, error) {
	if err := cfg.allowed(ctx); err != nil {
		return nil, err
	}
	// procgroup's SysProcAttr skips os/exec's own check, which leaves a missing directory reported as a missing binary.
	if cfg.Workspace != "" {
		if _, err := os.Stat(cfg.Workspace); errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("Claude Code can't start in %s, which no longer exists", cfg.Workspace)
		}
	}
	cmd := exec.CommandContext(ctx, executable(cfg.Binary), args...)
	cmd.Dir, cmd.Env = cfg.Workspace, environment(cfg)
	procgroup.Set(cmd)
	cmd.Cancel = func() error { return procgroup.Interrupt(cmd) }
	cmd.WaitDelay = 5 * time.Second
	return cmd, nil
}

func (c Config) allowed(ctx context.Context) error {
	if c.Policy == nil {
		return ErrNoPolicy
	}
	return c.Policy(ctx)
}

func scanEvents(input io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	return scanner
}

func startCommand(cmd *exec.Cmd) (*os.File, <-chan error, error) {
	stdout, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Stdout = writer
	if err := cmd.Start(); err != nil {
		_ = writer.Close()
		_ = stdout.Close()
		return nil, nil, err
	}
	_ = writer.Close()
	waited := make(chan error, 1)
	go func() { err := cmd.Wait(); _ = procgroup.Kill(cmd); waited <- err }()
	return stdout, waited, nil
}

type AuthStatus struct {
	LoggedIn         bool   `json:"loggedIn"`
	AuthMethod       string `json:"authMethod"`
	Email            string `json:"email"`
	SubscriptionType string `json:"subscriptionType"`
}

var ErrNotInstalled = errors.New("Claude Code is required; install it on the session host with the official installer or make 'claude' available on the daemon's PATH")

// toolCallTimeoutMs lifts Claude Code's 300s MCP idle abort for pw tools, which bound themselves as pw's own loop does.
const toolCallTimeoutMs = 24 * 60 * 60 * 1000

func Installed() bool {
	_, err := exec.LookPath(executable("claude"))
	return err == nil
}

// executable falls back to the official installer's ~/.local/bin, which a daemon started outside a login shell lacks.
func executable(name string) string {
	if name != "claude" {
		return name
	}
	if _, err := exec.LookPath(name); err == nil {
		return name
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return name
	}
	installed, err := exec.LookPath(filepath.Join(home, ".local", "bin", name))
	if err != nil {
		return name
	}
	return installed
}

// ErrNotSubscribed is Claude Code answering that the account isn't signed in with a Claude subscription, whether signed out, as ErrSignInRequired is, or signed in another way.
var ErrNotSubscribed = errors.New("Claude Code is not signed in with a Claude subscription")

var ErrSignInRequired error = signInRequiredError{}

type signInRequiredError struct{}

func (signInRequiredError) Error() string {
	return "Claude Code is not signed in; open /claude-code and press l to sign in"
}

func (signInRequiredError) SignInRequired() bool { return true }

func (signInRequiredError) Is(target error) bool { return target == ErrNotSubscribed }

var subscriptionStatusTimeout = 15 * time.Second

// ErrTimedOut is Claude Code not answering a check or query in time.
var ErrTimedOut = errors.New("Claude Code did not answer in time")

// `claude auth status` takes from under a second to over 15 when cold, and every
// turn and helper call checks first, so a recent success stands in for it.
const subscriptionCheckTTL = 5 * time.Minute

type subscriptionCheck struct {
	started time.Time
	passed  bool
}

var subscriptionChecks = struct {
	sync.Mutex
	latest map[string]subscriptionCheck
	// answered is the last check Claude Code answered, which a check that stalls leaves standing.
	answered map[string]subscriptionCheck
	flight   singleflight.Group
}{latest: map[string]subscriptionCheck{}, answered: map[string]subscriptionCheck{}}

func subscriptionCheckKey(cfg Config) string {
	return executable(cfg.Binary) + "\x00" + strings.Join(environment(cfg), "\x00")
}

// recordSubscriptionCheck keeps the check that started last, so a slow pass cannot undo a sign-out found meanwhile.
func recordSubscriptionCheck(key string, started time.Time, passed bool) {
	subscriptionChecks.Lock()
	defer subscriptionChecks.Unlock()
	keepLatestCheck(subscriptionChecks.latest, key, subscriptionCheck{started: started, passed: passed})
}

func keepLatestCheck(checks map[string]subscriptionCheck, key string, check subscriptionCheck) {
	if latest, ok := checks[key]; !ok || !latest.started.After(check.started) {
		checks[key] = check
	}
}

// lastAnswerPassed reports whether the last check Claude Code answered found the account signed in.
func lastAnswerPassed(key string) bool {
	subscriptionChecks.Lock()
	defer subscriptionChecks.Unlock()
	return subscriptionChecks.answered[key].passed
}

func recentlyPassed(key string) bool {
	subscriptionChecks.Lock()
	check := subscriptionChecks.latest[key]
	subscriptionChecks.Unlock()
	return check.passed && withinCheckTTL(check.started)
}

// withinCheckTTL goes by the wall clock, since the monotonic one stops while the computer sleeps.
func withinCheckTTL(at time.Time) bool {
	age := time.Now().Round(0).Sub(at.Round(0))
	return age >= 0 && age < subscriptionCheckTTL
}

// SignInStall is a sign-in check that Claude Code didn't answer in time, which says nothing about the account.
type SignInStall struct {
	error
	key   string
	ended time.Time
	// passes lets an account last seen signed in go on: Claude Code still refuses a request it isn't signed in for.
	passes bool
}

func (s *SignInStall) Unwrap() error { return s.error }

type signInWaitKey struct{}

// signInWait holds the last stall a turn waited out.
type signInWait = atomic.Pointer[SignInStall]

// WaitOnceForSignIn has a turn's requests wait out one stalled sign-in check between them: the answer the first of them got stands for the rest, until a request fails or for as long as a pass would.
func WaitOnceForSignIn(ctx context.Context) context.Context {
	return context.WithValue(ctx, signInWaitKey{}, new(signInWait))
}

// WithoutSignInWait is for work that goes on after the turn it began in, and so asks Claude Code again.
func WithoutSignInWait(ctx context.Context) context.Context {
	return context.WithValue(ctx, signInWaitKey{}, (*signInWait)(nil))
}

// NoteSignInStall records the stall that err ended with, if any, as one ctx's turn waited out. A turn that waited on another request's work, rather than on the check, passes that work's error.
func NoteSignInStall(ctx context.Context, err error) {
	wait, _ := ctx.Value(signInWaitKey{}).(*signInWait)
	if stall, ok := errors.AsType[*SignInStall](err); ok && wait != nil {
		wait.Store(stall)
	}
}

// waitedOut is the stall that answers a request of ctx's turn, nil when the request has to ask Claude Code.
func waitedOut(ctx context.Context, key string) *SignInStall {
	wait, _ := ctx.Value(signInWaitKey{}).(*signInWait)
	if wait == nil {
		return nil
	}
	stall := wait.Load()
	if stall == nil || stall.key != key || !withinCheckTTL(stall.ended) {
		return nil
	}
	subscriptionChecks.Lock()
	defer subscriptionChecks.Unlock()
	// A request that failed since, or a check begun since, may know better.
	if !subscriptionChecks.latest[key].started.Before(stall.ended) {
		return nil
	}
	return stall
}

func SubscriptionStatus(ctx context.Context, cfg Config) (AuthStatus, error) {
	if cfg.Binary == "" {
		cfg.Binary = "claude"
	}
	return recordedSubscriptionStatus(ctx, cfg, subscriptionCheckKey(cfg))
}

func recordedSubscriptionStatus(ctx context.Context, cfg Config, key string) (AuthStatus, error) {
	started := time.Now()
	status, err := subscriptionStatus(ctx, cfg)
	// A caller giving up says nothing about the account.
	if ctx.Err() == nil || !errors.Is(err, ctx.Err()) {
		recordSubscriptionCheck(key, started, err == nil)
		if !errors.Is(err, ErrTimedOut) {
			subscriptionChecks.Lock()
			keepLatestCheck(subscriptionChecks.answered, key, subscriptionCheck{started: started, passed: err == nil})
			subscriptionChecks.Unlock()
		}
	}
	return status, err
}

func subscriptionStatus(parent context.Context, cfg Config) (AuthStatus, error) {
	ctx, cancel := context.WithTimeout(parent, subscriptionStatusTimeout)
	defer cancel()
	cmd, err := command(ctx, cfg, "auth", "status")
	if err != nil {
		return AuthStatus{}, err
	}
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 2 * time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	status := AuthStatus{}
	runErr := cmd.Run()
	if runErr != nil {
		if errors.Is(runErr, exec.ErrNotFound) {
			return status, ErrNotInstalled
		}
		if parent.Err() != nil {
			return status, parent.Err()
		}
		if ctx.Err() != nil {
			return status, classedError{fmt.Errorf("Claude Code did not report its sign-in status within %s; try again", subscriptionStatusTimeout), ErrTimedOut}
		}
		if cmd.Process == nil {
			return status, fmt.Errorf("read Claude Code authentication status: %w", runErr)
		}
	}
	if err := json.Unmarshal(out.Bytes(), &status); err != nil {
		return status, fmt.Errorf("read Claude Code authentication status: %w", errors.Join(runErr, err))
	}
	if !status.LoggedIn {
		return status, ErrSignInRequired
	}
	if runErr != nil {
		return status, fmt.Errorf("read Claude Code authentication status: %w", runErr)
	}
	if status.AuthMethod != "claude.ai" && status.AuthMethod != "oauth_token" {
		return status, classedError{fmt.Errorf("Claude subscription authentication is required (active method: %s); sign in with /claude-code and remove overriding API keys or provider settings", status.AuthMethod), ErrNotSubscribed}
	}
	return status, nil
}

// CheckSubscription fails unless the account is signed in with a subscription, or was when Claude Code last answered and doesn't answer now.
func CheckSubscription(ctx context.Context, cfg Config) error {
	err := ConfirmSubscription(ctx, cfg)
	if stall, ok := errors.AsType[*SignInStall](err); ok && stall.passes {
		return nil
	}
	return err
}

// ConfirmSubscription is CheckSubscription for a request that can go without: any stalled check fails it, with a SignInStall.
func ConfirmSubscription(ctx context.Context, cfg Config) error {
	if cfg.Binary == "" {
		cfg.Binary = "claude"
	}
	key := subscriptionCheckKey(cfg)
	joined, err := shareSubscriptionCheck(ctx, cfg, key)
	// The account may have signed in after the joined check began and before this request. That check has ended, so any running now began after this request.
	if joined && errors.Is(err, ErrNotSubscribed) {
		_, err = shareSubscriptionCheck(ctx, cfg, key)
	}
	return err
}

// shareSubscriptionCheck joins the check running for key or starts one, and reports whether it joined.
func shareSubscriptionCheck(ctx context.Context, cfg Config, key string) (bool, error) {
	if recentlyPassed(key) {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if stall := waitedOut(ctx, key); stall != nil {
		return false, stall
	}
	joined := true
	// A turn and its helper requests start together, so they share one check, which outlives a caller that gives up.
	check := subscriptionChecks.flight.DoChan(key, func() (any, error) {
		joined = false
		if recentlyPassed(key) {
			return nil, nil
		}
		_, err := recordedSubscriptionStatus(context.WithoutCancel(ctx), cfg, key)
		if errors.Is(err, ErrTimedOut) {
			err = &SignInStall{error: err, key: key, ended: time.Now(), passes: lastAnswerPassed(key)}
		}
		return nil, err
	})
	select {
	case result := <-check:
		NoteSignInStall(ctx, result.Err)
		return joined, result.Err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// recheckAfterFailure makes the next request check again, since a failed one may mean the account signed out after its last check.
func recheckAfterFailure(ctx context.Context, cfg Config, err error) error {
	if err != nil && ctx.Err() == nil {
		recordSubscriptionCheck(subscriptionCheckKey(cfg), time.Now(), false)
	}
	return err
}

func Run(ctx context.Context, cfg Config, content any, emit func(Event) error) error {
	if cfg.Binary == "" {
		cfg.Binary = "claude"
	}
	if cfg.Authorize == nil || cfg.HookCommand == "" {
		return errors.New("Claude Code requires a permission host")
	}
	if err := CheckSubscription(ctx, cfg); err != nil {
		return err
	}
	return recheckAfterFailure(ctx, cfg, runCLI(ctx, cfg, content, emit))
}

func runCLI(ctx context.Context, cfg Config, content any, emit func(Event) error) error {
	input, err := json.Marshal(userFrame(cfg.SessionID, UserMessage{Content: content}))
	if err != nil {
		return fmt.Errorf("encode Claude input: %w", err)
	}
	if cfg.Resume && cfg.TranscriptPath != "" {
		info, err := os.Stat(cfg.TranscriptPath)
		if err != nil {
			return fmt.Errorf("Claude conversation transcript is unavailable: %w", err)
		}
		if !filepath.IsAbs(cfg.TranscriptPath) || !info.Mode().IsRegular() {
			return errors.New("Claude conversation transcript must be an absolute path to a regular file")
		}
	}

	identity, overHTTP := httpHooks(ctx, cfg)
	live, stdin := newLiveInput(cfg.SessionID, append(input, '\n'))
	defer live.close()
	host, err := newSessionPermissionHost(ctx, cfg.Authorize, cfg.SessionStarted, cfg.Boundary, live, cfg.MCPTools...)
	if err != nil {
		return err
	}
	defer host.close()
	dir, err := privateDir("session-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	settingsPath := filepath.Join(dir, "settings.json")
	endpoint := host.url + "/hook"
	settings := runtimeSettings(cfg)
	settings["disableAllHooks"] = false
	maps.Copy(settings, hookSettings(cfg, endpoint, host.token, overHTTP))
	data, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	if err := os.WriteFile(settingsPath, data, 0600); err != nil {
		return err
	}
	mcpConfig, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"pw": map[string]any{"type": "http", "url": host.url + "/mcp", "alwaysLoad": true, "timeout": toolCallTimeoutMs, "headers": map[string]string{"Authorization": "Bearer " + host.token}}}})
	if err != nil {
		return err
	}
	mcpPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(mcpPath, mcpConfig, 0600); err != nil {
		return err
	}
	// The hook forwarder reads the token from a file in pw's state, not the environment, which on macOS any process of the user's, a sandboxed one included, reads through sysctl; it opens the session's MCP tools.
	tokenPath := filepath.Join(dir, "hook-token")
	if err := os.WriteFile(tokenPath, []byte(host.token), 0600); err != nil {
		return err
	}
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--replay-user-messages", "--setting-sources", "", "--settings", settingsPath,
		"--strict-mcp-config", "--mcp-config", mcpPath, "--permission-prompt-tool", "mcp__pw__approve", "--permission-mode", "default",
		"--system-prompt-snapshot", "off", "--disable-slash-commands"}
	tools := cfg.Tools
	if tools == nil {
		tools = []string{"Read", "Write", "Edit", "Glob", "Grep", "Bash", "AskUserQuestion"}
	}
	args = append(args, "--tools", strings.Join(tools, ","))
	if cfg.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(cfg.MaxTurns))
	}
	if cfg.Resume {
		resume := cfg.SessionID
		if cfg.TranscriptPath != "" {
			resume = cfg.TranscriptPath
		}
		args = append(args, "--resume", resume)
	} else {
		args = append(args, "--session-id", cfg.SessionID)
	}
	if cfg.Model != "" && cfg.Model != "default" {
		args = append(args, "--model", cfg.Model)
	}
	if cfg.Effort != "" && cfg.Effort != "default" {
		args = append(args, "--effort", cfg.Effort)
	}
	if cfg.Instructions != "" {
		args = append(args, "--append-system-prompt", cfg.Instructions)
	}
	if cfg.SystemPrompt != "" {
		promptPath := filepath.Join(dir, "system-prompt.txt")
		if err := os.WriteFile(promptPath, []byte(cfg.SystemPrompt), 0600); err != nil {
			return err
		}
		args = append(args, "--system-prompt-file", promptPath)
	}
	for _, dir := range cfg.AddDirs {
		args = append(args, "--add-dir", dir)
	}
	cfg.Env = bridgetool.BypassProxy(append(environment(cfg), "PW_CODE_CLAUDE_HOOK_URL="+endpoint, "PW_CODE_CLAUDE_HOOK_TOKEN_FILE="+tokenPath, "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1", "ENABLE_TOOL_SEARCH=false", "MCP_TOOL_TIMEOUT="+strconv.Itoa(toolCallTimeoutMs)), "127.0.0.1")
	err = streamCLI(host.ctx, cfg, args, stdin, live, func(event Event) error {
		if event.Type == "system" && event.Subtype == "init" {
			if !host.ready.Load() {
				return errors.New("Claude Code did not activate the required permission hook")
			}
			// Without onFailure, a hook that can't reach PW lets the tool run, so a Claude Code replaced since its check must not start.
			if overHTTP && !supportsHTTPHooks(event.Version) {
				forgetHookCheck(identity)
				return fmt.Errorf("Claude Code reports version %q, not the one piko checked before starting it; send the message again", event.Version)
			}
		}
		if err := emit(event); err != nil {
			return err
		}
		if overHTTP && refusesHookURL(event, endpoint) {
			refuseHTTPHooks(identity)
			return ErrHookURLRefused
		}
		return nil
	})
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.boundaryErr != nil {
		return errors.Join(err, host.boundaryErr)
	}
	return err
}

// RateLimitInfo is a rate_limit_event's report on the subscription's usage window.
type RateLimitInfo struct {
	Status         string `json:"status"`
	ResetsAt       int64  `json:"resetsAt"`
	IsUsingOverage bool   `json:"isUsingOverage"`
}

type ResultError struct {
	Subtype string
	Message string
}

func (e *ResultError) Error() string { return "Claude Code: " + e.Message }

func streamCLI(ctx context.Context, cfg Config, args []string, input io.Reader, live *liveInput, emit func(Event) error) error {
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	cmd, err := command(runCtx, cfg, args...)
	if err != nil {
		return err
	}
	cmd.Stdin = input
	var diagnostics diagnosticBuffer
	cmd.Stderr = &diagnostics
	stdout, waited, err := startCommand(cmd)
	if err != nil {
		return fmt.Errorf("start Claude Code: %w", err)
	}
	defer stdout.Close()
	scanner := scanEvents(stdout)
	var streamErr error
	resultSeen, held := false, false
	for scanner.Scan() {
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			streamErr = fmt.Errorf("decode Claude Code event: %w", err)
			break
		}
		if cfg.MaxRetries != nil && event.APIRetry() &&
			(event.Attempt > max(0, *cfg.MaxRetries) || event.MaxRetries > max(0, *cfg.MaxRetries) || event.Attempt < 0 || event.RetryDelayMS < 0) {
			streamErr = errors.New("Claude Code exceeded PW's request retry policy. Check Claude Code's managed retry settings before continuing")
			break
		}
		if live != nil && event.Type == "control_response" {
			live.acknowledge(event.Response.RequestID)
			continue
		}
		if event.Type == "user" && event.IsReplay {
			live.take(event.UUID)
		}
		if event.Type == "result" {
			resultSeen = true
			held = live.holding()
			if !held {
				live.close()
			}
			if event.IsError {
				streamErr = &ResultError{Subtype: event.Subtype, Message: strings.Join(append(event.Errors, event.Result), " ")}
			}
		}
		if err := emit(event); err != nil {
			streamErr = err
			break
		}
		if held {
			break
		}
	}
	if held {
		// Claude Code would answer the held message once its input ends, in a turn PW doesn't run; PW keeps the message in its own history.
		_ = procgroup.Kill(cmd)
	}
	live.close()
	readErr := scanner.Err()
	if streamErr != nil || readErr != nil {
		cancelRun()
	}
	err = <-waited
	if held {
		err = nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if streamErr != nil {
		return streamErr
	}
	if readErr != nil {
		return fmt.Errorf("read Claude Code output: %w", readErr)
	}
	if err != nil {
		return fmt.Errorf("Claude Code exited unsuccessfully: %w: %s", err, strings.TrimSpace(diagnostics.String()))
	}
	if !resultSeen {
		return errors.New("Claude Code exited without a result")
	}
	return nil
}
