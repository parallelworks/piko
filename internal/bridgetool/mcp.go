package bridgetool

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Register adds tools to server, each under the name wire gives it; call runs one.
func Register(server *mcp.Server, tools []Tool, wire func(Tool) string, call func(context.Context, Tool, *mcp.CallToolRequest) (Result, error)) error {
	for _, tool := range tools {
		parameters, err := Parameters(tool)
		if err != nil {
			return err
		}
		name := wire(tool)
		description := tool.Description
		if name != tool.Name {
			description += fmt.Sprintf("\nPW tool name: %q", tool.Name)
		}
		var annotations *mcp.ToolAnnotations
		if tool.ReadOnly {
			annotations = &mcp.ToolAnnotations{ReadOnlyHint: true}
		}
		err = addTool(server, &mcp.Tool{Name: name, Description: description, InputSchema: parameters, Annotations: annotations}, func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			result, err := call(ctx, tool, request)
			if err != nil {
				return nil, err
			}
			content := []mcp.Content{&mcp.TextContent{Text: result.Text}}
			for _, image := range result.Images {
				content = append(content, &mcp.ImageContent{Data: image.Data, MIMEType: image.MIME})
			}
			return &mcp.CallToolResult{Content: content, IsError: result.IsError}, nil
		})
		if err != nil {
			return fmt.Errorf("register PW tool %q: %w", tool.Name, err)
		}
	}
	return nil
}

func addTool(server *mcp.Server, tool *mcp.Tool, handler mcp.ToolHandler) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("%v", recovered)
		}
	}()
	server.AddTool(tool, handler)
	return nil
}

// Handler serves server over streamable HTTP.
func Handler(server *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
}

// Host serves on a loopback port only to callers that present its bearer token.
type Host struct {
	URL    string
	Token  string
	server *http.Server
}

func Listen(ctx context.Context, handler http.Handler) (*Host, error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err = rand.Read(key); err != nil {
		_ = listener.Close()
		return nil, err
	}
	h := &Host{URL: "http://" + listener.Addr().String(), Token: hex.EncodeToString(key)}
	h.server = &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+h.Token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})}
	go func() { _ = h.server.Serve(listener) }()
	return h, nil
}

func (h *Host) Shutdown(ctx context.Context) {
	if err := h.server.Shutdown(ctx); err != nil {
		_ = h.server.Close()
	}
}

// BypassProxy keeps requests to host off any proxy environment names, which would otherwise carry a loopback host's token through it.
func BypassProxy(environment []string, host string) []string {
	exclusions := []string{}
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		value := ""
		for _, entry := range environment {
			if existing, found := strings.CutPrefix(entry, name+"="); found {
				value = existing
			}
		}
		if value != "" && !slices.Contains(exclusions, value) {
			exclusions = append(exclusions, value)
		}
	}
	merged := strings.Join(append(exclusions, host), ",")
	return append(environment, "NO_PROXY="+merged, "no_proxy="+merged)
}
