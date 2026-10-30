// Package mcpclient lets pw code act as an MCP client: it connects to external
// MCP servers, discovers their tools, and adapts them to the agent's tool
// registry. It deliberately avoids importing package code to stay cycle-free.
package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// Tool mirrors the method set of package code's ToolImpl so the returned
// wrappers satisfy that interface without an import cycle.
type Tool interface {
	Name() string
	Description() string
	Parameters() map[string]any
	Execute(ctx context.Context, args json.RawMessage) (string, error)
}

// mcpTool adapts one tool on a connected MCP server. The session is shared and
// stays open for the agent's lifetime.
type mcpTool struct {
	session  *mcp.ClientSession
	server   string // mcpServers config key
	toolName string // server-side tool name
	desc     string
	schema   map[string]any
}

// Name namespaces the tool as mcp__<server>__<tool> for both the LLM and the allowlist.
func (t *mcpTool) Name() string {
	return permissions.MCPToolPrefix + t.server + "__" + t.toolName
}

func (t *mcpTool) Description() string { return t.desc }

func (t *mcpTool) Parameters() map[string]any {
	if t.schema != nil {
		return t.schema
	}
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func (t *mcpTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	text, _, err := t.ExecuteContent(ctx, args)
	return text, err
}

func (t *mcpTool) ExecuteContent(ctx context.Context, args json.RawMessage) (string, []serverapi.ImageContent, error) {
	var argMap map[string]any
	if len(args) > 0 {
		if err := json.Unmarshal(args, &argMap); err != nil {
			return "", nil, fmt.Errorf("parse arguments: %w", err)
		}
	}
	res, err := t.session.CallTool(ctx, &mcp.CallToolParams{Name: t.toolName, Arguments: argMap})
	if err != nil {
		return "", nil, fmt.Errorf("call %s: %w", t.Name(), err)
	}

	var b strings.Builder
	var images []serverapi.ImageContent
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			b.WriteString(c.Text)
		case *mcp.ImageContent:
			images = append(images, serverapi.ImageContent{Data: c.Data, Mime: c.MIMEType})
		}
	}
	if b.Len() == 0 && res.StructuredContent != nil {
		if raw, e := json.Marshal(res.StructuredContent); e == nil {
			b.Write(raw)
		}
	}

	// Return the error as text (not a Go error) so the model sees it and can self-correct.
	if res.IsError {
		return "MCP tool error: " + b.String(), nil, nil
	}
	return b.String(), images, nil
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
