package code

import (
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestMCPServersAndHandler(t *testing.T) {
	a := &Agent{
		mcpStatus: map[string]*serverapi.MCPServer{
			"alpha": {Name: "alpha", Connected: true, Tools: []serverapi.MCPTool{
				{Name: "do_x", FullName: "mcp__alpha__do_x", Description: "does x"},
			}},
			"beta":  {Name: "beta", Err: "dial failed"},
			"gamma": {Name: "gamma"}, // still connecting
		},
	}

	got := a.MCPServers()
	if len(got) != 3 || got[0].Name != "alpha" || got[2].Name != "gamma" {
		t.Fatalf("MCPServers should be sorted and complete, got %+v", got)
	}

	out, err := handleMCP(t.Context(), a, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"✓ alpha", "mcp__alpha__do_x", "✗ beta", "dial failed", "… gamma", "connecting"} {
		if !strings.Contains(out, want) {
			t.Errorf("handleMCP output missing %q:\n%s", want, out)
		}
	}

	if out, _ := handleMCP(t.Context(), &Agent{}, ""); !strings.Contains(out, "No MCP servers") {
		t.Errorf("expected no-servers message, got %q", out)
	}
}
