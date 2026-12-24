package inference

import (
	"context"
	"fmt"

	"github.com/parallelworks/piko/host"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// Transport is how a request is sent: over the Responses API, or as chat completions.
type Transport struct {
	Responses bool
	// Summary asks the Responses API for reasoning summaries; chat completions ignore it.
	Summary bool
}

// Stream sends the conversation to the model's endpoint and returns its reply as it arrives. The channel closes after an event that is Done or holds an Err.
func Stream(ctx context.Context, client *parallelworks.Client, model string, messages []parallelworks.ChatMessage, tools []parallelworks.Tool, allocation, effort string, transport Transport, opts ...parallelworks.StreamOption) <-chan Event {
	if transport.Responses {
		return startResponsesStream(ctx, client, model, messages, tools, allocation, effort, transport.Summary, opts...)
	}
	return startStream(ctx, client, model, messages, tools, allocation, effort, opts...)
}

type target struct {
	client  *parallelworks.Client
	model   string
	prefix  string
	headers map[string]string
}

// NotSignedInError is an ACTIVATE model asked of a process with no platform sign-in, which no retry can fix.
type NotSignedInError struct{ host string }

func (e *NotSignedInError) Error() string {
	platform := "ACTIVATE"
	if e.host != "" {
		platform += " at " + e.host
	}
	return fmt.Sprintf("not signed in to %s: run /auth in this session, or `%s auth` on this machine, then try again", platform, host.Current().ProgramName())
}

func resolveTarget(client *parallelworks.Client, model, allocation string) (target, error) {
	if !IsModel(model) {
		if client == nil || client.PlatformHost() == "" {
			_, platformHost := host.Current().Selected()
			return target{}, &NotSignedInError{host: platformHost}
		}
		return target{client: client, model: model, prefix: "/api/openai/v1", headers: requestHeaders(allocation)}, nil
	}
	endpointClient, id, err := Resolve(model)
	if err != nil {
		return target{}, err
	}
	return target{client: endpointClient, model: id}, nil
}

func requestHeaders(allocation string) map[string]string {
	headers := map[string]string{
		"User-Agent": host.Current().UserAgent(),
	}
	if allocation != "" {
		headers["X-Allocation"] = allocation
	}
	return headers
}
