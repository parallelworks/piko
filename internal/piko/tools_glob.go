package piko

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/serverapi"
)

// GlobTool searches for files matching a glob pattern.
type GlobTool struct {
	workspace string
	access    *workspaceAccess
	timeout   time.Duration // searchTimeout when zero
}

type globArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path,omitempty"` // base directory, defaults to workspace
}

func (t *GlobTool) Name() string { return "GlobSearch" }

func (t *GlobTool) ConcurrencySafe() bool { return true }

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

// searchTimeout stops a search of a huge tree, so one search can't hold up the turn.
const searchTimeout = 20 * time.Second

func searchCutOffNote(after time.Duration) string {
	return fmt.Sprintf("(The search stopped after %s, so these results are partial. Search a narrower path or pattern to cover everything.)", after)
}

func withSearchNote(result, note string) string {
	if note == "" || result == "" {
		return result + note
	}
	return strings.TrimSuffix(result, "\n") + "\n" + note
}

// globRoot is the directory a pattern's literal leading folders name under baseDir, which is all a walk need read: docs/*.md reads only docs.
func globRoot(baseDir, pattern string) string {
	base, _ := doublestar.SplitPattern(pattern)
	if base == "." || path.IsAbs(base) || slices.Contains(strings.Split(base, "/"), "..") {
		return baseDir
	}
	root := baseDir
	for part := range strings.SplitSeq(base, "/") {
		root = filepath.Join(root, part)
		// A walk from baseDir never follows a symlinked folder, so the root stops at one rather than reading through it.
		if info, err := os.Lstat(root); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			return root
		}
	}
	return root
}

// symlinkInfo is a walked entry's own info when it is a symlink, which WalkDenied judges by its target too, and nil otherwise.
func symlinkInfo(d fs.DirEntry) os.FileInfo {
	if d == nil || d.Type()&fs.ModeSymlink == 0 {
		return nil
	}
	info, _ := d.Info()
	return info
}

// maxGlobResults is how many matches Glob returns, the most recently modified,
// flagging the result as truncated beyond that.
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
		baseDir, escaped = fspath.ResolveSandboxed(t.workspace, args.Path)
	}
	denied := t.access.pathDenials(t.workspace)
	if deny := denied.Refuse(t.workspace, pathguard.Read, cmp.Or(args.Path, t.workspace), baseDir); deny != "" {
		return deny, nil
	}
	// Only a search rooted where an ask rule covers asks; one above it doesn't, whatever it finds.
	deny, escaped, err := t.access.askPath(ctx, t.Name(), rawArgs, t.workspace, pathguard.Read, cmp.Or(args.Path, t.workspace), baseDir, escaped)
	if deny != "" || err != nil {
		return deny, err
	}
	if escaped != nil {
		if deny, err := t.access.authorize(ctx, t.Name(), rawArgs, searchTarget(baseDir), pathguard.Read); deny != "" || err != nil {
			return deny, err
		}
	}

	root := globRoot(baseDir, pattern)
	timeout := cmp.Or(t.timeout, searchTimeout)
	searchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var matches []globMatch
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if ctxErr := searchCtx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			//nolint:nilerr // Glob discovery skips inaccessible paths.
			return nil // skip inaccessible paths
		}
		if denied.WalkDenied(path, symlinkInfo(d)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			// A pattern that names a skipped directory, such as node_modules/x/*.js, still searches it.
			if path != root && skipDirs[d.Name()] {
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
			info, err := d.Info()
			if err != nil {
				//nolint:nilerr // A file removed mid-walk is no longer a match.
				return nil
			}
			matches = append(matches, globMatch{filepath.ToSlash(relPath), info.ModTime()})
		}
		if len(matches) >= maxGlobCollected {
			return errTooManyGlobResults
		}
		return nil
	})

	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil && !errors.Is(err, errTooManyGlobResults) && !errors.Is(err, context.DeadlineExceeded) {
		return "", err
	}

	note := denied.SearchNote(baseDir)
	if searchCtx.Err() != nil {
		note = withSearchNote(note, searchCutOffNote(timeout))
	}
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
