package claudecode

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/core/cmd/cli/internal/env"
)

type permissionHost struct {
	url         string
	token       string
	server      *http.Server
	ready       atomic.Bool
	ctx         context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
	receipts    map[string]*toolReceipt
	boundaryErr error
}

const maxHookBytes = 64 << 20

type toolReceipt struct {
	request ToolRequest
	input   []byte
	once    sync.Once
	done    chan struct{}
	result  ToolResult
	err     error
}

func newPermissionHost(ctx context.Context, authorize func(context.Context, ToolRequest) (Decision, error), tools ...Tool) (*permissionHost, error) {
	return newSessionPermissionHost(ctx, authorize, nil, nil, tools...)
}

func newSessionPermissionHost(ctx context.Context, authorize func(context.Context, ToolRequest) (Decision, error), started func(string, string), boundary func(context.Context, BoundaryRequest) (Decision, error), tools ...Tool) (*permissionHost, error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err = rand.Read(key); err != nil {
		_ = listener.Close()
		return nil, err
	}
	hostCtx, cancel := context.WithCancel(ctx)
	h := &permissionHost{url: "http://" + listener.Addr().String(), token: hex.EncodeToString(key), ctx: hostCtx, cancel: cancel, receipts: map[string]*toolReceipt{}}
	registered := make(map[string]bool, len(tools))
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
		w.Header().Set("Content-Type", "application/json")
		if input.Event == "SessionStart" {
			if started != nil {
				started(input.SessionID, input.TranscriptPath)
			}
			h.ready.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{})
			return
		}
		if !h.ready.Load() {
			http.Error(w, "permission host is not ready", http.StatusConflict)
			return
		}
		if boundary != nil && (input.Event == "PostToolBatch" || input.Event == "Stop") {
			request := BoundaryRequest{Event: input.Event, LastAssistantMessage: input.LastAssistantMessage}
			for _, call := range input.Calls {
				request.Calls = append(request.Calls, ToolRequest{Name: call.Name, ID: call.ID, Input: call.Input})
			}
			decision, err := invokeBoundary(hostCtx, boundary, request)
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
			_ = json.NewEncoder(w).Encode(response)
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
			_ = json.NewEncoder(w).Encode(response)
			return
		}
		if input.Event != "PreToolUse" {
			http.Error(w, "unsupported hook event", http.StatusBadRequest)
			return
		}
		decision, err := authorize(hostCtx, ToolRequest{Name: input.Name, Input: input.Input, ID: input.ID})
		if err != nil {
			decision = Decision{Behavior: "deny", Message: err.Error()}
		}
		if decision.Behavior == "allow" && !decision.Stop && registered[input.Name] {
			args := input.Input
			if len(decision.UpdatedInput) > 0 {
				args = decision.UpdatedInput
			}
			if err := h.recordTool(ToolRequest{Name: input.Name, Input: args, ID: input.ID}); err != nil {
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
		_ = json.NewEncoder(w).Encode(response)
	})
	srv := mcp.NewServer(&mcp.Implementation{Name: "pw-code-permissions", Version: "1"}, nil)
	for _, tool := range tools {
		schema, ok := objectSchema(tool.Parameters)
		if !ok {
			continue
		}
		srv.AddTool(&mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: schema}, func(_ context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if !h.ready.Load() {
				return nil, errors.New("permission host is not ready")
			}
			id, _ := request.Params.Meta["claudecode/toolUseId"].(string)
			result, err := h.executeTool(tool, id, request.Params.Arguments)
			if err != nil {
				return nil, err
			}
			content := []mcp.Content{&mcp.TextContent{Text: result.Text}}
			for _, image := range result.Images {
				content = append(content, &mcp.ImageContent{Data: image.Data, MIMEType: image.MIME})
			}
			return &mcp.CallToolResult{Content: content, IsError: result.IsError}, nil
		})
		registered[ToolPrefix+tool.Name] = true
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "approve", Description: "Ask the session owner to approve a Claude Code tool call"}, func(_ context.Context, _ *mcp.CallToolRequest, input ToolRequest) (*mcp.CallToolResult, any, error) {
		decision, err := authorize(hostCtx, input)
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
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true}))
	h.server = &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+h.token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})}
	go func() { _ = h.server.Serve(listener) }()
	return h, nil
}

func invokeBoundary(ctx context.Context, boundary func(context.Context, BoundaryRequest) (Decision, error), request BoundaryRequest) (decision Decision, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("PW boundary panicked: %v", recovered)
		}
	}()
	return boundary(ctx, request)
}

// objectSchema gives a tool schema the object type MCP requires, which external servers often omit. AddTool panics on any other type.
func objectSchema(schema map[string]any) (map[string]any, bool) {
	switch schema["type"] {
	case "object":
		return schema, true
	case nil:
		out := maps.Clone(schema)
		if out == nil {
			out = map[string]any{}
		}
		out["type"] = "object"
		return out, true
	default:
		return nil, false
	}
}

func canonicalInput(input json.RawMessage) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("tool input must contain one JSON value")
	}
	return json.Marshal(value)
}

func (h *permissionHost) recordTool(request ToolRequest) error {
	if request.ID == "" {
		return errors.New("Claude Code omitted the tool call ID; update Claude Code")
	}
	input, err := canonicalInput(request.Input)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if previous := h.receipts[request.ID]; previous != nil {
		if previous.request.Name != request.Name || !bytes.Equal(previous.input, input) {
			return errors.New("Claude Code reused a tool call ID with different inputs")
		}
		return nil
	}
	h.receipts[request.ID] = &toolReceipt{request: request, input: input, done: make(chan struct{})}
	return nil
}

func (h *permissionHost) executeTool(tool Tool, id string, args json.RawMessage) (ToolResult, error) {
	if id == "" {
		return ToolResult{}, errors.New("Claude Code omitted MCP tool-call metadata; update Claude Code")
	}
	h.mu.Lock()
	receipt := h.receipts[id]
	h.mu.Unlock()
	if receipt == nil || receipt.request.Name != ToolPrefix+tool.Name {
		return ToolResult{}, errors.New("Claude tool call has no matching permission hook")
	}
	input, err := canonicalInput(args)
	if err != nil || !bytes.Equal(receipt.input, input) {
		return ToolResult{}, errors.New("Claude tool input differs from its permission hook")
	}
	receipt.once.Do(func() {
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
		receipt.result, receipt.err = tool.Execute(h.ctx, receipt.request)
	})
	return receipt.result, receipt.err
}

func (h *permissionHost) close() {
	h.cancel()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(h.ctx), 5*time.Second)
	defer cancel()
	if err := h.server.Shutdown(ctx); err != nil {
		_ = h.server.Close()
	}
}

// ForwardHook fails with exit code 2 at its caller so a lost host blocks the tool.
func ForwardHook(ctx context.Context, input io.Reader, output io.Writer) error {
	endpoint, token := env.ClaudeHookURL(), env.ClaudeHookToken()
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
