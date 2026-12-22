package antigravity

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parallelworks/piko/internal/bridgetool"
)

// functionLimit is the longest function name Gemini takes.
const functionLimit = 64

// FunctionName is the name agy gives the function that calls piko's tool name.
func FunctionName(name string) string {
	return bridgetool.WireName(ToolPrefix, name, functionLimit)
}

// ToolHost serves piko's tools to one agy process on loopback.
type ToolHost struct {
	// ctx is the context ServeTools took, which shutting the server down keeps the values of.
	ctx   context.Context
	host  *bridgetool.Host
	tools []string
	names map[string]string
}

func ServeTools(ctx context.Context, tools []bridgetool.Tool) (*ToolHost, error) {
	server := mcp.NewServer(&mcp.Implementation{Name: "piko", Version: "1"}, nil)
	t := &ToolHost{ctx: ctx, names: map[string]string{}}
	wire := func(tool bridgetool.Tool) string { return strings.TrimPrefix(FunctionName(tool.Name), ToolPrefix) }
	err := bridgetool.Register(server, tools, wire, func(ctx context.Context, tool bridgetool.Tool, request *mcp.CallToolRequest) (bridgetool.Result, error) {
		return tool.Execute(ctx, bridgetool.Request{Name: tool.Name, Input: request.Params.Arguments})
	})
	if err != nil {
		return nil, err
	}
	for _, tool := range tools {
		t.tools = append(t.tools, wire(tool))
		t.names[FunctionName(tool.Name)] = tool.Name
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", bridgetool.Handler(server))
	if t.host, err = bridgetool.Listen(ctx, mux); err != nil {
		return nil, err
	}
	return t, nil
}

// Server is how agy's MCP configuration reaches the host.
func (t *ToolHost) Server() *Server {
	return &Server{URL: t.host.URL + "/mcp", Token: t.host.Token, Tools: t.tools}
}

// Tool names piko's tool behind one of agy's functions.
func (t *ToolHost) Tool(function string) (string, bool) {
	name, ok := t.names[function]
	return name, ok
}

func (t *ToolHost) Close() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.ctx), 5*time.Second)
	defer cancel()
	t.host.Shutdown(ctx)
}
