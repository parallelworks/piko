package piko

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/parallelworks/piko/internal/inference"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/rs/zerolog"
)

type SessionUsage struct {
	RequestID       string              `json:"request_id"`
	SessionID       string              `json:"session_id"`
	Model           string              `json:"model"`
	Ancestors       []string            `json:"ancestors,omitempty"`
	Purpose         string              `json:"purpose"`
	Usage           parallelworks.Usage `json:"tokens"`
	ReasoningTokens int64               `json:"reasoning_tokens,omitempty"`
	Estimated       bool                `json:"estimated,omitempty"`
	Pricing         *ModelPricing       `json:"pricing,omitempty"`
}

type usageRecorder struct {
	tracker      *UsageTracker
	sessionID    string
	generation   uint64
	purpose      string
	ctx          context.Context
	ancestors    []string
	parent       *usageRecorder
	preserveLive bool
	estimated    bool
}

func (a *Agent) usageRecorder(ctx context.Context, purpose string) usageRecorder {
	session := a.SessionId()
	if session != "" {
		a.ensureHeaderOf(session)
	}
	u := a.usage
	u.mu.Lock()
	r := usageRecorder{tracker: u, sessionID: session, generation: u.generation, purpose: purpose, ctx: ctx, parent: a.usageParent}
	parent := u.rollup
	u.mu.Unlock()
	for parent != nil {
		parent.mu.Lock()
		if parent.sessionID != "" {
			r.ancestors = append(r.ancestors, parent.sessionID)
		}
		next := parent.rollup
		parent.mu.Unlock()
		parent = next
	}
	return r
}

func (r usageRecorder) record(model string, result inference.Result, messages []parallelworks.ChatMessage, tools []parallelworks.Tool) {
	usage := result.Usage
	estimated := usage == nil || r.estimated
	if usage == nil {
		if result.Err != nil && !streamResultHasOutput(result) && result.Reasoning == "" {
			return
		}
		input := estimateMessagesTokens(messages)
		if len(tools) > 0 {
			if encoded, err := json.Marshal(tools); err == nil {
				input += estimateTextTokens(string(encoded))
			}
		}
		message := parallelworks.ChatMessage{Role: "assistant", Content: result.Content, ToolCalls: result.ToolCalls}
		setReasoning(&message, result)
		output := estimateMessagesTokens([]parallelworks.ChatMessage{message})
		usage = &parallelworks.Usage{PromptTokens: input, CompletionTokens: output, TotalTokens: input + output}
	}
	if r.parent != nil {
		parent := *r.parent
		parent.estimated = parent.estimated || estimated
		parent.record(model, result, messages, tools)
	}
	u := r.tracker
	u.mu.Lock()
	record := SessionUsage{
		RequestID: uuid.NewString(), SessionID: r.sessionID, Model: model, Purpose: r.purpose, Ancestors: r.ancestors,
		Usage: *usage, ReasoningTokens: result.ReasoningTokens, Estimated: estimated,
	}
	if pricing, ok := u.pricing[model]; ok {
		record.Pricing = &pricing
	}
	if r.sessionID != "" {
		path, err := sessionFilePath(r.sessionID)
		if err == nil {
			err = appendJSONL(path, SessionMessage{Type: "usage", Usage: &record, Timestamp: time.Now()})
		}
		if err != nil {
			u.historyIncomplete = true
			log := zerolog.Ctx(r.ctx)
			log.Warn().Err(err).Str("session", r.sessionID).Msg("Could not save token usage")
		}
	}
	// A naming request may finish after /clear; its usage belongs to the old file.
	if u.generation != r.generation && u.sessionID != r.sessionID {
		u.mu.Unlock()
		return
	}
	u.addRecord(record, true, r.purpose == "conversation" && !r.preserveLive)
	rollup := u.rollup
	u.mu.Unlock()
	rollup.rollupRecord(record)
}

func (u *UsageTracker) addRecord(record SessionUsage, own, updateLive bool) {
	u.addTokens(&record.Usage)
	if record.Pricing != nil {
		u.recordedCost += usageCost(&record.Usage, *record.Pricing)
	}
	u.totalsEstimated = u.totalsEstimated || record.Estimated
	if own {
		u.Turns++
		u.ownInput += record.Usage.PromptTokens
		u.ownOutput += record.Usage.CompletionTokens
	}
	if updateLive && record.Usage.PromptTokens > 0 {
		u.LastInputTokens = record.Usage.PromptTokens + record.Usage.CompletionTokens
		u.lastInputEstimated = record.Estimated
		u.latestPrompt = record.Usage.PromptTokens
	}
}

func (u *UsageTracker) restoreUsage(session *Session, own bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.historyIncomplete = u.historyIncomplete || session.UsageVersion == 0
	for _, record := range session.usageRecords {
		u.addRecord(record, own, false)
	}
}

func usageCost(usage *parallelworks.Usage, pricing ModelPricing) float64 {
	cached := cachedTokens(usage)
	written := min(cacheWriteTokens(usage), usage.PromptTokens-cached)
	cachedRate := rateOr(pricing.CachedInputPerToken, pricing.InputPerToken)
	writeRate := rateOr(pricing.CacheWritePerToken, pricing.InputPerToken)
	return float64(usage.PromptTokens-cached-written)*pricing.InputPerToken + float64(cached)*cachedRate + float64(written)*writeRate + float64(usage.CompletionTokens)*pricing.OutputPerToken
}

func rateOr(rate *float64, fallback float64) float64 {
	if rate == nil {
		return fallback
	}
	return *rate
}
