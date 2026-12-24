package piko

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

var helperConnectionRetries = parallelworks.DefaultRetryConfig().MaxRetries

// Each Claude request starts its own process beside the turn, so four words
// shouldn't also spend the session's larger model and its share of the plan.
const autoNameClaudeModel = serverapi.ClaudeModelPrefix + "haiku"

func (claudeCodeBackend) namingModel(ctx context.Context, a *Agent) string {
	models, err := a.LocalModels(ctx, false)
	if err != nil || !slices.ContainsFunc(models, func(m parallelworks.ModelEntry) bool { return m.ID == autoNameClaudeModel }) {
		return ""
	}
	return autoNameClaudeModel
}

func (claudeCodeBackend) completeHelper(ctx context.Context, _ *Agent, req helperRequest) inference.Result {
	retries := 0
	if req.retryConnection {
		retries = helperConnectionRetries
	}
	return claudeCompletion(ctx, req.settings, req.effort, req.messages, req.onProgress, retries)
}

func (b claudeCodeBackend) compactionCompleter(a *Agent, req helperRequest) func(context.Context, []parallelworks.ChatMessage) inference.Result {
	return func(ctx context.Context, messages []parallelworks.ChatMessage) inference.Result {
		summary := req
		summary.messages = messages
		return b.completeHelper(ctx, a, summary)
	}
}

type completionSettings struct {
	client             *parallelworks.Client
	model              string
	account            string
	antigravityAccount string
	allocation         string
	workspace          string
}

func (a *Agent) completionSettings(model string) completionSettings {
	a.modelMu.Lock()
	model = cmp.Or(serverapi.BesideModel(a.model, model), a.model)
	settings := completionSettings{model: model, account: a.claudeAccount, allocation: a.allocation, workspace: a.cwd()}
	a.modelMu.Unlock()
	settings.client, settings.antigravityAccount = a.currentClient(), a.AntigravityAccount()
	if a.parentRoot != nil {
		settings.account = a.ClaudeAccount()
	}
	return settings
}

// helperText is a helper request's system and user text, which is all a helper request may hold.
func helperText(messages []parallelworks.ChatMessage) (system, prompt string, err error) {
	var systems, prompts []string
	for _, message := range messages {
		text, ok := message.Content.(string)
		if !ok || len(message.ToolCalls) > 0 {
			return "", "", errors.New("helper inference requires text-only messages")
		}
		switch message.Role {
		case "system":
			systems = append(systems, text)
		case "user":
			prompts = append(prompts, text)
		default:
			return "", "", errors.New("helper inference requires system and user messages")
		}
	}
	return strings.Join(systems, "\n\n"), strings.Join(prompts, "\n\n"), nil
}

// connectionRetries matches parallelworks.WithStreamRetry, which never retries an HTTP error.
func claudeCompletion(ctx context.Context, settings completionSettings, effort string, messages []parallelworks.ChatMessage, onProgress func(), connectionRetries int) inference.Result {
	if err := checkTurnInference(ctx); err != nil {
		return inference.Result{Err: err}
	}
	system, prompt, err := helperText(messages)
	if err != nil {
		return inference.Result{Err: err}
	}
	if err := requireClaudeCode(ctx, settings.client); err != nil {
		return inference.Result{Err: err}
	}
	cfg, err := claudeAccountConfig(settings.client, settings.account)
	if err != nil {
		return inference.Result{Err: err}
	}
	cfg.Model, cfg.Effort = strings.TrimPrefix(settings.model, serverapi.ClaudeModelPrefix), effort
	cfg.Workspace = settings.workspace
	cfg.MaxRetries = new(connectionRetries)
	cfg.SystemPrompt = system
	var text strings.Builder
	var result inference.Result
	// Claude Code used up its retries of a lost connection.
	connectionLost := false
	// failure is the class Claude Code gave a failed request, which names an outage more reliably than its message.
	var failure string
	var limit claudecode.RateLimitInfo
	result.Err = claudecode.Complete(ctx, cfg, prompt, func(event claudecode.Event) error {
		if onProgress != nil {
			onProgress()
		}
		if event.Type == "rate_limit_event" && event.RateLimitInfo != nil {
			limit = *event.RateLimitInfo
		}
		if event.APIFailure() {
			_ = json.Unmarshal(event.Error, &failure)
			return nil
		}
		if event.APIRetry() {
			connectionLost = event.ErrorStatus == 0 && event.Attempt >= cmp.Or(event.MaxRetries, connectionRetries)
			if event.ErrorStatus > 0 {
				err := fmt.Errorf("Claude helper request failed (HTTP %d)", event.ErrorStatus)
				if claudeOutageStatus(event.ErrorStatus) {
					return &claudeOutageError{status: event.ErrorStatus, err: err}
				}
				return err
			}
		}
		if event.Type == "assistant" {
			connectionLost = false
			for _, block := range event.Message.Content {
				if block.Type == "tool_use" {
					return errors.New("Claude helper inference attempted a tool call")
				}
				if block.Type == "text" {
					text.WriteString(block.Text)
				}
			}
		}
		if event.Type == "result" {
			if text.Len() == 0 && !event.IsError {
				text.WriteString(event.Result)
			}
			if usage := claudeTokenUsage(event.Usage); usage.TotalTokens > 0 {
				result.Usage = usage
			}
		}
		return nil
	})
	if _, failed := errors.AsType[*claudecode.ResultError](result.Err); failed && (connectionLost || claudeOutageClass(failure, limit)) {
		result.Err = &claudeOutageError{err: result.Err}
	}
	result.Content = text.String()
	return result
}

// claudeOutageClass reports a failure class Claude Code gives a server error, an overload or a lost connection, or a
// rate limit that isn't a reached usage limit.
func claudeOutageClass(class string, limit claudecode.RateLimitInfo) bool {
	return class == "server_error" || class == "rate_limit" && !usageLimitReached(limit)
}

// usageLimitReached reports a usage limit that refuses requests until it resets: not one extra usage serves, nor one
// already reset.
func usageLimitReached(limit claudecode.RateLimitInfo) bool {
	return limit.Status == "rejected" && !limit.IsUsingOverage && limit.ResetsAt > time.Now().Unix()
}
