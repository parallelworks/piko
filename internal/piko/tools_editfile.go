package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/serverapi"
)

// EditFileTool performs exact string replacement in an existing file.
type EditFileTool struct {
	workspace   string
	hooks       *hooks.Engine
	access      *workspaceAccess
	checkpoints *checkpointStore
}

type editFileArgs struct {
	Path       string `json:"path"`
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll *bool  `json:"replace_all,omitempty"`
}

func (t *EditFileTool) Name() string { return "EditFile" }

// The wire name stays EditFile: permission rules and agent tool lists match on it.
func (t *EditFileTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "Update", Arg: "path"}
}

func (t *EditFileTool) Description() string {
	return "Replace an exact string in a file. By default old_string must be unique. Set replace_all to true to replace every occurrence."
}

func (t *EditFileTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "File path (absolute or relative to workspace)",
			},
			"old_string": map[string]any{
				"type":        "string",
				"description": "The exact string to find and replace",
			},
			"new_string": map[string]any{
				"type":        "string",
				"description": "The replacement string",
			},
			"replace_all": map[string]any{
				"type":        "boolean",
				"description": "Replace all occurrences instead of requiring uniqueness (default false)",
			},
		},
		"required": []string{"path", "old_string", "new_string"},
	}
}

func (t *EditFileTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[editFileArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.Path == "" {
		return "", errors.New("path is required")
	}
	if args.OldString == "" {
		return "", errors.New("old_string is required")
	}
	if args.OldString == args.NewString {
		return "", errors.New("old_string and new_string are identical")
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

	data, err := regularfile.ReadFile(ctx, resolved)
	if err != nil {
		return "", fmt.Errorf("read file: %w", err)
	}

	content := string(data)
	count := strings.Count(content, args.OldString)
	if count == 0 {
		return "Error: old_string not found in file. Make sure the string matches exactly, including whitespace and indentation.", nil
	}

	replaceAll := args.ReplaceAll != nil && *args.ReplaceAll

	if !replaceAll && count > 1 {
		return fmt.Sprintf("Error: old_string found %d times in file. It must be unique. Provide more surrounding context to make it unique, or set replace_all to true.", count), nil
	}

	var newContent string
	if replaceAll {
		newContent = strings.ReplaceAll(content, args.OldString, args.NewString)
	} else {
		newContent = strings.Replace(content, args.OldString, args.NewString, 1)
	}

	if err := t.checkpoints.beforeWrite(resolved); err != nil {
		return "", fmt.Errorf("checkpoint file: %w", err)
	}
	if err := atomicfile.Replace(resolved, []byte(newContent)); err != nil {
		return "", err
	}
	t.hooks.DispatchAsync(hooks.FileChanged, hooks.FileChangedInput(resolved, "modified", "EditFile"))

	return fmt.Sprintf("Edited %s: replaced %d occurrence(s)", args.Path, count), nil
}
