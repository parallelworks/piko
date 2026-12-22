// Package antigravity runs Google's Antigravity CLI (agy) as a session's agent loop over the Agent Client Protocol, with the session's own folder, system prompt and tools.
package antigravity

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/piko/internal/atomicfile"
)

// Home is a session's own Antigravity folder, which agy reads in place of ~/.gemini: its agent, MCP servers and permission rules are piko's, so the user's own agy customizations, and a repository's, stay out of the session.
type Home string

const (
	agentName  = "piko"
	serverName = "pw"
	// ToolPrefix is how agy names the tools of piko's MCP server when it registers them eagerly.
	ToolPrefix = "mcp_" + serverName + "_"
)

// Workspace is the empty folder agy starts in, so no repository's hooks, MCP servers or agents load; piko's tools work in the session's real workspace.
func (h Home) Workspace() string { return filepath.Join(string(h), "workspace") }

func (h Home) cliDir() string { return filepath.Join(string(h), "antigravity-cli") }

// Server is how agy reaches piko's tools.
type Server struct {
	URL   string
	Token string
	// Tools are the server's tool names, which agy registers as functions of their own rather than behind its MCP lookup tool.
	Tools []string
}

// Prepare writes what agy reads when it starts a session: the agent whose system prompt is piko's, the MCP server with piko's tools, and rules that let those tools run without agy asking, as piko decides on each call.
func (h Home) Prepare(systemPrompt string, server *Server) error {
	for _, dir := range []string{h.Workspace(), filepath.Join(string(h), "config", "agents"), h.cliDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	agent := "---\nname: " + agentName + "\ndescription: Runs a piko session, with piko's system prompt and tools.\nexcludeDefaultComponents: true\nmainAgent: true\nsubagent: false\n---\n\n" + strings.TrimSpace(systemPrompt) + "\n"
	if err := atomicfile.WriteFile(filepath.Join(string(h), "config", "agents", agentName+".md"), []byte(agent), 0o600); err != nil {
		return err
	}
	servers := map[string]any{}
	if server != nil {
		tools := map[string]any{}
		for _, name := range server.Tools {
			tools[name] = map[string]bool{"eager": true}
		}
		// A tool call waits on the session's owner for approval, and a subagent's runs as long as its task.
		servers[serverName] = map[string]any{"serverUrl": server.URL, "headers": map[string]string{"Authorization": "Bearer " + server.Token}, "timeoutSeconds": -1, "tools": tools}
	}
	if err := writeJSON(filepath.Join(string(h), "config", "mcp_config.json"), map[string]any{"mcpServers": servers}); err != nil {
		return err
	}
	return writeJSON(filepath.Join(h.cliDir(), "settings.json"), map[string]any{"permissions": map[string]any{
		"allow": []string{"mcp(" + serverName + "/*)"},
		"deny":  []string{"command(*)", "read_file(*)", "write_file(*)", "read_url(*)", "execute_url(*)", "download_url(*)"},
	}})
}

// Forget removes a conversation agy no longer serves, such as a checkpoint piko pruned.
func (h Home) Forget(id string) error {
	if id == "" || strings.ContainsAny(id, `/\`) || id == "." || id == ".." {
		return errors.New("invalid Antigravity conversation ID")
	}
	return errors.Join(
		ignoreMissing(os.Remove(filepath.Join(h.cliDir(), "conversations", id+".db"))),
		os.RemoveAll(filepath.Join(h.cliDir(), "brain", id)),
	)
}

func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, append(data, '\n'), 0o600)
}
