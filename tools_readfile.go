package code

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// ReadFileTool reads file contents with optional offset and limit.
type ReadFileTool struct {
	workspace string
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

func (t *ReadFileTool) Execute(_ context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[readFileArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.Path == "" {
		return "", fmt.Errorf("path is required")
	}

	resolved, err := ResolveSandboxedPath(t.workspace, args.Path)
	if err != nil {
		return "", err
	}

	f, err := os.Open(resolved)
	if err != nil {
		return "", fmt.Errorf("open file: %w", err)
	}
	defer f.Close()

	// Check for binary content.
	header := make([]byte, 512)
	n, _ := f.Read(header)
	if n > 0 && isBinary(header[:n]) {
		return fmt.Sprintf("Error: %s appears to be a binary file", args.Path), nil
	}
	// Seek back to the beginning.
	if _, err := f.Seek(0, 0); err != nil {
		return "", fmt.Errorf("seek: %w", err)
	}

	offset := 0
	if args.Offset != nil && *args.Offset > 0 {
		offset = *args.Offset
	}
	limit := 2000
	if args.Limit != nil && *args.Limit > 0 {
		limit = *args.Limit
	}

	// bufio.Reader (not Scanner) so a single line longer than any fixed buffer —
	// e.g. a minified bundle, which passes the NUL binary check — is truncated
	// rather than failing the whole read with bufio.ErrTooLong.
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
				return "", fmt.Errorf("read file: %w", readErr)
			}
			break
		}
	}

	if remaining > 0 {
		fmt.Fprintf(&buf, "... (truncated, %d more lines)\n", remaining)
	}

	if buf.Len() == 0 {
		return "(empty file)", nil
	}
	return buf.String(), nil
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
