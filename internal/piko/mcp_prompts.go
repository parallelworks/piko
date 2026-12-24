package piko

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/parallelworks/piko/internal/mcpclient"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
)

// mcpPromptTimeout bounds one prompts/get call when a prompt command runs.
const mcpPromptTimeout = 30 * time.Second

// MCPPromptCommands returns a palette entry for every prompt on the connected
// MCP servers, named mcp__<server>__<prompt>, sorted by name.
func (a *Agent) MCPPromptCommands() []serverapi.SlashCommand {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	var out []serverapi.SlashCommand
	for server, prompts := range a.mcpPrompts {
		for _, p := range prompts {
			// The name is the dispatch key: one a misbehaving server laces with
			// control bytes could never dispatch, so skip it instead of
			// rendering its escapes in the palette.
			if textutil.SanitizeMetadata(p.Name) != p.Name || strings.ContainsAny(p.Name, " \t") {
				continue
			}
			name := "mcp__" + server + "__" + p.Name
			var usage strings.Builder
			usage.WriteString("/" + name)
			for _, arg := range p.Arguments {
				if arg.Required {
					usage.WriteString(" <" + textutil.SanitizeMetadata(arg.Name) + ">")
				} else {
					usage.WriteString(" [" + textutil.SanitizeMetadata(arg.Name) + "]")
				}
			}
			// Server-supplied text is untrusted terminal-facing metadata.
			desc := textutil.SanitizeMetadata(p.Description)
			if desc == "" {
				desc = "MCP prompt from " + server
			}
			out = append(out, serverapi.SlashCommand{Name: name, Usage: usage.String(), Description: desc})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ResolveMCPPrompt renders the MCP prompt behind /mcp__<server>__<prompt> with
// space-separated args into prompt text. Blocking — call from a command goroutine.
func (a *Agent) ResolveMCPPrompt(ctx context.Context, name, args string) (string, error) {
	prompt, ok := a.findMCPPrompt(name)
	if !ok {
		return "", invalid(problems.CommandUnknown, "unknown MCP prompt /%s (run /mcp to inspect connected servers)", name)
	}
	argMap, err := mapPromptArgs(prompt.Arguments, splitPromptArgs(args))
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, mcpPromptTimeout)
	defer cancel()
	text, err := prompt.Get(ctx, argMap)
	if errors.Is(err, context.DeadlineExceeded) {
		return "", problems.MCPPromptFailed.Newf("/%s timed out on its MCP server", name).WithCause(err)
	}
	if err != nil {
		return "", problems.MCPPromptFailed.Newf("/%s failed on its MCP server; check it with /mcp", name).WithCause(err)
	}
	if strings.TrimSpace(text) == "" {
		return "", problems.MCPPromptFailed.Newf("/%s returned an empty prompt", name)
	}
	return text, nil
}

func (a *Agent) findMCPPrompt(name string) (mcpclient.Prompt, bool) {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	for server, prompts := range a.mcpPrompts {
		prefix := "mcp__" + server + "__"
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		pname := strings.TrimPrefix(name, prefix)
		for _, p := range prompts {
			if p.Name == pname {
				return p, true
			}
		}
	}
	return mcpclient.Prompt{}, false
}

// splitPromptArgs splits space-separated prompt arguments, honoring single and
// double quotes so multi-word values stay one argument.
func splitPromptArgs(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	pending := false // an argument is being built (handles empty quoted args)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
		case c == '"' || c == '\'':
			quote = c
			pending = true
		case c == ' ' || c == '\t':
			if pending {
				out = append(out, cur.String())
				cur.Reset()
				pending = false
			}
		default:
			cur.WriteByte(c)
			pending = true
		}
	}
	if pending {
		out = append(out, cur.String())
	}
	return out
}

// mapPromptArgs assigns positional values to the declared arguments in order.
// Overflow words fold into the last declared argument so an unquoted trailing
// phrase still lands in one value.
func mapPromptArgs(declared []mcpclient.PromptArgument, values []string) (map[string]string, error) {
	if len(declared) == 0 {
		if len(values) > 0 {
			return nil, invalid(problems.ArgumentsInvalid, "this prompt takes no arguments")
		}
		return nil, nil
	}
	out := map[string]string{}
	for i, v := range values {
		if i < len(declared) {
			out[declared[i].Name] = v
		} else {
			out[declared[len(declared)-1].Name] += " " + v
		}
	}
	for _, d := range declared {
		// Presence check, not emptiness: an explicitly passed "" is a valid value.
		if _, ok := out[d.Name]; d.Required && !ok {
			return nil, invalid(problems.ArgumentsInvalid, "missing required argument <%s>", d.Name)
		}
	}
	return out, nil
}
