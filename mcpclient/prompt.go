package mcpclient

import (
	"context"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Prompt is one prompt template exposed by a connected MCP server, invocable
// as the slash command /mcp__<server>__<name>.
type Prompt struct {
	session *mcp.ClientSession

	Server      string
	Name        string
	Description string
	Arguments   []PromptArgument // in the server's declared order
}

// PromptArgument describes one templating argument a prompt accepts.
type PromptArgument struct {
	Name        string
	Description string
	Required    bool
}

// Get renders the prompt with the given arguments and flattens the returned
// messages into a single prompt text for the agent.
func (p *Prompt) Get(ctx context.Context, args map[string]string) (string, error) {
	res, err := p.session.GetPrompt(ctx, &mcp.GetPromptParams{Name: p.Name, Arguments: args})
	if err != nil {
		return "", err
	}
	return flattenPromptMessages(res.Messages), nil
}

// flattenPromptMessages joins the text of a prompts/get result. Non-user roles
// are labeled so a multi-turn template stays readable as one prompt.
func flattenPromptMessages(msgs []*mcp.PromptMessage) string {
	var b strings.Builder
	for _, m := range msgs {
		var text string
		switch c := m.Content.(type) {
		case *mcp.TextContent:
			text = c.Text
		case *mcp.EmbeddedResource:
			if c.Resource != nil {
				text = c.Resource.Text
			}
		}
		if text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		if m.Role != "" && m.Role != "user" {
			b.WriteString("[" + string(m.Role) + "]\n")
		}
		b.WriteString(text)
	}
	return b.String()
}

// listPrompts discovers a session's prompts; servers without the prompts
// capability yield none rather than an error.
func listPrompts(ctx context.Context, session *mcp.ClientSession, server string) []Prompt {
	list, err := session.ListPrompts(ctx, nil)
	if err != nil || list == nil {
		return nil
	}
	prompts := make([]Prompt, 0, len(list.Prompts))
	for _, p := range list.Prompts {
		args := make([]PromptArgument, 0, len(p.Arguments))
		for _, a := range p.Arguments {
			args = append(args, PromptArgument{Name: a.Name, Description: a.Description, Required: a.Required})
		}
		prompts = append(prompts, Prompt{
			session:     session,
			Server:      server,
			Name:        p.Name,
			Description: p.Description,
			Arguments:   args,
		})
	}
	return prompts
}
