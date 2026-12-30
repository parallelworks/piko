package antigravity

import (
	"context"
	"encoding/json"
	"strings"
	"sync"

	acp "github.com/coder/acp-go-sdk"
)

// client answers what agy asks of piko. piko offers it no files or terminals, since piko's tools reach those through its own checks.
type client struct {
	mu        sync.Mutex
	listeners map[string]func(acp.SessionUpdate)
	// expected are what to run with each prompt's answer, by its request's ID.
	expected map[string]func(acp.PromptResponse, error)
	// ended closes once agy's output ended and all of it is handled.
	ended chan struct{}
	end   func()
}

func newClient() *client {
	ended := make(chan struct{})
	return &client{listeners: map[string]func(acp.SessionUpdate){}, expected: map[string]func(acp.PromptResponse, error){}, ended: ended, end: sync.OnceFunc(func() { close(ended) })}
}

// expect runs arrived with agy's answer to the request id, after every update agy sent before the answer and before any it sent later.
func (c *client) expect(id string, arrived func(acp.PromptResponse, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expected[id] = arrived
}

// expects reports whether id is a prompt's request agy hasn't answered.
func (c *client) expects(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.expected[id] != nil
}

// HandleExtensionMethod takes the notifications output adds.
func (c *client) HandleExtensionMethod(_ context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case answeredMethod:
		return nil, c.answered(params)
	case endedMethod:
		c.end()
		return nil, nil
	}
	return nil, acp.NewMethodNotFound(method)
}

func (c *client) answered(params json.RawMessage) error {
	var answer notice
	if err := json.Unmarshal(params, &answer); err != nil {
		return err
	}
	var resp acp.PromptResponse
	var failed error
	if answer.Error != nil {
		failed = answerError{answer.Error}
	} else if err := json.Unmarshal(answer.Result, &resp); err != nil {
		// The connection fails the request over it.
		return err
	}
	c.mu.Lock()
	arrived := c.expected[string(answer.ID)]
	delete(c.expected, string(answer.ID))
	c.mu.Unlock()
	if arrived != nil {
		arrived(resp, failed)
	}
	return nil
}

func (c *client) listen(id string, update func(acp.SessionUpdate)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if update == nil {
		delete(c.listeners, id)
		return
	}
	c.listeners[id] = update
}

func (c *client) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	c.mu.Lock()
	update := c.listeners[string(n.SessionId)]
	c.mu.Unlock()
	if update != nil {
		update(n.Update)
	}
	return nil
}

// RequestPermission lets piko's own tools run, which piko checks when it runs them, and refuses anything else agy asks to do.
func (c *client) RequestPermission(ctx context.Context, r acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	name, _ := r.ToolCall.Name.Value()
	want := acp.PermissionOptionKindRejectOnce
	if strings.HasPrefix(name, ToolPrefix) {
		want = acp.PermissionOptionKindAllowOnce
	}
	for _, option := range r.Options {
		if option.Kind == want {
			return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(option.OptionId)}, nil
		}
	}
	return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
}

func (c *client) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}

func (c *client) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, acp.NewMethodNotFound(acp.ClientMethodElicitationCreate)
}

func (c *client) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsReadTextFile)
}

func (c *client) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsWriteTextFile)
}

func (c *client) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalCreate)
}

func (c *client) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalKill)
}

func (c *client) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalOutput)
}

func (c *client) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalRelease)
}

func (c *client) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalWaitForExit)
}
