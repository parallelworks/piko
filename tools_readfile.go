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
	approvedDirs *approvedDirectories

	// skillRuntime grants reads inside active skill directories, so a skill's
	// bundled resources work for active personal skills outside the workspace.
	skillRuntime *SkillRuntime
}

type readFileArgs struct {
	Path   string `json:"path"`
	Offset *int   `json:"offset,omitempty"` // 0-based line number
	Limit  *int   `json:"limit,omitempty"`  // max lines to read
}

func (t *ReadFileTool) Name() string { return "ReadFile" }

func (t *ReadFileTool) Header() tui.ToolHeader {
	return tui.ToolHeader{Label: "Read", Arg: "path"}
}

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

func (t *ReadFileTool) ExecuteResult(ctx context.Context, rawArgs json.RawMessage) (ToolResult, error) {
	args, err := parseArgs[readFileArgs](rawArgs)
	if err != nil {
		return ToolResult{}, err
	}
	if args.Path == "" {
		return ToolResult{}, errors.New("path is required")
	}

	resolved, err := ResolveSandboxedPath(t.workspace, args.Path)
	resourceRoot, _ := t.skillRuntime.ResourceRootForRead(resolved)
	if err != nil {
		if msg, ok := t.authorizeOutsideRead(ctx, resolved); !ok {
			return TextResult(msg), nil
		}
	}

	if inGitObjectStore(resolved) {
		return TextResult(fmt.Sprintf("Error: %s is inside git's object store, which holds compressed binary objects rather than readable files. Use git to inspect history instead: `git show <rev>` for a commit, `git cat-file -p <sha>` for a raw object, `git log` for the sequence.", args.Path)), nil
	}

	f, err := openReadFile(t.workspace, resourceRoot, resolved)
	if err != nil {
		return ToolResult{}, fmt.Errorf("open file: %w", err)
	}
	defer f.Close()

	header := make([]byte, 512)
	n, _ := f.Read(header)
	if n > 0 {
		// An image is returned as an image the model can view, not text.
		if strings.HasPrefix(http.DetectContentType(header[:n]), "image/") {
			if img, ok := readFittedImageFile(f, resolved); ok {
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

func openReadFile(workspace, resourceRoot, resolved string) (*os.File, error) {
	rootPath := canonicalizePath(workspace)
	if workspace == "" || !pathWithin(rootPath, resolved) {
		rootPath = canonicalizePath(resourceRoot)
	}
	if rootPath != "" && pathWithin(rootPath, resolved) {
		root, err := os.OpenRoot(rootPath)
		if err != nil {
			return nil, err
		}
		rel, _ := filepath.Rel(rootPath, resolved)
		f, openErr := root.Open(rel)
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
	return os.Open(resolved)
}

// authorizeOutsideRead decides whether a resolved path outside the workspace may be read.
func (t *ReadFileTool) authorizeOutsideRead(ctx context.Context, path string) (string, bool) {
	// A remote turn withholds the local user's standing authority (a directory
	// approved earlier this session, the saved allowlist), as Engine.Decide does,
	// so those grants never pre-approve a remote origin's read.
	remote := t.engine != nil && t.engine.RemoteTurn()
	if !remote && t.approvedDirs.contains(path) {
		return "", true
	}
	if t.skillRuntime.AllowsResourceRead(path) {
		return "", true
	}
	if t.engine != nil {
		planGated := t.engine.PlanGated()
		mode := t.engine.Mode()
		if !planGated && !remote && t.engine.SessionMode() == permissions.ModeBypass {
			return "", true
		}
		if !planGated {
			switch mode {
			case permissions.ModeBypass:
				if !remote {
					return "", true
				}
			case permissions.ModePlan:
			default:
				// Only a path-scoped entry (e.g. ReadFile(/data/**)) widens the read
				// scope; a bare ReadFile entry must not become a filesystem-wide grant.
				if !remote && t.engine.Allowlist().MatchesResolvedPath(t.Name(), path) {
					return "", true
				}
			}
		}
	}
	if t.confirm == nil {
		// Fail closed when there's no way to ask (e.g. one-shot mode).
		return fmt.Sprintf("Error: %s is outside the workspace and requires confirmation but cannot prompt in this mode. Pass --add-dir %s or re-run with --permission-mode bypass-permissions to allow.", path, filepath.Dir(path)), false
	}
	if t.approvedDirs == nil {
		t.approvedDirs = newApprovedDirectories(nil)
	}
	for {
		pending, owner := t.approvedDirs.begin(path)
		if pending == nil {
			return "", true
		}
		if !owner {
			select {
			case <-pending.done:
				if t.approvedDirs.contains(path) {
					return "", true
				}
				continue
			case <-ctx.Done():
				return "Error: read approval was interrupted by user", false
			}
		}
		approved := false
		allowed, feedback := t.confirm(readFileConfirmPrefix+path, outsideFileConfirmReason)
		approved = allowed && t.approvedDirs.contains(path)
		t.approvedDirs.finish(path, pending, approved)
		if !allowed {
			return denyMessage("Error: user denied read outside the workspace", feedback), false
		}
		return "", true
	}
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
		t.approvedDirs = newApprovedDirectories(nil)
	}
	t.approvedDirs.add(dir)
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
