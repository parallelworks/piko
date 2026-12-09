// Package mcpclient lets pw code act as an MCP client: it connects to external
// MCP servers, discovers their tools, and adapts them to the agent's tool
// registry. It deliberately avoids importing package code to stay cycle-free.
package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

// Tool mirrors the method set of package code's ToolImpl so the returned
// wrappers satisfy that interface without an import cycle.
type Tool interface {
	Name() string
	Description() string
	Parameters() map[string]any
	Execute(ctx context.Context, args json.RawMessage) (string, error)
}

type Result struct {
	Text    string
	Images  [][]byte
	IsError bool
}

// mcpTool adapts one tool on a connected MCP server. The session is shared and
// stays open for the agent's lifetime.
type mcpTool struct {
	session  *mcp.ClientSession
	server   string // mcpServers config key
	toolName string // server-side tool name
	desc     string
	schema   map[string]any
	readOnly bool // the server's readOnlyHint
}

// Name namespaces the tool as mcp__<server>__<tool> for both the LLM and the allowlist.
func (t *mcpTool) Name() string {
	return permissions.MCPToolPrefix + t.server + "__" + t.toolName
}

// ConcurrencySafe lets a tool its server marks read-only run alongside other read-only calls, as Claude Code and Codex do.
func (t *mcpTool) ConcurrencySafe() bool { return t.readOnly }

func (t *mcpTool) Description() string { return t.desc }

func (t *mcpTool) Parameters() map[string]any {
	if t.schema != nil {
		return t.schema
	}
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func (t *mcpTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	result, err := t.executeResult(ctx, args, false)
	return result.Text, err
}

func (t *mcpTool) ExecuteResult(ctx context.Context, args json.RawMessage) (Result, error) {
	return t.executeResult(ctx, args, true)
}

func (t *mcpTool) executeResult(ctx context.Context, args json.RawMessage, rich bool) (Result, error) {
	var argMap map[string]any
	if len(args) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(args))
		decoder.UseNumber()
		if err := decoder.Decode(&argMap); err != nil {
			return Result{}, fmt.Errorf("parse arguments: %w", err)
		}
		if !json.Valid(args) {
			return Result{}, errors.New("parse arguments: expected one JSON object")
		}
	}
	res, err := t.session.CallTool(ctx, &mcp.CallToolParams{Name: t.toolName, Arguments: argMap})
	if err != nil {
		return Result{}, fmt.Errorf("call %s: %w", t.Name(), err)
	}

	var b strings.Builder
	result := Result{IsError: res.IsError}
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			b.WriteString(c.Text)
		case *mcp.ImageContent:
			if !rich {
				continue
			}
			result.Images = append(result.Images, c.Data)
		case *mcp.EmbeddedResource:
			if !rich {
				continue
			}
			if c.Resource != nil {
				if strings.HasPrefix(c.Resource.MIMEType, "image/") && len(c.Resource.Blob) > 0 {
					result.Images = append(result.Images, c.Resource.Blob)
				} else {
					fmt.Fprintf(&b, "\nResource %s (%s):\n%s", c.Resource.URI, c.Resource.MIMEType, c.Resource.Text)
				}
			}
		case *mcp.ResourceLink:
			if !rich {
				continue
			}
			fmt.Fprintf(&b, "\nResource %s: %s", c.URI, c.Description)
		case *mcp.AudioContent:
			if !rich {
				continue
			}
			fmt.Fprintf(&b, "\nAudio result (%s, %d bytes)", c.MIMEType, len(c.Data))
		}
	}
	if res.StructuredContent != nil && (rich || b.Len() == 0) {
		if raw, e := json.Marshal(res.StructuredContent); e == nil && string(raw) != "{}" && !sameJSON(raw, []byte(b.String())) {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.Write(raw)
		}
	}

	// Return the error as text (not a Go error) so the model sees it and can self-correct.
	if res.IsError {
		result.Text = "MCP tool error: " + b.String()
	} else {
		result.Text = b.String()
	}
	return result, nil
}

// sameJSON reports whether two JSON texts encode the same value; servers repeat structured
// content as text in their own key order and spacing.
func sameJSON(left, right []byte) bool {
	var a, b any
	if json.Unmarshal(left, &a) != nil || json.Unmarshal(right, &b) != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

// toSchemaMap normalizes a server's InputSchema (usually map[string]any) into a
// map, round-tripping through JSON for anything else.
func toSchemaMap(s any) map[string]any {
	if m, ok := s.(map[string]any); ok {
		return m
	}
	if s == nil {
		return nil
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}
