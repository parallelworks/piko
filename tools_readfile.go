package code

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
)

// ReadFileTool reads file contents with optional offset and limit.
type ReadFileTool struct {
	workspace string
	engine    *permissions.Engine
	// confirm is called for outside-workspace reads; nil means fail closed.
	confirm func(command, reason string) (allowed bool, feedback string)

	// approvedDirs tracks directories the user has approved for outside-workspace
	// reads, seeded from --add-dir.
	approvedDirs map[string]bool
}

type readFileArgs struct {
	Path   string `json:"path"`
	Offset *int   `json:"offset,omitempty"` // 0-based line number
	Limit  *int   `json:"limit,omitempty"`  // max lines to read
}

func (t *ReadFileTool) Name() string { return "ReadFile" }

func (t *ReadFileTool) Description() string {
	return "Read a file's contents. Returns line-numbered output. Supports offset and limit for reading specific portions of large files."
}

func (t *ReadFileTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "File path (absolute or relative to workspace)",
			},
			"offset": map[string]any{
				"type":        "integer",
				"description": "Starting line number (0-based, default 0)",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Maximum number of lines to read (default 2000)",
			},
		},
		"required": []string{"path"},
	}
}

func (t *ReadFileTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	res, err := t.ExecuteResult(ctx, rawArgs)
	return res.Text, err
}

func (t *ReadFileTool) ExecuteResult(_ context.Context, rawArgs json.RawMessage) (ToolResult, error) {
	args, err := parseArgs[readFileArgs](rawArgs)
	if err != nil {
		return ToolResult{}, err
	}
	if args.Path == "" {
		return ToolResult{}, errors.New("path is required")
	}

	resolved, err := ResolveSandboxedPath(t.workspace, args.Path)
	if err != nil {
		if msg, ok := t.authorizeOutsideRead(resolved); !ok {
			return TextResult(msg), nil
		}
	}

	f, err := os.Open(resolved)
	if err != nil {
		return ToolResult{}, fmt.Errorf("open file: %w", err)
	}
	defer f.Close()

	header := make([]byte, 512)
	n, _ := f.Read(header)
	if n > 0 {
		// An image is returned as an image the model can view, not text.
		if strings.HasPrefix(http.DetectContentType(header[:n]), "image/") {
			if img, ok := readFittedImage(resolved); ok {
				return ToolResult{
					Text:   fmt.Sprintf("Read image %s (attached below).", args.Path),
					Images: []tui.ImageAttachment{img},
				}, nil
			}
		}
		if isBinary(header[:n]) {
			return TextResult(fmt.Sprintf("Error: %s appears to be a binary file", args.Path)), nil
		}
	}
	// Seek back to the beginning.
	if _, err := f.Seek(0, 0); err != nil {
		return ToolResult{}, fmt.Errorf("seek: %w", err)
	}

	offset := 0
	if args.Offset != nil && *args.Offset > 0 {
		offset = *args.Offset
	}
	limit := 2000
	if args.Limit != nil && *args.Limit > 0 {
		limit = *args.Limit
	}

	// bufio.Reader instead of Scanner so an over-long line (e.g. minified bundle) is truncated rather than failing with ErrTooLong.
	reader := bufio.NewReader(f)
	var buf bytes.Buffer
	lineNum := 0
	linesWritten := 0
	remaining := 0

	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			lineNum++
			if lineNum-1 >= offset {
				if linesWritten >= limit {
					remaining++
				} else {
					fmt.Fprintf(&buf, "%6d\t%s\n", lineNum, truncateLine(strings.TrimRight(line, "\n")))
					linesWritten++
				}
			}
		}
		if readErr != nil {
			if readErr != io.EOF {
				return ToolResult{}, fmt.Errorf("read file: %w", readErr)
			}
			break
		}
	}

	if remaining > 0 {
		fmt.Fprintf(&buf, "... (truncated, %d more lines)\n", remaining)
	}

	if buf.Len() == 0 {
		return TextResult("(empty file)"), nil
	}
	return TextResult(buf.String()), nil
}

// authorizeOutsideRead decides whether a resolved path outside the workspace may be read.
func (t *ReadFileTool) authorizeOutsideRead(path string) (string, bool) {
	if dirSetContains(t.approvedDirs, path) {
		return "", true
	}
	if t.engine != nil {
		switch t.engine.Mode() {
		case permissions.ModeBypass:
			return "", true
		case permissions.ModePlan:
			// Plan mode's hard constraints take precedence over the allowlist.
		default:
			// Only a path-scoped entry (e.g. ReadFile(/data/**)) widens the read
			// scope; a bare ReadFile entry must not become a filesystem-wide grant.
			if t.engine.Allowlist().MatchesResolvedPath(t.Name(), path) {
				return "", true
			}
		}
	}
	if t.confirm == nil {
		// Fail closed when there's no way to ask (e.g. one-shot mode).
		return fmt.Sprintf("Error: %s is outside the workspace and requires confirmation but cannot prompt in this mode. Pass --add-dir %s or re-run with --permission-mode bypass-permissions to allow.", path, filepath.Dir(path)), false
	}
	allowed, feedback := t.confirm(readFileConfirmPrefix+path, outsideFileConfirmReason)
	if !allowed {
		return denyMessage("Error: user denied read outside the workspace", feedback), false
	}
	return "", true
}

// readFileConfirmPrefix marks a confirm command as an outside-workspace read so
// the AllowDir approval routes to read approvals instead of Bash write approvals.
const readFileConfirmPrefix = "ReadFile "

// outsideFileConfirmReason is the confirm reason the file tools use for an
// out-of-workspace path. AllowDir routing keys on it so a Bash command whose
// text merely begins with "WriteFile "/"ReadFile " cannot be mistaken for a
// file-tool approval and silently granted a directory write.
const outsideFileConfirmReason = "file is outside the workspace"

func (t *ReadFileTool) approveDir(dir string) {
	if t.approvedDirs == nil {
		t.approvedDirs = make(map[string]bool)
	}
	t.approvedDirs[canonicalizePath(dir)] = true
}

// maxLineBytes caps a single rendered line so an over-long line (e.g. minified
// code) is shown truncated rather than dumping megabytes into the context.
const maxLineBytes = 2000

func truncateLine(line string) string {
	if len(line) <= maxLineBytes {
		return line
	}
	return line[:maxLineBytes] + " ... (line truncated)"
}

func isBinary(data []byte) bool {
	return bytes.ContainsRune(data, 0)
}
