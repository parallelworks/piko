package code

import (
	"context"
	"encoding/json"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

type claudeExchangeUsage struct {
	steps            map[string]claudecode.TokenUsage
	current, model   string
	result           claudecode.TokenUsage
	resultSeen, live bool
	window           int64
	account          string
}

func (u *claudeExchangeUsage) observe(a *Agent, event claudecode.Event) {
	if event.ParentToolUseID != nil || event.APIFailure() {
		return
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
	if id == "" || incoming == nil {
		return
	}
	if u.steps == nil {
		u.steps = map[string]claudecode.TokenUsage{}
	}
	step := u.steps[id]
	if incoming.Input+incoming.CacheRead+incoming.CacheCreate > 0 && (event.Type != "assistant" || step.Input+step.CacheRead+step.CacheCreate == 0) {
		step.Input, step.CacheRead, step.CacheCreate = incoming.Input, incoming.CacheRead, incoming.CacheCreate
	}
	// Full assistant messages repeat the response-start output placeholder.
	step.Output = max(step.Output, incoming.Output)
	u.steps[id] = step
	input := step.Input + step.CacheRead + step.CacheCreate
	if input > 0 {
		if model != "" {
			u.model = model
		}
		a.usage.SetLiveContext(input+step.Output, false)
		u.live = true
	}
}

func (u *claudeExchangeUsage) finish(ctx context.Context, a *Agent, model string, cfg claudecode.Config) {
	var observed claudecode.TokenUsage
	for _, step := range u.steps {
		observed.Input += step.Input
		observed.CacheRead += step.CacheRead
		observed.CacheCreate += step.CacheCreate
		observed.Output += step.Output
	}
	tokens := u.result
	tokens.Input = max(tokens.Input, observed.Input)
	tokens.CacheRead = max(tokens.CacheRead, observed.CacheRead)
	tokens.CacheCreate = max(tokens.CacheCreate, observed.CacheCreate)
	tokens.Output = max(tokens.Output, observed.Output)
	if usage := claudeTokenUsage(tokens); usage.TotalTokens > 0 {
		recorder := a.usageRecorder(ctx, "conversation")
		recorder.preserveLive = true
		recorder.estimated = !u.resultSeen || u.result.Input+u.result.CacheRead+u.result.CacheCreate < observed.Input+observed.CacheRead+observed.CacheCreate || u.result.Output < observed.Output
		recorder.record(model, StreamResult{Usage: usage}, nil, nil)
	}
	if !u.live {
		estimate := estimateMessagesTokens(dropLeadingSystem(a.snapshotMessages())) + estimateTextTokens(cfg.SystemPrompt+cfg.Instructions)
		if definitions, err := json.Marshal(a.currentTools().Definitions()); err == nil {
			estimate += estimateTextTokens(string(definitions))
		}
		a.usage.SetLiveContextEstimate(estimate)
	}
	if u.window <= 0 {
		return
	}
	a.modelMetadataMu.Lock()
	// Under the lock, so an account switch's reset cannot land between this check and the write.
	if u.account != a.ClaudeAccount() {
		a.modelMetadataMu.Unlock()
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
	a.modelMetadataMu.Unlock()
	if active {
		a.usage.SetContextLimit(window, false)
	}
}

func claudeTokenUsage(tokens claudecode.TokenUsage) *parallelworks.Usage {
	input := tokens.Input + tokens.CacheRead + tokens.CacheCreate
	return &parallelworks.Usage{PromptTokens: input, CompletionTokens: tokens.Output, TotalTokens: input + tokens.Output,
		PromptTokensDetails: &parallelworks.PromptTokensDetails{CachedTokens: tokens.CacheRead}}
}
