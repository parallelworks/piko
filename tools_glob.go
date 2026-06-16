package code

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// GlobTool searches for files matching a glob pattern.
type GlobTool struct {
	workspace string
}

type globArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path,omitempty"` // base directory, defaults to workspace
}

func (t *GlobTool) Name() string { return "GlobSearch" }

func (t *GlobTool) Description() string {
	return "Find files matching a glob pattern (e.g. \"**/*.go\", \"src/**/*.ts\"). Returns matching file paths relative to the search directory."
}

func (t *GlobTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pattern": map[string]any{
				"type":        "string",
				"description": "Glob pattern to match (supports ** for recursive matching)",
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

const maxGlobResults = 500

func (t *GlobTool) Execute(_ context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[globArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.Pattern == "" {
		return "", fmt.Errorf("pattern is required")
	}

	baseDir := t.workspace
	if args.Path != "" {
		resolved, err := ResolveSandboxedPath(t.workspace, args.Path)
		if err != nil {
			return "", err
		}
		baseDir = resolved
	}

	var matches []string
	err = filepath.Walk(baseDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // skip inaccessible paths
		}
		if info.IsDir() {
			if skipDirs[info.Name()] {
				return filepath.SkipDir
			}
			return nil
		}

		relPath, err := filepath.Rel(baseDir, path)
		if err != nil {
			return nil
		}

		matched, err := matchGlob(args.Pattern, relPath)
		if err != nil {
			return fmt.Errorf("invalid pattern: %w", err)
		}
		if matched {
			matches = append(matches, relPath)
		}
		if len(matches) > maxGlobResults {
			return fmt.Errorf("too many results")
		}
		return nil
	})

	if err != nil && err.Error() != "too many results" {
		return "", err
	}

	sort.Strings(matches)

	if len(matches) == 0 {
		return "No files matched the pattern.", nil
	}

	var result strings.Builder
	for _, m := range matches {
		result.WriteString(m)
		result.WriteString("\n")
	}
	if len(matches) > maxGlobResults {
		fmt.Fprintf(&result, "... (truncated at %d results)\n", maxGlobResults)
	}
	return result.String(), nil
}

const maxFileListSize = 8000

// ListWorkspaceFiles walks the workspace once and returns all workspace-relative
// file paths, skipping the usual noise and dot directories. Intended to be
// cached and filtered in memory (see RankFiles).
func ListWorkspaceFiles(workspace string) []string {
	var files []string
	_ = filepath.Walk(workspace, func(path string, info os.FileInfo, err error) error {
		if err != nil {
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

// RankFiles filters files to those containing query (case-insensitive) and ranks
// basename matches and shorter paths first, capped at limit. Empty query returns
// the first files.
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

// matchGlob supports ** patterns by splitting on ** and matching segments.
func matchGlob(pattern, path string) (bool, error) {
	// If pattern contains **, do recursive matching.
	if strings.Contains(pattern, "**") {
		parts := strings.SplitN(pattern, "**", 2)
		prefix := parts[0]
		suffix := ""
		if len(parts) > 1 {
			suffix = strings.TrimPrefix(parts[1], "/")
			suffix = strings.TrimPrefix(suffix, string(filepath.Separator))
		}

		// Prefix must match the start of the path.
		if prefix != "" {
			prefix = strings.TrimSuffix(prefix, "/")
			prefix = strings.TrimSuffix(prefix, string(filepath.Separator))
			if !strings.HasPrefix(path, prefix+string(filepath.Separator)) && path != prefix {
				return false, nil
			}
		}

		if suffix == "" {
			return true, nil
		}

		// Check if any suffix of the path matches the suffix pattern.
		segments := strings.Split(path, string(filepath.Separator))
		for i := range segments {
			subPath := strings.Join(segments[i:], string(filepath.Separator))
			matched, err := filepath.Match(suffix, subPath)
			if err != nil {
				return false, err
			}
			if matched {
				return true, nil
			}
			// Also try matching just the filename against the suffix.
		}
		// Try matching just the filename.
		matched, err := filepath.Match(suffix, filepath.Base(path))
		return matched, err
	}

	return filepath.Match(pattern, path)
}
