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
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/core/cmd/cli/internal/env"
)

type permissionHost struct {
	url    string
	token  string
	server *http.Server
	ready  atomic.Bool
	ctx    context.Context
	cancel context.CancelFunc
}

func newPermissionHost(ctx context.Context, authorize func(context.Context, ToolRequest) (Decision, error), tools ...Tool) (*permissionHost, error) {
	return newSessionPermissionHost(ctx, authorize, nil, tools...)
}

func newSessionPermissionHost(ctx context.Context, authorize func(context.Context, ToolRequest) (Decision, error), started func(string, string), tools ...Tool) (*permissionHost, error) {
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
	h := &permissionHost{url: "http://" + listener.Addr().String(), token: hex.EncodeToString(key), ctx: hostCtx, cancel: cancel}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Event          string          `json:"hook_event_name"`
			Name           string          `json:"tool_name"`
			Input          json.RawMessage `json:"tool_input"`
			ID             string          `json:"tool_use_id"`
			SessionID      string          `json:"session_id"`
			TranscriptPath string          `json:"transcript_path"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&input); err != nil {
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
		if input.Event != "PreToolUse" || !h.ready.Load() {
			http.Error(w, "permission host is not ready", http.StatusConflict)
			return
		}
		decision, err := authorize(hostCtx, ToolRequest{Name: input.Name, Input: input.Input, ID: input.ID})
		if err != nil {
			decision = Decision{Behavior: "deny", Message: err.Error()}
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
		srv.AddTool(&mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.Parameters}, func(_ context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if !h.ready.Load() {
				return nil, errors.New("permission host is not ready")
			}
			text, err := tool.Execute(hostCtx, request.Params.Arguments)
			if err != nil {
				return nil, err
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
		})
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
	data, err := io.ReadAll(io.LimitReader(input, (4<<20)+1))
	if err != nil {
		return err
	}
	if len(data) > 4<<20 {
		return errors.New("Claude hook input is too large")
	}
	var hook struct {
		Event string `json:"hook_event_name"`
	}
	if err := json.Unmarshal(data, &hook); err != nil {
		return err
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
	response, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil {
		return err
	}
	if len(response) > 4<<20 {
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
