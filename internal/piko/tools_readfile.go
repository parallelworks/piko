package piko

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

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/serverapi"
)

// ReadFileTool reads file contents with optional offset and limit.
type ReadFileTool struct {
	workspace string
	access    *workspaceAccess

	// skillRuntime grants reads inside active skill directories, so a skill's
	// bundled resources work for active personal skills outside the workspace.
	skillRuntime *SkillRuntime
	// videos is whether ReadVideo can read the videos ReadFile refuses.
	videos bool
}

type readFileArgs struct {
	Path   string `json:"path"`
	Offset *int   `json:"offset,omitempty"` // 0-based line number
	Limit  *int   `json:"limit,omitempty"`  // max lines to read
}

func (t *ReadFileTool) Name() string { return "ReadFile" }

func (t *ReadFileTool) ConcurrencySafe() bool { return true }

func (t *ReadFileTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "Read", Arg: "path"}
}

func (t *ReadFileTool) Description() string {
	return "Read a file's contents. Returns line-numbered text or attaches an image for viewing and an inline preview. Supports offset and limit for reading specific portions of large text files."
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

func (t *ReadFileTool) ExecuteResult(ctx context.Context, rawArgs json.RawMessage) (ToolResult, error) {
	args, err := parseArgs[readFileArgs](rawArgs)
	if err != nil {
		return ToolResult{}, err
	}
	if args.Path == "" {
		return ToolResult{}, errors.New("path is required")
	}

	resolved, err := fspath.ResolveSandboxed(t.workspace, args.Path)
	if deny := t.access.denyPath(t.workspace, pathguard.Read, args.Path, resolved); deny != "" {
		return TextResult(deny), nil
	}
	deny, escaped, err := t.access.askPath(ctx, t.Name(), rawArgs, t.workspace, pathguard.Read, args.Path, resolved, err)
	if deny != "" || err != nil {
		return TextResult(deny), err
	}
	resourceRoot, isResource := t.skillRuntime.ResourceRootForRead(resolved)
	if escaped != nil && !isResource {
		if deny, err := t.access.authorize(ctx, t.Name(), rawArgs, resolved, pathguard.Read); deny != "" || err != nil {
			return TextResult(deny), err
		}
	}

	if inGitObjectStore(resolved) {
		return TextResult(fmt.Sprintf("Error: %s is inside git's object store, which holds compressed binary objects rather than readable files. Use git to inspect history instead: `git show <rev>` for a commit, `git cat-file -p <sha>` for a raw object, `git log` for the sequence.", args.Path)), nil
	}

	f, err := openReadFile(ctx, t.workspace, resourceRoot, resolved)
	if err != nil {
		return ToolResult{}, fmt.Errorf("open file: %w", err)
	}
	defer f.Close()

	header := make([]byte, 512)
	n, _ := f.Read(header)
	if n > 0 {
		// An image is returned as an image the model can view, not text.
		if strings.HasPrefix(http.DetectContentType(header[:n]), "image/") {
			if img, ok := modelimage.ReadFile(f, resolved); ok {
				return ToolResult{
					Text:   fmt.Sprintf("Read image %s (attached below).", args.Path),
					Images: []modelimage.Attachment{img},
				}, nil
			}
		}
		if isBinary(header[:n]) {
			if isVideoFile(resolved, header[:n]) {
				if t.videos {
					return TextResult(fmt.Sprintf("Error: %s is a video. Use ReadVideo to look at its frames.", args.Path)), nil
				}
				return TextResult(fmt.Sprintf("Error: %s is a video, and ReadVideo is unavailable on this machine (it requires ffmpeg, ffprobe and secure file-descriptor access).", args.Path)), nil
			}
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

func openReadFile(ctx context.Context, workspace, resourceRoot, resolved string) (*os.File, error) {
	return regularfile.OpenWith(ctx, resolved, func(flag int) (*os.File, error) {
		return openReadFileFlags(workspace, resourceRoot, resolved, flag)
	})
}

func openReadFileFlags(workspace, resourceRoot, resolved string, flags int) (*os.File, error) {
	rootPath := fspath.Canonicalize(workspace)
	if workspace == "" || !fspath.Within(rootPath, resolved) {
		rootPath = fspath.Canonicalize(resourceRoot)
	}
	if rootPath != "" && fspath.Within(rootPath, resolved) {
		root, err := os.OpenRoot(rootPath)
		if err != nil {
			return nil, err
		}
		rel, _ := filepath.Rel(rootPath, resolved)
		f, openErr := root.OpenFile(rel, flags, 0)
		closeErr := root.Close()
		if openErr != nil {
			return nil, openErr
		}
		if closeErr != nil {
			f.Close()
			return nil, closeErr
		}
		return f, nil
	}
	return os.OpenFile(resolved, flags, 0)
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

// inGitObjectStore reports whether a path lands in `.git/objects`. Glob and
// Grep skip `.git`, so a reconstructed object path arrives only here.
func inGitObjectStore(path string) bool {
	parts := strings.Split(filepath.ToSlash(path), "/")
	for i, part := range parts[:max(len(parts)-1, 0)] {
		if part == ".git" && parts[i+1] == "objects" {
			return true
		}
	}
	return false
}
