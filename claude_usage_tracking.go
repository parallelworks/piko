package code

import (
	"context"
	"encoding/json"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	parallelworks "github.com/parallelworks/sdk/go/v7"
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
		recorder.record(model, StreamResult{Usage: usage}, nil, nil)
	}
	if !u.live {
		estimate := estimateMessagesTokens(dropLeadingSystem(a.snapshotMessages())) + estimateTextTokens(cfg.SystemPrompt+cfg.Instructions)
		if definitions, err := json.Marshal(a.currentTools().Definitions()); err == nil {
			estimate += estimateTextTokens(string(definitions))
		}
		a.usage.SetLiveContextEstimate(estimate)
	}
	if u.window > 0 {
		a.modelMetadataMu.Lock()
		defer a.modelMetadataMu.Unlock()
		// A child can see the root's selection before replacing its cached profile.
		if u.account != a.ClaudeAccount() || u.account != a.ownClaudeAccount() {
			return
		}
		window := u.window
		if learned := a.learnedWindows[model]; learned > 0 {
			window = min(window, learned)
		}
		active := model == a.Model()
		if active {
			a.apiContextWindow = window
			a.modelMetadataLoaded = true
		}
		if a.contextWindows == nil {
			a.contextWindows = map[string]int64{}
		}
		a.contextWindows[model] = window
		if active {
			a.usage.SetContextLimit(window, false)
		}
	}
}

func claudeTokenUsage(tokens claudecode.TokenUsage) *parallelworks.Usage {
	input := tokens.Input + tokens.CacheRead + tokens.CacheCreate
	return &parallelworks.Usage{PromptTokens: input, CompletionTokens: tokens.Output, TotalTokens: input + tokens.Output,
		PromptTokensDetails: &parallelworks.PromptTokensDetails{CachedTokens: tokens.CacheRead}}
}
