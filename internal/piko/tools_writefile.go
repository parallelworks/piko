package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/serverapi"
)

// WriteFileTool writes content to a file, creating parent directories as needed.
type WriteFileTool struct {
	workspace   string
	hooks       *hooks.Engine
	access      *workspaceAccess
	checkpoints *checkpointStore
}

type writeFileArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func (t *WriteFileTool) Name() string { return "WriteFile" }

func (t *WriteFileTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "Write", Arg: "path"}
}

func (t *WriteFileTool) Description() string {
	return "Write content to a file. Creates the file if it doesn't exist, overwrites if it does. Parent directories are created automatically."
}

func (t *WriteFileTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "File path (absolute or relative to workspace)",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "The content to write to the file",
			},
		},
		"required": []string{"path", "content"},
	}
}

func (t *WriteFileTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[writeFileArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.Path == "" {
		return "", errors.New("path is required")
	}

	resolved, err := fspath.ResolveSandboxed(t.workspace, args.Path)
	if deny := t.access.denyPath(t.workspace, pathguard.Write, args.Path, resolved); deny != "" {
		return deny, nil
	}
	deny, escaped, err := t.access.askPath(ctx, t.Name(), rawArgs, t.workspace, pathguard.Write, args.Path, resolved, err)
	if deny != "" || err != nil {
		return deny, err
	}
	if deny, err := t.access.authorizeFileWrite(ctx, t.Name(), rawArgs, t.workspace, resolved, escaped); deny != "" || err != nil {
		return deny, err
	}

	if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
		return "", fmt.Errorf("create directories: %w", err)
	}

	_, statErr := os.Stat(resolved)
	if err := t.checkpoints.beforeWrite(resolved); err != nil {
		return "", fmt.Errorf("checkpoint file: %w", err)
	}
	if err := atomicfile.Replace(resolved, []byte(args.Content)); err != nil {
		return "", err
	}

	changeType := "modified"
	if statErr != nil {
		changeType = "created"
	}
	t.hooks.DispatchAsync(hooks.FileChanged, hooks.FileChangedInput(resolved, changeType, "WriteFile"))

	return fmt.Sprintf("Wrote %d bytes to %s", len(args.Content), args.Path), nil
}
