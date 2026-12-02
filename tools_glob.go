package code

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// GlobTool searches for files matching a glob pattern.
type GlobTool struct {
	workspace string
	access    *workspaceAccess
}

type globArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path,omitempty"` // base directory, defaults to workspace
}

func (t *GlobTool) Name() string { return "GlobSearch" }

func (t *GlobTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "Glob", Arg: "pattern"}
}

func (t *GlobTool) Description() string {
	return "Find files matching a glob pattern (e.g. \"**/*.go\", \"src/**/*.ts\", \"*.{json,yaml}\"). Returns matching file paths relative to the search directory, most recently modified first."
}

func (t *GlobTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pattern": map[string]any{
				"type":        "string",
				"description": "Glob pattern to match. Supports ** for recursive matching and {a,b} alternates, e.g. \"**/*.{ts,tsx}\".",
			},
			"path": map[string]any{
				"type":        "string",
				"description": "Base directory for the search (default: workspace root)",
			},
		},
		"required": []string{"pattern"},
	}
}

// skipDirs contains directory names to skip during glob traversal.
var skipDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"__pycache__":  true,
	".next":        true,
	"dist":         true,
}

// maxGlobResults mirrors Claude Code's Glob, which returns the 100 most
// recently modified matches and flags the result as truncated beyond that.
const maxGlobResults = 100

// maxGlobCollected bounds memory on a pattern that matches most of a large
// tree, since ranking by modification time cannot short-circuit on the first
// maxGlobResults hits the way an alphabetical cap could.
const maxGlobCollected = 10000

var errTooManyGlobResults = errors.New("too many results")

type globMatch struct {
	path     string
	modified time.Time
}

func (t *GlobTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[globArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.Pattern == "" {
		return "", errors.New("pattern is required")
	}
	pattern := filepath.ToSlash(args.Pattern)
	if !doublestar.ValidatePattern(pattern) {
		return "", fmt.Errorf("invalid pattern: %q", args.Pattern)
	}

	baseDir := t.workspace
	var escaped error
	if args.Path != "" {
		baseDir, escaped = ResolveSandboxedPath(t.workspace, args.Path)
	}
	denied := t.access.pathDenials(t.workspace)
	if deny := denied.refuse(t.workspace, accessRead, cmp.Or(args.Path, t.workspace), baseDir); deny != "" {
		return deny, nil
	}
	// Only a search rooted where an ask rule covers asks; one above it doesn't, whatever it finds.
	deny, escaped, err := t.access.askPath(ctx, t.Name(), rawArgs, t.workspace, accessRead, cmp.Or(args.Path, t.workspace), baseDir, escaped)
	if deny != "" || err != nil {
		return deny, err
	}
	if escaped != nil {
		if deny, err := t.access.authorize(ctx, t.Name(), rawArgs, searchTarget(baseDir), accessRead); deny != "" || err != nil {
			return deny, err
		}
	}

	var matches []globMatch
	err = filepath.Walk(baseDir, func(path string, info os.FileInfo, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			//nolint:nilerr // Glob discovery skips inaccessible paths.
			return nil // skip inaccessible paths
		}
		if denied.walkDenied(path, info) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.IsDir() {
			if skipDirs[info.Name()] {
				return filepath.SkipDir
			}
			return nil
		}

		relPath, err := filepath.Rel(baseDir, path)
		if err != nil {
			//nolint:nilerr // A path that cannot be relativized is outside the usable result set.
			return nil
		}

		matched, err := doublestar.Match(pattern, filepath.ToSlash(relPath))
		if err != nil {
			return fmt.Errorf("invalid pattern: %w", err)
		}
		if matched {
			matches = append(matches, globMatch{filepath.ToSlash(relPath), info.ModTime()})
		}
		if len(matches) >= maxGlobCollected {
			return errTooManyGlobResults
		}
		return nil
	})

	if err != nil && !errors.Is(err, errTooManyGlobResults) {
		return "", err
	}

	note := denied.searchNote(baseDir)
	if len(matches) == 0 {
		return withSearchNote("No files matched the pattern.", note), nil
	}

	sort.SliceStable(matches, func(i, j int) bool {
		if !matches[i].modified.Equal(matches[j].modified) {
			return matches[i].modified.After(matches[j].modified)
		}
		return matches[i].path < matches[j].path
	})

	truncated := len(matches) > maxGlobResults
	if truncated {
		matches = matches[:maxGlobResults]
	}

	var result strings.Builder
	for _, m := range matches {
		result.WriteString(m.path)
		result.WriteString("\n")
	}
	if truncated {
		fmt.Fprintf(&result, "... (truncated at %d most recently modified results; narrow the pattern)\n", maxGlobResults)
	}
	return withSearchNote(result.String(), note), nil
}

const maxFileListSize = 8000

func ListWorkspaceFiles(workspace string) []string {
	var files []string
	_ = filepath.Walk(workspace, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			//nolint:nilerr // Workspace discovery skips inaccessible paths.
			return nil
		}
		if info.IsDir() {
			if skipDirs[info.Name()] || (info.Name() != "." && strings.HasPrefix(info.Name(), ".") && path != workspace) {
				return filepath.SkipDir
			}
			return nil
		}
		if rel, err := filepath.Rel(workspace, path); err == nil {
			files = append(files, filepath.ToSlash(rel))
		}
		if len(files) >= maxFileListSize {
			return filepath.SkipAll
		}
		return nil
	})
	sort.Strings(files)
	return files
}

func RankFiles(files []string, query string, limit int) []string {
	q := strings.ToLower(query)
	type scored struct {
		path  string
		score int
	}
	var found []scored
	for _, rel := range files {
		if q != "" && !strings.Contains(strings.ToLower(rel), q) {
			continue
		}
		score := len(rel)
		if q != "" && strings.Contains(strings.ToLower(filepath.Base(rel)), q) {
			score -= 1000
		}
		found = append(found, scored{rel, score})
	}
	sort.SliceStable(found, func(i, j int) bool {
		if found[i].score != found[j].score {
			return found[i].score < found[j].score
		}
		return found[i].path < found[j].path
	})
	out := make([]string, 0, limit)
	for _, f := range found {
		out = append(out, f.path)
		if len(out) >= limit {
			break
		}
	}
	return out
}
