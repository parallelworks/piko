package code

import (
	"context"
	"fmt"

	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// promptCompleter backs prompt hooks with the session's client and model.
type promptCompleter struct{ agent *Agent }

func (p promptCompleter) Complete(ctx context.Context, model, prompt string) (string, error) {
	return p.complete(ctx, model, prompt, nil)
}

// complete is Complete for a caller watching for a stall: onProgress hears every streamed event.
func (p promptCompleter) complete(ctx context.Context, model, prompt string, onProgress func()) (string, error) {
	a := p.agent
	a.ensureModelMetadata(ctx)
	settings := a.completionSettings(model)
	model = settings.model
	recorder := a.usageRecorder(ctx, "hook")
	messages := []parallelworks.ChatMessage{{Role: "user", Content: prompt}}
	if serverapi.IsClaudeModel(model) {
		result := claudeCompletion(ctx, settings, "", messages, onProgress, 0)
		recorder.record(model, result, messages, nil)
		return result.Content, result.Err
	}
	a.modelMetadataMu.RLock()
	useResponses := a.responsesModels[model]
	a.modelMetadataMu.RUnlock()
	result := collectStream(startTurnStream(ctx, settings.client, model, messages, nil, settings.allocation, "", turnTransport{responses: useResponses}), nil, nil, onProgress)
	recorder.record(model, result, messages, nil)
	return result.Content, result.Err
}

const hookAgentTokenBudget = 30_000

// agentHookRunner backs agent hooks with a throwaway read-only Agent: nil
// confirm callbacks fail closed, and an empty session id means nothing is
// persisted under code-sessions.
type agentHookRunner struct {
	agent  *Agent
	source *permissions.Engine
	remote bool
}

func (a *Agent) checkerHooks(engine *hooks.Engine) *hooks.Engine {
	return engine.WithAgentAtDispatch(func() hooks.AgentRunner {
		return agentHookRunner{agent: a.subagentRoot(), source: a.engine, remote: a.engine.RemoteTurn()}
	})
}

func (r agentHookRunner) RunHookAgent(ctx context.Context, prompt string) (bool, string, error) {
	if err := checkTurnInference(ctx); err != nil {
		return false, "", err
	}
	a := r.agent
	settings := a.completionSettings("")
	verifier := NewAgent(AgentConfig{
		Client:         a.currentClient(),
		LogCtx:         a.logCtx,
		Model:          settings.model,
		ClaudeAccount:  settings.account,
		Allocation:     settings.allocation,
		Workspace:      a.cwd(),
		sharedBaseline: a.repositoryBaseline(),
		Mode:           permissions.ModeReadOnly,
		Rules:          a.checkerDenyRules(),
		MaxTurnTokens:  hookAgentTokenBudget,
	})
	defer verifier.Close(ctx)
	source := r.source
	if source == nil {
		source = a.engine
	}
	verifier.engine.CheckFor(source, r.remote || remoteCommand(ctx) || source.RemoteTurn())
	recorder := a.usageRecorder(ctx, "hook_agent")
	verifier.usageParent = &recorder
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
