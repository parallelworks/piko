package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/piko/internal/bridgetool"
	"github.com/parallelworks/piko/internal/env"
)

type permissionHost struct {
	url         string
	token       string
	host        *bridgetool.Host
	ready       atomic.Bool
	ctx         context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
	receipts    map[string]*toolReceipt
	boundaryErr error
	deferred    sync.WaitGroup
}

const maxHookBytes = 64 << 20

type toolReceipt struct {
	request   ToolRequest
	input     []byte
	execution json.RawMessage
	once      sync.Once
	done      chan struct{}
	result    ToolResult
	err       error
	deferred  atomic.Bool
}

func newPermissionHost(ctx context.Context, authorize func(context.Context, ToolRequest) (Decision, error), tools ...Tool) (*permissionHost, error) {
	return newSessionPermissionHost(ctx, authorize, nil, nil, nil, tools...)
}

func newSessionPermissionHost(ctx context.Context, authorize func(context.Context, ToolRequest) (Decision, error), started func(string, string), boundary func(context.Context, BoundaryRequest) (Decision, error), live *liveInput, tools ...Tool) (*permissionHost, error) {
	for _, tool := range tools {
		if tool.Deferred && boundary == nil {
			return nil, fmt.Errorf("deferred PW tool %q requires a batch boundary", tool.Name)
		}
	}
	hostCtx, cancel := context.WithCancel(ctx)
	h := &permissionHost{ctx: hostCtx, cancel: cancel, receipts: map[string]*toolReceipt{}}
	registered := make(map[string]Tool, len(tools))
	for _, tool := range tools {
		wire := ToolName(tool.Name)
		if _, duplicate := registered[wire]; duplicate {
			cancel()
			return nil, fmt.Errorf("PW tool %q has a duplicate Claude tool name", tool.Name)
		}
		registered[wire] = tool
	}
	canonicalRequest := func(request ToolRequest) ToolRequest {
		if tool, found := registered[request.Name]; found {
			request.Name = ToolPrefix + tool.Name
		}
		return request
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Event                string          `json:"hook_event_name"`
			Name                 string          `json:"tool_name"`
			Input                json.RawMessage `json:"tool_input"`
			ID                   string          `json:"tool_use_id"`
			SessionID            string          `json:"session_id"`
			TranscriptPath       string          `json:"transcript_path"`
			LastAssistantMessage string          `json:"last_assistant_message"`
			Calls                []struct {
				Name  string          `json:"tool_name"`
				ID    string          `json:"tool_use_id"`
				Input json.RawMessage `json:"tool_input"`
			} `json:"tool_calls"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxHookBytes)).Decode(&input); err != nil {
			http.Error(w, "invalid hook input", http.StatusBadRequest)
			return
		}
		if input.Event == "SessionStart" {
			if started != nil {
				started(input.SessionID, input.TranscriptPath)
			}
			h.ready.Store(true)
			writeHookResponse(w, map[string]any{})
			return
		}
		if !h.ready.Load() {
			http.Error(w, "permission host is not ready", http.StatusConflict)
			return
		}
		if boundary != nil && (input.Event == "PostToolBatch" || input.Event == "Stop") {
			request := BoundaryRequest{Event: input.Event, LastAssistantMessage: input.LastAssistantMessage}
			for _, call := range input.Calls {
				request.Calls = append(request.Calls, canonicalRequest(ToolRequest{Name: call.Name, ID: call.ID, Input: call.Input}))
			}
			err := h.joinDeferred(&request)
			if input.Event == "PostToolBatch" && live != nil {
				request.Send = live.Send
			}
			var decision Decision
			if err == nil {
				decision, err = invokeBoundary(hostCtx, boundary, request)
			}
			if request.Deferred {
				decision.Stop = true
			}
			response := map[string]any{}
			if err != nil {
				if hostCtx.Err() == nil {
					h.mu.Lock()
					h.boundaryErr = errors.Join(h.boundaryErr, err)
					h.mu.Unlock()
				}
				decision.Stop, decision.Message = true, err.Error()
				h.cancel()
			}
			if decision.Stop {
				response["continue"] = false
				if decision.Message != "" {
					response["stopReason"] = decision.Message
				}
			}
			if decision.Context != "" {
				response["hookSpecificOutput"] = map[string]string{"hookEventName": input.Event, "additionalContext": decision.Context}
			}
			writeHookResponse(w, response)
			return
		}
		if input.Event == "PostToolUse" || input.Event == "PostToolUseFailure" {
			h.mu.Lock()
			receipt := h.receipts[input.ID]
			h.mu.Unlock()
			response := map[string]any{}
			if receipt != nil && boundary == nil {
				select {
				case <-receipt.done:
					if receipt.result.EndTurn {
						response["continue"] = false
						if receipt.result.EndReason != "" {
							response["stopReason"] = receipt.result.EndReason
						}
					}
				default:
				}
			}
			writeHookResponse(w, response)
			return
		}
		if input.Event != "PreToolUse" {
			http.Error(w, "unsupported hook event", http.StatusBadRequest)
			return
		}
		decision, err := authorize(hostCtx, canonicalRequest(ToolRequest{Name: input.Name, Input: input.Input, ID: input.ID}))
		if err != nil {
			decision = Decision{Behavior: "deny", Message: err.Error()}
		}
		_, available := registered[input.Name]
		if decision.Behavior == "allow" && !decision.Stop && available {
			args := input.Input
			if len(decision.UpdatedInput) > 0 {
				args = decision.UpdatedInput
			}
			execution := args
			if len(decision.ExecutionInput) > 0 {
				execution = decision.ExecutionInput
			}
			if err := h.recordToolInput(ToolRequest{Name: input.Name, Input: args, ID: input.ID}, execution); err != nil {
				decision = Decision{Behavior: "deny", Message: err.Error()}
			}
		}
		permission := "deny"
		if decision.Behavior == "allow" {
			permission = "allow"
		}
		output := map[string]any{"hookEventName": "PreToolUse", "permissionDecision": permission, "permissionDecisionReason": decision.Message}
		if decision.Context != "" {
			output["additionalContext"] = decision.Context
		}
		if permission == "allow" && len(decision.UpdatedInput) > 0 {
			output["updatedInput"] = decision.UpdatedInput
		}
		response := map[string]any{"hookSpecificOutput": output}
		if decision.Stop {
			response["continue"], response["stopReason"] = false, decision.Message
		}
		writeHookResponse(w, response)
	})
	srv := mcp.NewServer(&mcp.Implementation{Name: "pw-code-permissions", Version: "1"}, nil)
	wire := func(tool Tool) string { return strings.TrimPrefix(ToolName(tool.Name), ToolPrefix) }
	if err := bridgetool.Register(srv, tools, wire, func(_ context.Context, tool Tool, request *mcp.CallToolRequest) (ToolResult, error) {
		if !h.ready.Load() {
			return ToolResult{}, errors.New("permission host is not ready")
		}
		id, _ := request.Params.Meta["claudecode/toolUseId"].(string)
		return h.executeTool(tool, id, request.Params.Arguments)
	}); err != nil {
		cancel()
		return nil, err
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "approve", Description: "Ask the session owner to approve a Claude Code tool call"}, func(_ context.Context, _ *mcp.CallToolRequest, input ToolRequest) (*mcp.CallToolResult, any, error) {
		decision, err := authorize(hostCtx, canonicalRequest(input))
		if err != nil {
			decision = Decision{Behavior: "deny", Message: err.Error()}
		}
		if decision.Behavior == "allow" && len(decision.UpdatedInput) == 0 {
			decision.UpdatedInput = input.Input
		}
		data, err := json.Marshal(decision)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}, nil, nil
	})
	mux.Handle("/mcp", bridgetool.Handler(srv))
	host, err := bridgetool.Listen(ctx, mux)
	if err != nil {
		cancel()
		return nil, err
	}
	h.host, h.url, h.token = host, host.URL, host.Token
	return h, nil
}

// writeHookResponse answers once the whole response encodes, since an empty 2xx leaves Claude Code without PW's decision.
func writeHookResponse(w http.ResponseWriter, response any) {
	data, err := json.Marshal(response)
	if err != nil {
		http.Error(w, "encode hook response", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func invokeBoundary(ctx context.Context, boundary func(context.Context, BoundaryRequest) (Decision, error), request BoundaryRequest) (decision Decision, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("PW boundary panicked: %v", recovered)
		}
	}()
	return boundary(ctx, request)
}

func (h *permissionHost) recordTool(request ToolRequest) error {
	return h.recordToolInput(request, request.Input)
}

func (h *permissionHost) recordToolInput(request ToolRequest, execution json.RawMessage) error {
	if request.ID == "" {
		return errors.New("Claude Code omitted the tool call ID; update Claude Code")
	}
	input, err := bridgetool.CanonicalInput(request.Input)
	if err != nil {
		return err
	}
	if _, err := bridgetool.CanonicalInput(execution); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if previous := h.receipts[request.ID]; previous != nil {
		if previous.request.Name != request.Name || !bytes.Equal(previous.input, input) || !bridgetool.InputsEqual(previous.execution, execution) {
			return errors.New("Claude Code reused a tool call ID with different inputs")
		}
		return nil
	}
	h.receipts[request.ID] = &toolReceipt{request: request, input: input, execution: append(json.RawMessage(nil), execution...), done: make(chan struct{})}
	return nil
}

func (h *permissionHost) executeTool(tool Tool, id string, args json.RawMessage) (ToolResult, error) {
	if id == "" {
		return ToolResult{}, errors.New("Claude Code omitted MCP tool-call metadata; update Claude Code")
	}
	h.mu.Lock()
	receipt := h.receipts[id]
	h.mu.Unlock()
	if receipt == nil || receipt.request.Name != ToolName(tool.Name) {
		return ToolResult{}, errors.New("Claude tool call has no matching permission hook")
	}
	input, err := bridgetool.CanonicalInput(args)
	if err != nil || !bytes.Equal(receipt.input, input) {
		return ToolResult{}, errors.New("Claude tool input differs from its permission hook")
	}
	receipt.once.Do(func() {
		execute := func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					receipt.err = fmt.Errorf("PW tool panicked: %v", recovered)
				}
				close(receipt.done)
			}()
			if err := h.ctx.Err(); err != nil {
				receipt.err = err
				return
			}
			request := receipt.request
			request.Name = ToolPrefix + tool.Name
			request.RuntimeInput = request.Input
			request.Input = receipt.execution
			receipt.result, receipt.err = tool.Execute(h.ctx, request)
		}
		if tool.Deferred {
			receipt.deferred.Store(true)
			h.deferred.Go(execute)
			return
		}
		execute()
	})
	if receipt.deferred.Load() {
		return ToolResult{Text: DeferredToolResult}, nil
	}
	return receipt.result, receipt.err
}

func (h *permissionHost) joinDeferred(request *BoundaryRequest) error {
	for _, call := range request.Calls {
		h.mu.Lock()
		receipt := h.receipts[call.ID]
		h.mu.Unlock()
		if receipt == nil || !receipt.deferred.Load() {
			continue
		}
		request.Deferred = true
		select {
		case <-receipt.done:
			if receipt.err != nil {
				return receipt.err
			}
		case <-h.ctx.Done():
			return h.ctx.Err()
		}
	}
	return nil
}

func (h *permissionHost) close() {
	h.cancel()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(h.ctx), 5*time.Second)
	defer cancel()
	h.host.Shutdown(ctx)
	// A run can end before its batch boundary, and deferred work still reports its outcome to the caller.
	h.deferred.Wait()
}

// hookToken is the token the session's host takes, from its file or, for a Claude Code an older pw started, the environment.
func hookToken() string {
	if path := env.ClaudeHookTokenFile(); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(data))
	}
	return env.ClaudeHookToken()
}

// ForwardHook fails with exit code 2 at its caller so a lost host blocks the tool.
func ForwardHook(ctx context.Context, input io.Reader, output io.Writer) error {
	endpoint, token := env.ClaudeHookURL(), hookToken()
	if endpoint == "" || token == "" {
		return errors.New("Claude permission host is unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(input, maxHookBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxHookBytes {
		return errors.New("Claude hook input is too large")
	}
	var hook struct {
		Event string `json:"hook_event_name"`
		ID    string `json:"tool_use_id"`
		Calls []struct {
			Name  string          `json:"tool_name"`
			ID    string          `json:"tool_use_id"`
			Input json.RawMessage `json:"tool_input"`
		} `json:"tool_calls"`
	}
	if err := json.Unmarshal(data, &hook); err != nil {
		return err
	}
	// The host needs only the calls' identities, and a tool response with an image can exceed its request limit.
	switch hook.Event {
	case "PostToolUse", "PostToolUseFailure":
		if data, err = json.Marshal(map[string]string{"hook_event_name": hook.Event, "tool_use_id": hook.ID}); err != nil {
			return err
		}
	case "PostToolBatch":
		if data, err = json.Marshal(map[string]any{"hook_event_name": hook.Event, "tool_calls": hook.Calls}); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Claude permission host returned %d", resp.StatusCode)
	}
	response, err := io.ReadAll(io.LimitReader(resp.Body, maxHookBytes+1))
	if err != nil {
		return err
	}
	if len(response) > maxHookBytes {
		return errors.New("Claude permission response is too large")
	}
	var decision struct {
		Output struct {
			Decision string `json:"permissionDecision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(response, &decision); err != nil {
		return err
	}
	if hook.Event == "PreToolUse" && decision.Output.Decision != "allow" && decision.Output.Decision != "deny" {
		return errors.New("Claude permission host returned no decision")
	}
	_, err = output.Write(response)
	return err
}
