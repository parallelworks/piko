package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

type controlError struct{ method, message string }

func (e *controlError) Error() string { return fmt.Sprintf("Claude Code %s: %s", e.method, e.message) }

// metadataTimeout leaves out the sign-in check ahead of the query, which has its own limit and can run twice: cut short, it couldn't say that the account is signed out.
var metadataTimeout = 25 * time.Second

func metadataRequest(ctx context.Context, cfg Config, query map[string]any) (json.RawMessage, error) {
	if cfg.Binary == "" {
		cfg.Binary = "claude"
	}
	if err := CheckSubscription(ctx, cfg); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	workspace, err := privateDir("metadata-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(workspace)
	cfg.Workspace = workspace
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--setting-sources", "", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`, "--tools", "", "--disable-slash-commands", "--no-session-persistence", "--settings", `{"disableAllHooks":true,"disableClaudeAiConnectors":true,"syncClaudeAiPlugins":false,"autoMemoryEnabled":false}`}
	if cfg.Model != "" && cfg.Model != "default" {
		args = append(args, "--model", cfg.Model)
	}
	cmd, err := command(ctx, cfg, args...)
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	defer stdin.Close()
	var diagnostics diagnosticBuffer
	cmd.Stderr = &diagnostics
	stdout, waited, err := startCommand(cmd)
	if err != nil {
		return nil, fmt.Errorf("start Claude metadata query: %w", err)
	}
	defer stdout.Close()
	finish := sync.OnceFunc(func() {
		cancel()
		<-waited //nolint:errcheck // Cancellation can produce a nonzero exit; only wait for cleanup.
	})
	defer finish()
	requestID, method := "pw-metadata-initialize", "initialize"
	send := func(request map[string]any) error {
		return json.NewEncoder(stdin).Encode(map[string]any{"type": "control_request", "request_id": requestID, "request": request})
	}
	if err := send(map[string]any{"subtype": method, "hooks": map[string]any{}}); err != nil {
		return nil, fmt.Errorf("initialize Claude metadata query: %w", err)
	}
	scanner := scanEvents(stdout)
	for scanner.Scan() {
		var frame struct {
			Type     string `json:"type"`
			Response struct {
				RequestID string          `json:"request_id"`
				Subtype   string          `json:"subtype"`
				Error     string          `json:"error"`
				Response  json.RawMessage `json:"response"`
			} `json:"response"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
			return nil, fmt.Errorf("decode Claude metadata query: %w", err)
		}
		if frame.Type != "control_response" || frame.Response.RequestID != requestID {
			continue
		}
		if frame.Response.Subtype != "success" {
			if frame.Response.Error == "" {
				frame.Response.Error = "unsupported metadata response: " + frame.Response.Subtype
			}
			return nil, &controlError{method, frame.Response.Error}
		}
		if query != nil && method == "initialize" {
			requestID, method = "pw-metadata-query", query["subtype"].(string)
			if err := send(query); err != nil {
				return nil, fmt.Errorf("query Claude metadata: %w", err)
			}
			continue
		}
		return frame.Response.Response, nil
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, classedError{err, ErrTimedOut}
		}
		return nil, err
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read Claude metadata: %w", err)
	}
	finish()
	return nil, fmt.Errorf("Claude Code exited without a %s response: %s", method, strings.TrimSpace(diagnostics.String()))
}
