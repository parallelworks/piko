package code

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

var helperConnectionRetries = parallelworks.DefaultRetryConfig().MaxRetries

type completionSettings struct {
	client     *parallelworks.Client
	model      string
	account    string
	allocation string
	workspace  string
}

func (a *Agent) completionSettings(model string) completionSettings {
	a.modelMu.Lock()
	if model == "" {
		model = a.model
	} else if serverapi.IsClaudeModel(a.model) && !strings.Contains(model, "/") {
		model = serverapi.ClaudeModelPrefix + model
	}
	settings := completionSettings{model: model, account: a.claudeAccount, allocation: a.allocation, workspace: a.workspace}
	a.modelMu.Unlock()
	settings.client = a.currentClient()
	if a.parentRoot != nil {
		settings.account = a.ClaudeAccount()
	}
	return settings
}

// connectionRetries matches parallelworks.WithStreamRetry, which never retries an HTTP error.
func claudeCompletion(ctx context.Context, settings completionSettings, effort string, messages []parallelworks.ChatMessage, onProgress func(), connectionRetries int) StreamResult {
	if err := checkTurnInference(ctx); err != nil {
		return StreamResult{Err: err}
	}
	var system, prompt []string
	for _, message := range messages {
		text, ok := message.Content.(string)
		if !ok || len(message.ToolCalls) > 0 {
			return StreamResult{Err: errors.New("helper inference requires text-only messages")}
		}
		switch message.Role {
		case "system":
			system = append(system, text)
		case "user":
			prompt = append(prompt, text)
		default:
			return StreamResult{Err: errors.New("helper inference requires system and user messages")}
		}
	}
	if err := requireClaudeCode(ctx, settings.client); err != nil {
		return StreamResult{Err: err}
	}
	cfg, err := claudeAccountConfig(settings.client, settings.account, false)
	if err != nil {
		return StreamResult{Err: err}
	}
	cfg.Model, cfg.Effort = strings.TrimPrefix(settings.model, serverapi.ClaudeModelPrefix), effort
	cfg.Workspace = settings.workspace
	cfg.MaxRetries = new(connectionRetries)
	cfg.SystemPrompt = strings.Join(system, "\n\n")
	var text strings.Builder
	var result StreamResult
	result.Err = claudecode.Complete(ctx, cfg, strings.Join(prompt, "\n\n"), func(event claudecode.Event) error {
		if onProgress != nil {
			onProgress()
		}
		if event.APIFailure() {
			return nil
		}
		if event.APIRetry() && event.ErrorStatus > 0 {
			return fmt.Errorf("Claude helper request failed (HTTP %d)", event.ErrorStatus)
		}
		if event.Type == "assistant" {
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
	result.Content = text.String()
	return result
}
