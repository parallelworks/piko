package code

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// ToolImpl is the interface every agent tool must implement.
type ToolImpl interface {
	Name() string
	Description() string
	Parameters() map[string]any // JSON Schema "properties" object
	Execute(ctx context.Context, args json.RawMessage) (string, error)
}

// ToolResult is a tool's output: text the model reads, plus optional images it
// can view. Text-only tools are wrapped by the registry via TextResult; image
// content is populated by image-returning tools (see #16724).
type ToolResult struct {
	Text   string
	Images []tui.ImageAttachment
}

// TextResult wraps a plain-text tool result.
func TextResult(text string) ToolResult { return ToolResult{Text: text} }

// resultTool is an optional interface a tool can implement to return richer
// output (e.g. images) than the text-only Execute. The registry prefers it.
type resultTool interface {
	ExecuteResult(ctx context.Context, args json.RawMessage) (ToolResult, error)
}

// ToolRegistry holds all registered tools and dispatches execution. Tools may
// be added concurrently (e.g. MCP servers connecting in the background), so the
// tools map is guarded by mu.
type ToolRegistry struct {
	mu               sync.RWMutex
	tools            map[string]ToolImpl
	workspace        string
	engine           *permissions.Engine
	confirmDangerous func(command, reason string) (allowed bool, feedback string)
}

// ToolRegistryConfig holds options for creating a tool registry.
type ToolRegistryConfig struct {
	Workspace        string
	Engine           *permissions.Engine
	ConfirmDangerous func(command, reason string) (allowed bool, feedback string)
	AskUser          AskUserFunc
	ExtraTools       []ToolImpl // tools from external sources (e.g. MCP servers)
	AddDirs          []string   // extra directories approved for outside-workspace reads
}

// NewToolRegistry creates a registry with all built-in tools.
func NewToolRegistry(cfg ToolRegistryConfig) *ToolRegistry {
	r := &ToolRegistry{
		tools:            make(map[string]ToolImpl),
		workspace:        cfg.Workspace,
		engine:           cfg.Engine,
		confirmDangerous: cfg.ConfirmDangerous,
	}
	r.register(&BashTool{
		workspace:        cfg.Workspace,
		engine:           cfg.Engine,
		ConfirmDangerous: cfg.ConfirmDangerous,
	})
	r.register(&ReadFileTool{
		workspace:    cfg.Workspace,
		engine:       cfg.Engine,
		confirm:      cfg.ConfirmDangerous,
		approvedDirs: approvedDirSet(cfg.AddDirs),
	})
	r.register(&WriteFileTool{workspace: cfg.Workspace})
	r.register(&EditFileTool{workspace: cfg.Workspace})
	r.register(&GlobTool{workspace: cfg.Workspace})
	r.register(&GrepTool{workspace: cfg.Workspace})
	r.register(&AskUserTool{askUser: cfg.AskUser})
	r.register(&TodoWriteTool{})
	r.register(&WebFetchTool{})
	for _, t := range cfg.ExtraTools {
		r.register(t)
	}
	return r
}

func (r *ToolRegistry) register(t ToolImpl) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tools[t.Name()] = t
}

// AddTools registers tools discovered after construction (e.g. from MCP servers
// that finished connecting in the background). Safe to call concurrently.
func (r *ToolRegistry) AddTools(tools []ToolImpl) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range tools {
		r.tools[t.Name()] = t
	}
}

// RemoveTools unregisters tools by name (e.g. when an MCP server is disabled).
func (r *ToolRegistry) RemoveTools(names []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range names {
		delete(r.tools, n)
	}
}

// approvedDirSet canonicalizes --add-dir entries into the approved-dirs set.
func approvedDirSet(dirs []string) map[string]bool {
	if len(dirs) == 0 {
		return nil
	}
	set := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		abs, err := filepath.Abs(d)
		if err != nil {
			continue
		}
		set[canonicalizePath(abs)] = true
	}
	return set
}

// Definitions returns the tool definitions in OpenAI function-calling format.
func (r *ToolRegistry) Definitions() []parallelworks.Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	defs := make([]parallelworks.Tool, 0, len(r.tools))
	for _, t := range r.tools {
		defs = append(defs, parallelworks.Tool{
			Type: "function",
			Function: parallelworks.Function{
				Name:        t.Name(),
				Description: new(t.Description()),
				Parameters:  t.Parameters(),
			},
		})
	}
	return defs
}

func (r *ToolRegistry) Execute(ctx context.Context, call parallelworks.ToolCall) (ToolResult, error) {
	r.mu.RLock()
	t, ok := r.tools[call.Function.Name]
	r.mu.RUnlock()
	if !ok {
		return TextResult(fmt.Sprintf("Error: unknown tool %q", call.Function.Name)), nil
	}

	args := json.RawMessage(call.Function.Arguments)
	d := r.engine.Decide(call.Function.Name, args)
	if !d.Allow {
		return TextResult(fmt.Sprintf("Error: %s", d.Reason)), nil
	}
	// Bash handles its own NeedsConfirm internally; MCP tools confirm here.
	if d.NeedsConfirm && strings.HasPrefix(call.Function.Name, permissions.MCPToolPrefix) {
		if r.confirmDangerous == nil {
			return TextResult(fmt.Sprintf("Error: %s requires confirmation but cannot prompt in this mode — re-run with --allowedTools %s or --permission-mode bypass-permissions.", call.Function.Name, call.Function.Name)), nil
		}
		allowed, feedback := r.confirmDangerous(mcpConfirmPreview(call.Function.Name, args), d.Reason)
		if !allowed {
			return TextResult(denyMessage("Error: user denied MCP tool call", feedback)), nil
		}
	}
	if rt, ok := t.(resultTool); ok {
		res, err := rt.ExecuteResult(ctx, args)
		if err != nil {
			return TextResult(fmt.Sprintf("Error executing %s: %s", call.Function.Name, err.Error())), nil
		}
		return res, nil
	}
	result, err := t.Execute(ctx, args)
	if err != nil {
		return TextResult(fmt.Sprintf("Error executing %s: %s", call.Function.Name, err.Error())), nil
	}
	return TextResult(result), nil
}

// mcpConfirmPreview renders a short tool-name + truncated-args label for the confirmation prompt.
func mcpConfirmPreview(name string, args json.RawMessage) string {
	a := strings.TrimSpace(string(args))
	if a == "" || a == "{}" {
		return name
	}
	const max = 200
	if len(a) > max {
		a = a[:max] + "…"
	}
	return name + " " + a
}

// parseArgs unmarshals a tool's raw JSON arguments into T.
func parseArgs[T any](raw json.RawMessage) (T, error) {
	var args T
	if err := json.Unmarshal(raw, &args); err != nil {
		return args, fmt.Errorf("parse arguments: %w", err)
	}
	return args, nil
}

// atomicWrite writes via temp-file rename; preserves permission bits because a rename replaces the inode and would otherwise strip +x.
func atomicWrite(path string, data []byte) error {
	perm := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}
	tmp := path + ".pw-tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return fmt.Errorf("write temp file: %w", err)
	}
	// WriteFile honors the umask on create, so force the intended mode explicitly.
	if err := os.Chmod(tmp, perm); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("rename temp file: %w", err)
	}
	return nil
}
