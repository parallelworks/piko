package fakeclaude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
)

// Version is the Claude Code the fake reports unless PW_CLAUDE_VERSION names another.
const Version = "2.1.325"

func version(env map[string]string) string {
	if v := env["PW_CLAUDE_VERSION"]; v != "" {
		return v
	}
	return Version
}

type hookHandler struct {
	Type      string            `json:"type"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	OnFailure string            `json:"onFailure"`
}

// hookRunner plays Claude Code's hook runner over the settings pw code passed.
type hookRunner struct {
	handlers   map[string][]hookHandler
	restricted bool
	allowed    []string
	// down names the events whose hook can't reach pw code's permission host.
	down     []string
	endpoint string
	client   *http.Client
}

func newHookRunner(env map[string]string, settings string) (*hookRunner, error) {
	data := []byte(settings)
	if !json.Valid(data) {
		var err error
		if data, err = os.ReadFile(settings); err != nil {
			return nil, err
		}
	}
	var parsed struct {
		Hooks map[string][]struct {
			Hooks []hookHandler `json:"hooks"`
		} `json:"hooks"`
		AllowedHTTPHookURLs *[]string `json:"allowedHttpHookUrls"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, err
	}
	r := &hookRunner{handlers: map[string][]hookHandler{}, down: strings.Split(env["PW_CLAUDE_HOOK_DOWN"], ","), endpoint: env["PW_CODE_CLAUDE_HOOK_URL"], client: &http.Client{Transport: &http.Transport{Proxy: nil}}}
	for event, groups := range parsed.Hooks {
		for _, group := range groups {
			r.handlers[event] = append(r.handlers[event], group.Hooks...)
		}
	}
	if parsed.AllowedHTTPHookURLs != nil {
		r.restricted, r.allowed = true, *parsed.AllowedHTTPHookURLs
	}
	// PW_CLAUDE_MANAGED_HOOK_URLS is an organization allowlist that pw code's own settings can't widen.
	if managed, ok := env["PW_CLAUDE_MANAGED_HOOK_URLS"]; ok {
		r.restricted, r.allowed = true, nil
		if err := json.Unmarshal([]byte(managed), &r.allowed); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// run answers one hook event as Claude Code does: a failure that blocks the action returns an error, and one that doesn't returns no output.
func (r *hookRunner) run(ctx context.Context, event string, input []byte) ([]byte, error) {
	for _, handler := range r.handlers[event] {
		switch handler.Type {
		case "command":
			out, err := r.command(ctx, event, input)
			if err != nil {
				return nil, fmt.Errorf("%s hook error: %w", event, err)
			}
			return out, nil
		case "http":
			// SessionStart runs only command and mcp_tool hooks.
			if event == "SessionStart" {
				continue
			}
			out, err := r.post(ctx, event, handler, input)
			if err == nil {
				return out, nil
			}
			if handler.OnFailure == "block" {
				return nil, fmt.Errorf("%s hook error: [%s]: failed; blocking because onFailure is \"block\"\n%w", event, handler.URL, err)
			}
		}
	}
	return nil, nil
}

// command plays `pw code claude-hook`, which exits 2 and so blocks the action when it fails.
func (r *hookRunner) command(ctx context.Context, event string, input []byte) ([]byte, error) {
	if slices.Contains(r.down, event) {
		dead, err := deadURL(ctx)
		if err != nil {
			return nil, err
		}
		_ = os.Setenv("PW_CODE_CLAUDE_HOOK_URL", dead)
		defer func() { _ = os.Setenv("PW_CODE_CLAUDE_HOOK_URL", r.endpoint) }()
	}
	var out bytes.Buffer
	if err := claudecode.ForwardHook(ctx, bytes.NewReader(input), &out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (r *hookRunner) post(ctx context.Context, event string, handler hookHandler, input []byte) ([]byte, error) {
	if r.restricted && !slices.ContainsFunc(r.allowed, func(pattern string) bool { return matchesURLPattern(pattern, handler.URL) }) {
		return nil, fmt.Errorf("HTTP hook blocked: %s does not match any pattern in allowedHttpHookUrls", handler.URL)
	}
	endpoint := handler.URL
	if slices.Contains(r.down, event) {
		var err error
		if endpoint, err = deadURL(ctx); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(input))
	if err != nil {
		return nil, err
	}
	for name, value := range handler.Headers {
		req.Header.Set(name, value)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, nil
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil {
		return nil, errors.New("the hook answered with something other than a JSON object")
	}
	return body, nil
}

func matchesURLPattern(pattern, url string) bool {
	expression := "^" + strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*") + "$"
	matched, err := regexp.MatchString(expression, url)
	return err == nil && matched
}

// deadURL is a loopback address nothing listens on.
func deadURL(ctx context.Context) (string, error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		return "", err
	}
	return "http://" + address + "/hook", nil
}
