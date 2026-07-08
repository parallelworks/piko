package mcpclient

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPromptDiscovery(t *testing.T) {
	_, prompts := startTestServer(t)
	if len(prompts) != 1 {
		t.Fatalf("expected 1 prompt, got %d", len(prompts))
	}
	p := prompts[0]
	if p.Server != "example" || p.Name != "pr_review" || p.Description != "Review a pull request" {
		t.Errorf("unexpected prompt: %+v", p)
	}
	if len(p.Arguments) != 2 || p.Arguments[0].Name != "pr" || !p.Arguments[0].Required || p.Arguments[1].Required {
		t.Errorf("unexpected arguments: %+v", p.Arguments)
	}
}

func TestPromptGet(t *testing.T) {
	_, prompts := startTestServer(t)
	text, err := prompts[0].Get(t.Context(), map[string]string{"pr": "456", "focus": "security"})
	if err != nil {
		t.Fatal(err)
	}
	if text != "Review PR 456 focus=security" {
		t.Errorf("got %q", text)
	}
}

func TestFlattenPromptMessages(t *testing.T) {
	got := flattenPromptMessages([]*mcp.PromptMessage{
		{Role: "user", Content: &mcp.TextContent{Text: "first"}},
		{Role: "assistant", Content: &mcp.TextContent{Text: "second"}},
		{Role: "user", Content: &mcp.ImageContent{}}, // non-text content is skipped
	})
	want := "first\n\n[assistant]\nsecond"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
