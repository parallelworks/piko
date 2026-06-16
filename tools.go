package code

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// ToolImpl is the interface every agent tool must implement.
type ToolImpl interface {
	Name() string
	Description() string
	Parameters() map[string]any // JSON Schema "properties" object
	Execute(ctx context.Context, args json.RawMessage) (string, error)
}

// ToolRegistry holds all registered tools and dispatches execution.
type ToolRegistry struct {
	tools     map[string]ToolImpl
	workspace string
	engine    *permissions.Engine
}

// ToolRegistryConfig holds options for creating a tool registry.
type ToolRegistryConfig struct {
	Workspace        string
	Engine           *permissions.Engine
	ConfirmDangerous func(command, reason string) (allowed bool, feedback string)
	AskUser          AskUserFunc
}

// NewToolRegistry creates a registry with all built-in tools.
func NewToolRegistry(cfg ToolRegistryConfig) *ToolRegistry {
	r := &ToolRegistry{
		tools:     make(map[string]ToolImpl),
		workspace: cfg.Workspace,
		engine:    cfg.Engine,
	}
	r.register(&BashTool{
		workspace:        cfg.Workspace,
		engine:           cfg.Engine,
		ConfirmDangerous: cfg.ConfirmDangerous,
	})
	r.register(&ReadFileTool{workspace: cfg.Workspace})
	r.register(&WriteFileTool{workspace: cfg.Workspace})
	r.register(&EditFileTool{workspace: cfg.Workspace})
	r.register(&GlobTool{workspace: cfg.Workspace})
	r.register(&GrepTool{workspace: cfg.Workspace})
	r.register(&AskUserTool{askUser: cfg.AskUser})
	r.register(&TodoWriteTool{})
	r.register(&WebFetchTool{})
	return r
}

func (r *ToolRegistry) register(t ToolImpl) {
	r.tools[t.Name()] = t
}

// Definitions returns the tool definitions in OpenAI function-calling format.
func (r *ToolRegistry) Definitions() []parallelworks.Tool {
	defs := make([]parallelworks.Tool, 0, len(r.tools))
	for _, t := range r.tools {
		defs = append(defs, parallelworks.Tool{
			Type: "function",
			Function: parallelworks.Function{
				Name:        t.Name(),
				Description: strPtr(t.Description()),
				Parameters:  t.Parameters(),
			},
		})
	}
	return defs
}

// Execute gates a tool call through the permission engine, then dispatches it.
func (r *ToolRegistry) Execute(ctx context.Context, call parallelworks.ToolCall) (string, error) {
	t, ok := r.tools[call.Function.Name]
	if !ok {
		return fmt.Sprintf("Error: unknown tool %q", call.Function.Name), nil
	}

	args := json.RawMessage(call.Function.Arguments)
	d := r.engine.Decide(call.Function.Name, args)
	if !d.Allow {
		return fmt.Sprintf("Error: %s", d.Reason), nil
	}
	// Bash owns its own confirmation prompt (it consults the engine and its
	// command classifier inside Execute), so the registry doesn't re-handle the
	// engine's NeedsConfirm for it here.
	result, err := t.Execute(ctx, args)
	if err != nil {
		return fmt.Sprintf("Error executing %s: %s", call.Function.Name, err.Error()), nil
	}
	return result, nil
}

func strPtr(s string) *string {
	return &s
}

// parseArgs unmarshals a tool's raw JSON arguments into T.
func parseArgs[T any](raw json.RawMessage) (T, error) {
	var args T
	if err := json.Unmarshal(raw, &args); err != nil {
		return args, fmt.Errorf("parse arguments: %w", err)
	}
	return args, nil
}

// atomicWrite writes data to path via a temp file and rename, so a failed write
// never leaves a partially-written file in place. An existing file's permission
// bits are preserved (a rename replaces the inode, so editing e.g. an executable
// script must not silently strip its +x bit).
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
