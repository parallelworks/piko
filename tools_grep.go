package code

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// GrepTool searches file contents using regex patterns.
type GrepTool struct {
	workspace string
	access    *workspaceAccess
}

type grepArgs struct {
	Pattern    string `json:"pattern"`
	Path       string `json:"path,omitempty"`
	Glob       string `json:"glob,omitempty"`        // file glob filter (e.g. "*.go")
	OutputMode string `json:"output_mode,omitempty"` // "content", "files_with_matches", "count"
	After      *int   `json:"A,omitempty"`           // lines after match
	Before     *int   `json:"B,omitempty"`           // lines before match
	Context    *int   `json:"C,omitempty"`           // alias for context
	ContextAlt *int   `json:"context,omitempty"`     // context lines before and after
	LineNums   *bool  `json:"n,omitempty"`           // show line numbers (default true)
	CaseInsens *bool  `json:"i,omitempty"`           // case-insensitive search
	FileType   string `json:"type,omitempty"`        // file type (e.g. "js", "py", "go")
	HeadLimit  *int   `json:"head_limit,omitempty"`  // max results (default 250)
	Offset     *int   `json:"offset,omitempty"`      // skip first N results
	Multiline  *bool  `json:"multiline,omitempty"`   // enable multiline mode
}

func (t *GrepTool) Name() string { return "GrepSearch" }

func (t *GrepTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "Grep", Arg: "pattern"}
}

func (t *GrepTool) Description() string {
	return `Search file contents using regex patterns. Supports context lines, case-insensitive matching, file type filtering, and multiple output modes.`
}

func (t *GrepTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pattern": map[string]any{
				"type":        "string",
				"description": "Regular expression pattern to search for",
			},
			"path": map[string]any{
				"type":        "string",
				"description": "File or directory to search (default: workspace root)",
			},
			"glob": map[string]any{
				"type":        "string",
				"description": "Glob pattern to filter files (e.g. \"*.js\", \"*.{ts,tsx}\")",
			},
			"output_mode": map[string]any{
				"type":        "string",
				"description": "Output mode: \"content\" (matching lines), \"files_with_matches\" (file paths only), \"count\" (match counts). Default: \"files_with_matches\".",
				"enum":        []string{"content", "files_with_matches", "count"},
			},
			"A": map[string]any{
				"type":        "integer",
				"description": "Number of lines to show after each match",
			},
			"B": map[string]any{
				"type":        "integer",
				"description": "Number of lines to show before each match",
			},
			"C": map[string]any{
				"type":        "integer",
				"description": "Number of lines to show before and after each match (alias for context)",
			},
			"context": map[string]any{
				"type":        "integer",
				"description": "Number of lines to show before and after each match",
			},
			"n": map[string]any{
				"type":        "boolean",
				"description": "Show line numbers (default true)",
			},
			"i": map[string]any{
				"type":        "boolean",
				"description": "Case-insensitive search",
			},
			"type": map[string]any{
				"type":        "string",
				"description": "File type filter (e.g. \"js\", \"py\", \"go\", \"rust\")",
			},
			"head_limit": map[string]any{
				"type":        "integer",
				"description": "Limit output to first N results (default 250)",
			},
			"offset": map[string]any{
				"type":        "integer",
				"description": "Skip first N results",
			},
			"multiline": map[string]any{
				"type":        "boolean",
				"description": "Enable multiline regex mode (pattern can span lines)",
			},
		},
		"required": []string{"pattern"},
	}
}

func (t *GrepTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[grepArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.Pattern == "" {
		return "", errors.New("pattern is required")
	}

	searchPath := t.workspace
	var escaped error
	if args.Path != "" {
		searchPath, escaped = ResolveSandboxedPath(t.workspace, args.Path)
	}
	denied := t.access.pathDenials(t.workspace)
	if deny := denied.refuse(t.workspace, accessRead, cmp.Or(args.Path, t.workspace), searchPath); deny != "" {
		return deny, nil
	}
	// Only a search rooted where an ask rule covers asks; one above it doesn't, whatever it finds.
	deny, escaped, err := t.access.askPath(ctx, t.Name(), rawArgs, t.workspace, accessRead, cmp.Or(args.Path, t.workspace), searchPath, escaped)
	if deny != "" || err != nil {
		return deny, err
	}
	if escaped != nil {
		if deny, err := t.access.authorize(ctx, t.Name(), rawArgs, searchTarget(searchPath), accessRead); deny != "" || err != nil {
			return deny, err
		}
	}
	if info, statErr := os.Stat(searchPath); statErr == nil && !info.IsDir() {
		// The refusal above judged the one file; filtering rg's output would put its path on every line.
		denied = nil
	}

	// Resolve output mode.
	outputMode := "files_with_matches"
	if args.OutputMode != "" {
		outputMode = args.OutputMode
	}

	headLimit := 250
	if args.HeadLimit != nil && *args.HeadLimit > 0 {
		headLimit = *args.HeadLimit
	}
	if args.HeadLimit != nil && *args.HeadLimit == 0 {
		headLimit = 10000 // "unlimited"
	}

	offset := 0
	if args.Offset != nil && *args.Offset > 0 {
		offset = *args.Offset
	}

	var out string
	if rgPath, lookErr := exec.LookPath("rg"); lookErr == nil {
		out, err = t.executeRipgrep(ctx, rgPath, args, searchPath, outputMode, headLimit, offset, denied)
	} else {
		out, err = t.executeFallback(ctx, args, searchPath, outputMode, headLimit, offset, denied)
	}
	if err != nil {
		return "", err
	}
	return withSearchNote(out, denied.searchNote(searchPath)), nil
}

func (t *GrepTool) executeRipgrep(ctx context.Context, rgPath string, args grepArgs, searchPath, outputMode string, headLimit, offset int, denied pathRules) (string, error) {
	rgArgs := []string{"--color=never"}
	// --null keeps each path exact, so the files deny rules cover can be dropped; every line then carries one.
	if len(denied) > 0 {
		rgArgs = append(rgArgs, "--null", "--with-filename")
	}

	// Output mode.
	switch outputMode {
	case "files_with_matches":
		rgArgs = append(rgArgs, "--files-with-matches")
	case "count":
		rgArgs = append(rgArgs, "--count")
	default: // "content"
		rgArgs = append(rgArgs, "--line-number")
		showLineNums := args.LineNums == nil || *args.LineNums
		if !showLineNums {
			rgArgs = rgArgs[:len(rgArgs)-1] // remove --line-number
		}
		rgArgs = append(rgArgs, "--no-heading")
	}

	// Context lines.
	contextLines := resolveContextLines(args)
	if outputMode == "content" {
		if contextLines.after > 0 {
			rgArgs = append(rgArgs, fmt.Sprintf("-A%d", contextLines.after))
		}
		if contextLines.before > 0 {
			rgArgs = append(rgArgs, fmt.Sprintf("-B%d", contextLines.before))
		}
	}

	// Case-insensitive.
	if args.CaseInsens != nil && *args.CaseInsens {
		rgArgs = append(rgArgs, "-i")
	}

	// File glob filter.
	if args.Glob != "" {
		rgArgs = append(rgArgs, "--glob", args.Glob)
	}

	// File type filter.
	if args.FileType != "" {
		rgArgs = append(rgArgs, "--type", args.FileType)
	}

	// Multiline mode.
	if args.Multiline != nil && *args.Multiline {
		rgArgs = append(rgArgs, "-U", "--multiline-dotall")
	}

	// Max count per file.
	if outputMode == "content" {
		rgArgs = append(rgArgs, fmt.Sprintf("--max-count=%d", headLimit))
	}

	// -e and -- keep a pattern or path that starts with a dash from reading as an option, such as --pre=<program>.
	rgArgs = append(rgArgs, "-e", args.Pattern, "--", searchPath)

	cmd := exec.CommandContext(ctx, rgPath, rgArgs...)
	cmd.Dir = t.workspace
	cmd.Env = childEnv()

	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			if exitErr.ExitCode() == 1 {
				return "No matches found.", nil
			}
			return fmt.Sprintf("ripgrep error (exit %d): %s", exitErr.ExitCode(), string(exitErr.Stderr)), nil
		}
		return "", err
	}

	result := string(out)
	if len(denied) > 0 {
		result = denied.ripgrepOutput(result, outputMode, outputMode == "content" && (args.LineNums == nil || *args.LineNums))
	}
	// Make paths relative to workspace.
	result = strings.ReplaceAll(result, searchPath+string(filepath.Separator), "")

	if result == "" {
		return "No matches found.", nil
	}

	// Apply offset and head_limit.
	lines := strings.Split(strings.TrimRight(result, "\n"), "\n")
	if offset > 0 {
		if offset >= len(lines) {
			return "No results after applying offset.", nil
		}
		lines = lines[offset:]
	}
	if len(lines) > headLimit {
		lines = lines[:headLimit]
		lines = append(lines, fmt.Sprintf("... (showing %d of more results)", headLimit))
	}

	return strings.Join(lines, "\n"), nil
}

type contextSpec struct {
	before int
	after  int
}

func resolveContextLines(args grepArgs) contextSpec {
	var spec contextSpec

	// -C / context sets both.
	if args.Context != nil {
		spec.before = *args.Context
		spec.after = *args.Context
	}
	if args.ContextAlt != nil {
		spec.before = *args.ContextAlt
		spec.after = *args.ContextAlt
	}

	// -B / -A override.
	if args.Before != nil {
		spec.before = *args.Before
	}
	if args.After != nil {
		spec.after = *args.After
	}

	return spec
}

var errGrepLimitReached = errors.New("limit reached")

func (t *GrepTool) executeFallback(ctx context.Context, args grepArgs, searchPath, outputMode string, headLimit, offset int, denied pathRules) (string, error) {
	flags := ""
	if args.CaseInsens != nil && *args.CaseInsens {
		flags = "(?i)"
	}
	re, err := regexp.Compile(flags + args.Pattern)
	if err != nil {
		return "", fmt.Errorf("invalid regex: %w", err)
	}

	globPattern := filepath.ToSlash(args.Glob)
	if globPattern != "" && !doublestar.ValidatePattern(globPattern) {
		return "", fmt.Errorf("invalid glob: %q", args.Glob)
	}

	var results strings.Builder
	count := 0
	emitted := 0

	walkErr := filepath.Walk(searchPath, func(path string, info os.FileInfo, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return nil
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
		// Apply glob filter.
		if globPattern != "" {
			matched, _ := doublestar.Match(globPattern, info.Name())
			if !matched {
				return nil
			}
		}
		// Apply type filter (basic mapping).
		if args.FileType != "" && !matchesType(info.Name(), args.FileType) {
			return nil
		}
		// A file named outright is searched whatever its size, e.g. a saved paste.
		if info.Size() > 1024*1024 && path != searchPath {
			return nil
		}

		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()

		relPath, _ := filepath.Rel(searchPath, path)
		if relPath == "." {
			relPath = info.Name()
		}
		scanner := bufio.NewScanner(f)
		lineNum := 0
		fileMatched := false
		fileCount := 0
		for scanner.Scan() {
			lineNum++
			if re.MatchString(scanner.Text()) {
				fileMatched = true
				fileCount++
				if outputMode == "count" {
					continue
				}
				count++

				if count <= offset {
					continue
				}
				if emitted >= headLimit {
					return errGrepLimitReached
				}

				switch outputMode {
				case "content":
					fmt.Fprintf(&results, "%s:%d:%s\n", relPath, lineNum, scanner.Text())
				case "files_with_matches":
					fmt.Fprintf(&results, "%s\n", relPath)
					return nil // one match per file
				}
				emitted++
			}
		}
		if outputMode == "count" && fileMatched {
			// Offset and head_limit page the per-file count lines, as they do rg's.
			count++
			if count <= offset {
				return nil
			}
			if emitted >= headLimit {
				return errGrepLimitReached
			}
			// Per-file match count, not the running cross-file total.
			fmt.Fprintf(&results, "%s:%d\n", relPath, fileCount)
			emitted++
		}
		return nil
	})

	if walkErr != nil && !errors.Is(walkErr, errGrepLimitReached) {
		return "", walkErr
	}

	if results.Len() == 0 {
		return "No matches found.", nil
	}
	if emitted >= headLimit {
		fmt.Fprintf(&results, "... (showing %d results, more available)\n", headLimit)
	}
	return results.String(), nil
}

// matchesType checks if a filename matches a ripgrep-style type filter.
var typeExtensions = map[string][]string{
	"js":     {".js", ".mjs", ".cjs"},
	"ts":     {".ts", ".tsx", ".mts", ".cts"},
	"py":     {".py", ".pyi"},
	"go":     {".go"},
	"rust":   {".rs"},
	"java":   {".java"},
	"c":      {".c", ".h"},
	"cpp":    {".cpp", ".cc", ".cxx", ".hpp", ".hxx", ".h"},
	"rb":     {".rb"},
	"php":    {".php"},
	"swift":  {".swift"},
	"kotlin": {".kt", ".kts"},
	"css":    {".css", ".scss", ".sass", ".less"},
	"html":   {".html", ".htm"},
	"json":   {".json"},
	"yaml":   {".yaml", ".yml"},
	"toml":   {".toml"},
	"md":     {".md", ".markdown"},
	"sh":     {".sh", ".bash", ".zsh"},
}

func matchesType(filename, fileType string) bool {
	exts, ok := typeExtensions[fileType]
	if !ok {
		return false
	}
	lower := strings.ToLower(filename)
	for _, ext := range exts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}
