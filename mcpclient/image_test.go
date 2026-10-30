package mcpclient

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestExecuteContentPreservesMCPImages(t *testing.T) {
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
	text, images, err := tool.ExecuteContent(ctx, nil)
	require.NoError(t, err)
	require.Equal(t, "Rendered", text)
	require.Len(t, images, 1)
	require.Equal(t, "image/png", images[0].Mime)
	require.Equal(t, data, images[0].Data)
}
