package mcpclient

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestExecuteResultPreservesMCPImages(t *testing.T) {
	ctx := t.Context()
	server := mcp.NewServer(&mcp.Implementation{Name: "images", Version: "1"}, nil)
	data := []byte("image bytes")
	mcp.AddTool(server, &mcp.Tool{Name: "render"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{
			&mcp.TextContent{Text: "Rendered"},
			&mcp.ImageContent{Data: data, MIMEType: "image/png"},
		}}, struct{}{}, nil
	})
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = clientSession.Close() })
	tool := &mcpTool{session: clientSession, server: "images", toolName: "render"}
	result, err := tool.ExecuteResult(ctx, nil)
	require.NoError(t, err)
	require.Equal(t, "Rendered", result.Text)
	require.Equal(t, [][]byte{data}, result.Images)
}

func TestExecuteResultDoesNotRepeatStructuredContentAlreadyInText(t *testing.T) {
	ctx := t.Context()
	server := mcp.NewServer(&mcp.Implementation{Name: "structured", Version: "1"}, nil)
	text := "{\n  \"name\": \"entry\",\n  \"id\": 7\n}"
	server.AddTool(&mcp.Tool{Name: "lookup", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, StructuredContent: map[string]any{"id": 7, "name": "entry"}}, nil
	})
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	clientSession, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = clientSession.Close() })
	result, err := (&mcpTool{session: clientSession, server: "structured", toolName: "lookup"}).ExecuteResult(ctx, nil)
	require.NoError(t, err)
	require.Equal(t, text, result.Text)
}
