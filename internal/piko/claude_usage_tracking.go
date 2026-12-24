package piko

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

type claudeExchangeUsage struct {
	steps            map[string]claudecode.TokenUsage
	reported         map[string]bool
	current, model   string
	result           claudecode.TokenUsage
	observed         claudecode.TokenUsage
	resultSeen, live bool
	window           int64
	account          string
}

func (u *claudeExchangeUsage) observe(a *Agent, event claudecode.Event) bool {
	if event.ParentToolUseID != nil || event.APIFailure() {
		return false
	}
	id, model, incoming := "", "", (*claudecode.TokenUsage)(nil)
	switch event.Type {
	case "stream_event":
		switch event.Event.Type {
		case "message_start":
			id, model, incoming = event.Event.Message.ID, event.Event.Message.Model, event.Event.Message.Usage
			u.current = id
		case "message_delta":
			if event.Event.Usage != nil {
				updated := event.Event.Usage.Apply(u.steps[u.current])
				id, incoming = u.current, &updated
			}
		}
	case "assistant":
		id, model, incoming = event.Message.ID, event.Message.Model, event.Message.Usage
		if id == "" {
			id = u.current
		}
	case "result":
		u.result, u.resultSeen = event.Usage, true
		if entry, ok := event.ModelUsage[u.model]; ok {
			u.window = entry.ContextWindow
		} else if len(event.ModelUsage) == 1 {
			for _, entry := range event.ModelUsage {
				u.window = entry.ContextWindow
			}
		}
	}
	if id == "" {
		return false
	}
	if u.steps == nil {
		u.steps = map[string]claudecode.TokenUsage{}
		u.reported = map[string]bool{}
	}
	if incoming != nil {
		u.reported[id] = true
	}
	step, seen := u.steps[id]
	previous := step
	if incoming != nil && incoming.Input+incoming.CacheRead+incoming.CacheCreate > 0 && (event.Type != "assistant" || step.Input+step.CacheRead+step.CacheCreate == 0) {
		step.Input, step.CacheRead, step.CacheCreate = incoming.Input, incoming.CacheRead, incoming.CacheCreate
	}
	// Full assistant messages repeat the response-start output placeholder.
	if incoming != nil {
		step.Output = max(step.Output, incoming.Output)
	}
	u.steps[id] = step
	u.observed.Input += step.Input - previous.Input
	u.observed.CacheRead += step.CacheRead - previous.CacheRead
	u.observed.CacheCreate += step.CacheCreate - previous.CacheCreate
	u.observed.Output += step.Output - previous.Output
	input := step.Input + step.CacheRead + step.CacheCreate
	if input > 0 {
		if model != "" {
			u.model = model
		}
		a.usage.SetLiveContext(input+step.Output, false)
		u.live = true
	}
	return !seen
}

func (u *claudeExchangeUsage) reportedUsage() claudecode.TokenUsage {
	observed := u.observed
	return claudecode.TokenUsage{Input: max(u.result.Input, observed.Input), CacheRead: max(u.result.CacheRead, observed.CacheRead), CacheCreate: max(u.result.CacheCreate, observed.CacheCreate), Output: max(u.result.Output, observed.Output)}
}

func (u *claudeExchangeUsage) finish(ctx context.Context, a *Agent, model string, cfg claudecode.Config) {
	tokens := u.reportedUsage()
	if usage := claudeTokenUsage(tokens); usage.TotalTokens > 0 {
		recorder := a.usageRecorder(ctx, "conversation")
		recorder.preserveLive = true
		recorder.estimated = !u.resultSeen || u.result.Input+u.result.CacheRead+u.result.CacheCreate < tokens.Input+tokens.CacheRead+tokens.CacheCreate || u.result.Output < tokens.Output
		recorder.record(model, inference.Result{Usage: usage}, nil, nil)
	}
	if !u.live {
		a.usage.SetLiveContextEstimate(a.liveContextEstimate(cfg.SystemPrompt + cfg.Instructions))
	}
	if u.window > 0 {
		_ = claudecode.RecordContextWindow(u.account, strings.TrimPrefix(model, serverapi.ClaudeModelPrefix), u.window)
		a.setClaudeContextWindow(u.account, model, u.window)
	}
}

// liveContextEstimate is the context an external agent's conversation takes, for one that doesn't report it: pw's history, its system text and the session's tool definitions.
func (a *Agent) liveContextEstimate(system string) int64 {
	estimate := estimateMessagesTokens(dropLeadingSystem(a.snapshotMessages())) + estimateTextTokens(system)
	if definitions, err := json.Marshal(a.currentTools().Definitions()); err == nil {
		estimate += estimateTextTokens(string(definitions))
	}
	return estimate
}

func claudeTokenUsage(tokens claudecode.TokenUsage) *parallelworks.Usage {
	input := tokens.Input + tokens.CacheRead + tokens.CacheCreate
	return &parallelworks.Usage{PromptTokens: input, CompletionTokens: tokens.Output, TotalTokens: input + tokens.Output,
		PromptTokensDetails: &parallelworks.PromptTokensDetails{CachedTokens: tokens.CacheRead}}
}
