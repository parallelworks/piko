# MCP support in `pw code`

`pw code` can act as an [MCP](https://modelcontextprotocol.io) client: it connects to external
MCP servers at startup, discovers their tools, and offers them to the agent alongside the built-in
tools. It works with any MCP server — the Python and Go examples below are just starting points.

## Configuring servers

`pw code` reads MCP servers from an `mcpServers` map — the same shape as Claude Desktop /
Claude Code, so existing server configs paste in unchanged.

### Which file wins

The map comes from **one file only: the highest-priority file that defines a non-empty
`mcpServers`, and its map is used in full.** Files are *not* merged server-by-server — a
higher-priority file replaces the whole map below it rather than adding to it. From highest to
lowest priority:

1. `<repository>/.agents/settings.local.json` — local, git-ignored, shared by the repository's worktrees
2. `<workspace>/.agents/settings.json` — project
3. `<workspace>/.mcp.json` — project, the cross-tool standard MCP file
4. `~/.config/pw/code.json` — global

So any `mcpServers` in `.mcp.json` shadows the global servers entirely — to keep both, define them
together in the higher-priority file. A file with no `mcpServers` key (or an empty one) is skipped,
so the next file down applies.

Project files resolve under `<workspace>/.agents/`. `.mcp.json` carries only the `mcpServers`
map; the `settings.json` files may also hold other `pw code` settings. All use the same
top-level shape:

```json
{
  "mcpServers": {
    "example": {
      "type": "stdio",
      "command": "python",
      "args": ["/absolute/path/to/server.py"]
    }
  }
}
```

The `type` field (`"stdio"`, `"http"`, or `"sse"`) is optional and matches the Claude config format,
so existing configs paste in unchanged. When omitted, the transport is inferred: stdio if `command`
is set, HTTP if `url` is set.

### stdio servers

`command` + `args` spawn a local process and talk to it over stdin/stdout. Optional `env` adds
environment variables (`${VAR}` is expanded from the current environment):

```json
{ "mcpServers": { "local": { "command": "uvx", "args": ["some-mcp-server"], "env": { "API_KEY": "${MY_KEY}" } } } }
```

The server must keep stdout clean for the protocol — **log to stderr only**. Its stderr is not shown
in `pw code`; to debug a server, run it standalone.

### Remote HTTP servers

Set `url` instead of `command` to connect over streamable HTTP (`"type": "http"`) or legacy SSE
(`"type": "sse"`). Optional `headers` are sent on every request (`${VAR}` expanded), which is the
place for auth tokens:

```json
{ "mcpServers": { "remote": { "type": "http", "url": "https://mcp.example.com/mcp", "headers": { "Authorization": "Bearer ${TOKEN}" } } } }
```

## Tool naming and permissions

Each discovered tool is exposed to the model as `mcp__<server>__<tool>` — e.g. a server keyed
`example` with a `sample_tool` becomes `mcp__example__sample_tool`. MCP tools **require
confirmation** before each call (like shell commands). To pre-approve one and skip the prompt, pass
it with `--allowedTools`:

```
pw code --allowedTools mcp__example__sample_tool -m <model>
```

An allow rule pre-approves a matching MCP tool in every mode except `plan`, including
`read-only` (remote turns don't use allow rules). Without one, MCP tools are denied in `read-only` and `plan` modes, ask before each
call in `accept-edits`, are answered by the auto-mode reviewer in `auto`, and run without
prompting in `bypass-permissions` mode.

## Prompts as commands

Servers can also expose [prompts](https://modelcontextprotocol.io/docs/concepts/prompts) — reusable
prompt templates. Each discovered prompt becomes a slash command named
`/mcp__<server>__<prompt>`, shown in the command palette (type `/`) with a usage hint built from
the prompt's declared arguments.

Arguments are passed space-separated after the command and map positionally onto the prompt's
declared arguments; quote a value to keep multiple words together. Extra trailing words fold into
the last declared argument.

```
/mcp__github__list_prs
/mcp__github__pr_review 456
/mcp__jira__create_issue "Bug in login flow" high
```

Running the command calls the server's `prompts/get` with those arguments, and the rendered result
runs as a normal agent turn. A missing required argument, an unknown prompt, or a server-side
render failure is reported in the transcript instead.

## Connection behavior

In interactive mode, servers connect **in the background** — startup is never blocked on them. Each
server is announced in the transcript as it resolves (`✓ MCP <server> connected — N tool(s), N prompt(s)`
or `✗ MCP <server> failed: …`), and its tools become callable — and its prompts appear in the
command palette — at that point. A server that fails its
first attempt is **retried with backoff** in the background (so a server that's slow to start, e.g.
an `npx`/`uvx` server downloading packages on first run, still comes online without restarting
`pw code`). The first prompt briefly waits for fast servers to register, so their tools are usually
available immediately; very slow servers light up once they connect.

Run **`/mcp`** in the interactive TUI at any time to see each configured server's status (connected,
connecting, failed, or disabled) and the tools it exposes.

In one-shot mode (`--prompt`), there is only a single turn, so servers connect synchronously before
it runs — otherwise their tools wouldn't be ready in time.

### Connection timeout

Each connect attempt is bounded so a dead server can't hang forever. The timeout is resolved in this
order: a per-server `timeout` in the server's config, then the `MCP_TIMEOUT` environment variable,
then a **30s** default. Both accept a bare number of **milliseconds** (matching the Claude spec) or
a duration string with a unit suffix such as `"60s"` or `"2m"`.

```json
{ "mcpServers": { "slow": { "command": "npx", "args": ["-y", "some-server"], "timeout": 60000 } } }
{ "mcpServers": { "slow": { "command": "npx", "args": ["-y", "some-server"], "timeout": "60s" } } }
```

```
MCP_TIMEOUT=60000 pw code -m <model>   # milliseconds
MCP_TIMEOUT=60s pw code -m <model>     # or a unit suffix
```

---

## Example server — Python

Uses the official [`mcp`](https://pypi.org/project/mcp/) package. Save as `server.py`:

```python
"""Example MCP server for `pw code`.

Exposes one tool, `sample_tool`, and one prompt, `pr_review` — enough to prove
the client/server round-trip end to end. Logs go to stderr; stdout is reserved
for the MCP protocol.
"""

from mcp.server.fastmcp import FastMCP

mcp = FastMCP("pw-code-example")


@mcp.tool()
def sample_tool(name: str = "world") -> str:
    """Return a sample greeting to prove the MCP round-trip works."""
    return f"Hello, {name}! This output came from the example MCP server."


@mcp.prompt()
def pr_review(pr: str, focus: str = "correctness") -> str:
    """Review a pull request."""
    return f"Fetch pull request {pr} and review it, focusing on {focus}. Summarize the risk of merging."


if __name__ == "__main__":
    mcp.run()  # stdio transport
```

The function's parameters become the prompt's arguments (required unless they have a default), the
docstring becomes its description, and the returned string is the rendered prompt. In `pw code`
this appears as `/mcp__example__pr_review <pr> [focus]`:

```
/mcp__example__pr_review 456 security
```

Install and wire it up:

```
pip install mcp
```

```json
{
  "mcpServers": {
    "example": {
      "command": "python",
      "args": ["/absolute/path/to/server.py"]
    }
  }
}
```

---

## Example server — Go

Uses the official [`go-sdk`](https://github.com/modelcontextprotocol/go-sdk). Create a directory
with these two files:

`go.mod`:

```
module mcp-go-example

go 1.23

require github.com/modelcontextprotocol/go-sdk v1.6.1
```

`main.go`:

```go
// Example MCP server for `pw code`, written in Go with the official SDK.
package main

import (
	"context"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type sampleInput struct {
	Name string `json:"name" jsonschema:"name to greet"`
}

type sampleOutput struct {
	Message string `json:"message"`
}

func main() {
	server := mcp.NewServer(&mcp.Implementation{Name: "pw-code-example", Version: "1.0.0"}, nil)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "sample_tool",
		Description: "Return a sample greeting to prove the MCP round-trip works.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in sampleInput) (*mcp.CallToolResult, sampleOutput, error) {
		name := in.Name
		if name == "" {
			name = "world"
		}
		msg := "Hello, " + name + "! This output came from the example Go MCP server."
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: msg}},
		}, sampleOutput{Message: msg}, nil
	})

	server.AddPrompt(&mcp.Prompt{
		Name:        "pr_review",
		Description: "Review a pull request",
		Arguments: []*mcp.PromptArgument{
			{Name: "pr", Description: "pull request number", Required: true},
			{Name: "focus", Description: "review focus (default: correctness)"},
		},
	}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		focus := req.Params.Arguments["focus"]
		if focus == "" {
			focus = "correctness"
		}
		text := "Fetch pull request " + req.Params.Arguments["pr"] + " and review it, focusing on " +
			focus + ". Summarize the risk of merging."
		return &mcp.GetPromptResult{
			Messages: []*mcp.PromptMessage{
				{Role: "user", Content: &mcp.TextContent{Text: text}},
			},
		}, nil
	})

	// stdout is reserved for the MCP protocol; log to stderr only.
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}
```

In `pw code` the prompt appears as `/mcp__example__pr_review <pr> [focus]`. A handler can also do
real work before rendering — see `cmd/dev/mcp/server.go`, where `diagnose_service` embeds a
service's recent logs into the returned prompt.

Build a binary, then point `command` at it (a stdio server should be a built binary, not `go run`,
so build logs never leak into the protocol stream):

```
go mod tidy && go build -o mcp-go-example .
```

```json
{
  "mcpServers": {
    "example": {
      "command": "/absolute/path/to/mcp-go-example"
    }
  }
}
```

---

## Trying it

With either example configured under the `example` key, run:

```
pw code -m <model> --prompt "use the sample tool to greet Ada"
```

The agent calls `mcp__example__sample_tool`, you confirm, and it returns the greeting. Add
`--allowedTools mcp__example__sample_tool` to skip the confirmation prompt.

To try the prompt, start an interactive session and wait for the connect notice
(`✓ MCP example connected — 1 tool(s), 1 prompt(s)`), then run:

```
/mcp__example__pr_review 456 security
```
