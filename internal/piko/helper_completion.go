package piko

import (
	"context"

	"github.com/parallelworks/piko/internal/inference"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// helperBackend answers the stateless, tool-less requests piko makes besides turns.
type helperBackend interface {
	// namingModel is the model to name a session with, or "" for the session's own.
	namingModel(ctx context.Context, a *Agent) string
	completeHelper(ctx context.Context, a *Agent, req helperRequest) inference.Result
	// compactionCompleter is CompactOptions.Complete; nil leaves the summary request to CompactMessages.
	compactionCompleter(a *Agent, req helperRequest) func(context.Context, []parallelworks.ChatMessage) inference.Result
}

type helperRequest struct {
	settings   completionSettings
	messages   []parallelworks.ChatMessage
	effort     string
	onProgress func()
	// retryConnection retries a request whose connection drops, never one an HTTP error refuses.
	retryConnection bool
}

var (
	_ helperBackend = nativeBackend{}
	_ helperBackend = claudeCodeBackend{}
)

func helperBackendFor(model string) helperBackend {
	if b, ok := backends.ForModel(model).(helperBackend); ok {
		return b
	}
	return nativeBackend{}
}

// namingModel is "": a native session has no model known to be both cheaper and allowed.
func (nativeBackend) namingModel(context.Context, *Agent) string { return "" }

func (nativeBackend) completeHelper(ctx context.Context, a *Agent, req helperRequest) inference.Result {
	a.modelMetadataMu.RLock()
	useResponses := a.responsesModels[req.settings.model]
	a.modelMetadataMu.RUnlock()
	var opts []parallelworks.StreamOption
	if req.retryConnection {
		opts = append(opts, parallelworks.WithStreamRetry())
	}
	return inference.Collect(startTurnStream(
		ctx, req.settings.client, req.settings.model, req.messages, nil, req.settings.allocation, req.effort,
		inference.Transport{Responses: useResponses}, opts...,
	), nil, nil, req.onProgress)
}

func (nativeBackend) compactionCompleter(*Agent, helperRequest) func(context.Context, []parallelworks.ChatMessage) inference.Result {
	return nil
}
