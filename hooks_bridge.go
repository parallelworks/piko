package code

import (
	"context"
	"fmt"

	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// completeOnce runs a single non-streaming completion (same pattern as
// CompactMessages) for prompt hooks. Usage comes back for the caller to record:
// it is a real model call, just not one that stands in for the conversation.
func completeOnce(ctx context.Context, client *parallelworks.Client, model, allocation string, useResponses bool, prompt string) (string, *parallelworks.Usage, error) {
	messages := []parallelworks.ChatMessage{{Role: "user", Content: prompt}}
	result := collectStream(startTurnStream(ctx, client, model, messages, nil, allocation, "", turnTransport{responses: useResponses}), nil, nil, nil)
	if result.Err != nil {
		return "", result.Usage, result.Err
	}
	return result.Content, result.Usage, nil
}

// promptCompleter backs prompt hooks with the session's client and model.
type promptCompleter struct{ agent *Agent }

func (p promptCompleter) Complete(ctx context.Context, model, prompt string) (string, error) {
	a := p.agent
	a.ensureModelMetadata(ctx)
	// Runs on hook goroutines; read shared model state only under the lock.
	a.modelMu.Lock()
	if model == "" {
		model = a.model
	}
	allocation := a.allocation
	a.modelMu.Unlock()
	a.modelMetadataMu.RLock()
	useResponses := a.responsesModels[model]
	a.modelMetadataMu.RUnlock()
	content, usage, err := completeOnce(ctx, a.currentClient(), model, allocation, useResponses, prompt)
	// Counted like compaction: a prompt hook and a /goal check both spend real
	// tokens, and neither is the conversation's live size.
	a.usage.AddAuxiliaryUsage(model, usage)
	return content, err
}

const hookAgentTokenBudget = 30_000

// agentHookRunner backs agent hooks with a throwaway read-only Agent: nil
// confirm callbacks fail closed, and an empty session id means nothing is
// persisted under code-sessions.
type agentHookRunner struct{ agent *Agent }

func (r agentHookRunner) RunHookAgent(ctx context.Context, prompt string) (bool, string, error) {
	a := r.agent
	model, allocation := a.modelSnapshot()
	verifier := NewAgent(AgentConfig{
		Client:        a.currentClient(),
		Model:         model,
		Allocation:    allocation,
		Workspace:     a.workspace,
		Mode:          permissions.ModeReadOnly,
		MaxTurnTokens: hookAgentTokenBudget,
	})
	verifier.SetSystemPrompt("You are a verification agent. Inspect the workspace with the available read-only tools as needed, then answer the question you are given.")
	reply, err := verifier.RunTurn(ctx, prompt)
	if err != nil {
		return false, "", err
	}
	ok, reason, err := hooks.ParseVerdict(reply)
	if err != nil {
		return false, "", fmt.Errorf("agent hook verdict: %w", err)
	}
	return ok, reason, nil
}
