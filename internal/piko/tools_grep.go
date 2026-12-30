package piko

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/grep"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/serverapi"
)

// GrepTool searches file contents using regex patterns.
type GrepTool struct {
	workspace string
	access    *workspaceAccess
	timeout   time.Duration // searchTimeout when zero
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

func (t *GrepTool) ConcurrencySafe() bool { return true }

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
		searchPath, escaped = fspath.ResolveSandboxed(t.workspace, args.Path)
	}
	denied := t.access.pathDenials(t.workspace)
	if deny := denied.Refuse(t.workspace, pathguard.Read, cmp.Or(args.Path, t.workspace), searchPath); deny != "" {
		return deny, nil
	}
	// Only a search rooted where an ask rule covers asks; one above it doesn't, whatever it finds.
	deny, escaped, err := t.access.askPath(ctx, t.Name(), rawArgs, t.workspace, pathguard.Read, cmp.Or(args.Path, t.workspace), searchPath, escaped)
	if deny != "" || err != nil {
		return deny, err
	}
	if escaped != nil {
		if deny, err := t.access.authorize(ctx, t.Name(), rawArgs, searchTarget(searchPath), pathguard.Read); deny != "" || err != nil {
			return deny, err
		}
	}
	timeout := cmp.Or(t.timeout, searchTimeout)
	searchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if info, statErr := os.Stat(searchPath); statErr == nil && !info.IsDir() {
		// The refusal above judged the one file.
		denied = nil
		// ripgrep reads any file it is given by name, and would wait at a pipe for the whole time limit.
		if f, err := regularfile.Open(searchCtx, searchPath); err == nil {
			f.Close()
		} else if errors.Is(err, regularfile.ErrNotRegular) {
			return "", err
		}
	}

	// Resolve output mode.
	outputMode := "files_with_matches"
	if args.OutputMode != "" {
		outputMode = args.OutputMode
	}

	// 0 shows every result.
	headLimit := 250
	if args.HeadLimit != nil && *args.HeadLimit >= 0 {
		headLimit = *args.HeadLimit
	}

	offset := 0
	if args.Offset != nil && *args.Offset > 0 {
		offset = *args.Offset
	}

	var out string
	if rgPath, lookErr := exec.LookPath("rg"); lookErr == nil {
		out, err = t.executeRipgrep(searchCtx, rgPath, args, searchPath, outputMode, headLimit, offset, denied)
	} else {
		out, err = t.executeFallback(searchCtx, args, searchPath, outputMode, headLimit, offset, denied)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil {
		return "", err
	}
	out = withSearchNote(out, denied.SearchNote(searchPath))
	if searchCtx.Err() != nil {
		out = withSearchNote(out, searchCutOffNote(timeout))
	}
	return out, nil
}

func (t *GrepTool) executeRipgrep(ctx context.Context, rgPath string, args grepArgs, searchPath, outputMode string, headLimit, offset int, denied pathguard.Rules) (string, error) {
	// Buffered reads count NULs as line breaks like the fallback; mmap does not.
	rgArgs := []string{"--color=never", "--hidden", "--no-mmap"}
	for _, dir := range vcsDirs {
		rgArgs = append(rgArgs, "--glob", "!"+dir)
	}
	contextLines := resolveContextLines(args)
	switch outputMode {
	case "files_with_matches":
		rgArgs = append(rgArgs, "--files-with-matches", "--null")
	case "count":
		rgArgs = append(rgArgs, "--count", "--with-filename", "--null")
	default:
		// JSON gives each line whole and says whether it matched, which the rows are built from.
		rgArgs = append(rgArgs, "--json", "--line-number")
		if contextLines.after > 0 {
			rgArgs = append(rgArgs, fmt.Sprintf("-A%d", contextLines.after))
		}
		if contextLines.before > 0 {
			rgArgs = append(rgArgs, fmt.Sprintf("-B%d", contextLines.before))
		}
		// No file needs more matches than the page shows, and one more says the page left some out.
		if headLimit > 0 {
			rgArgs = append(rgArgs, fmt.Sprintf("--max-count=%d", offset+headLimit+1))
		}
	}
	if args.CaseInsens != nil && *args.CaseInsens {
		rgArgs = append(rgArgs, "-i")
	}
	if args.Glob != "" {
		rgArgs = append(rgArgs, "--glob", args.Glob)
	}
	if args.FileType != "" {
		rgArgs = append(rgArgs, "--type", args.FileType)
	}
	if args.Multiline != nil && *args.Multiline {
		rgArgs = append(rgArgs, "-U", "--multiline-dotall")
	}
	// -e and -- keep a pattern or path that starts with a dash from reading as an option, such as --pre=<program>.
	rgArgs = append(rgArgs, "-e", args.Pattern, "--", searchPath)

	cmd := exec.CommandContext(ctx, rgPath, rgArgs...)
	cmd.Dir = t.workspace
	cmd.Env = env.Child()

	out, err := cmd.Output()
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		// What rg printed before it was stopped still holds, up to its last whole record.
		end := byte('\n')
		if outputMode == "files_with_matches" {
			end = 0
		}
		out, err = out[:bytes.LastIndexByte(out, end)+1], nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		exitErr, ok := errors.AsType[*exec.ExitError](err)
		if !ok {
			return "", err
		}
		if exitErr.ExitCode() != 1 {
			return fmt.Sprintf("ripgrep error (exit %d): %s", exitErr.ExitCode(), string(exitErr.Stderr)), nil
		}
		out = nil
	}

	var found grep.Result
	switch outputMode {
	case "files_with_matches":
		for p := range strings.SplitSeq(string(out), "\x00") {
			if p == "" || denied.SearchDenied(p) {
				continue
			}
			hit := grep.Hit{Path: p}
			if info, err := os.Stat(p); err == nil {
				hit.Modified = info.ModTime()
			}
			found.Files = append(found.Files, hit)
		}
	case "count":
		for _, c := range grep.RipgrepCounts(out) {
			if !denied.SearchDenied(c.Path) {
				found.Counts = append(found.Counts, c)
			}
		}
	default:
		found.Rows = searchRows(denied, grep.RipgrepRows(out, contextLines.before > 0 || contextLines.after > 0))
	}
	return t.view(args, searchPath, offset, headLimit).show(outputMode, found), nil
}

// searchRows drops the rows of files a deny rule covers, and a "--" that leaves at an end or doubled.
func searchRows(denied pathguard.Rules, rows []grep.Row) []grep.Row {
	if len(denied) == 0 {
		return rows
	}
	judged := map[string]bool{}
	var kept []grep.Row
	for _, row := range rows {
		if row.Path != "" {
			covered, ok := judged[row.Path]
			if !ok {
				covered = denied.SearchDenied(row.Path)
				judged[row.Path] = covered
			}
			if covered {
				continue
			}
		}
		if row.Path == "" && (len(kept) == 0 || kept[len(kept)-1].Path == "") {
			continue
		}
		kept = append(kept, row)
	}
	if len(kept) > 0 && kept[len(kept)-1].Path == "" {
		kept = kept[:len(kept)-1]
	}
	return kept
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

// vcsDirs are the version control folders a search leaves out.
var vcsDirs = []string{".git", ".svn", ".hg", ".bzr", ".jj", ".sl"}

// inVCSDir reports whether path, under root, is inside a version control folder.
func inVCSDir(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(strings.Split(filepath.ToSlash(rel), "/"), func(part string) bool { return slices.Contains(vcsDirs, part) })
}

func (t *GrepTool) executeFallback(ctx context.Context, args grepArgs, searchPath, outputMode string, headLimit, offset int, denied pathguard.Rules) (string, error) {
	lines := resolveContextLines(args)
	m, err := grep.Compile(args.Pattern, grep.Options{
		Mode:       outputMode,
		IgnoreCase: args.CaseInsens != nil && *args.CaseInsens,
		Multiline:  args.Multiline != nil && *args.Multiline,
		Before:     lines.before,
		After:      lines.after,
	})
	if err != nil {
		return "", err
	}
	globPattern := filepath.ToSlash(args.Glob)
	if globPattern != "" && !doublestar.ValidatePattern(globPattern) {
		return "", fmt.Errorf("invalid glob: %q", args.Glob)
	}
	var fileType *grepType
	if args.FileType != "" {
		if fileType, err = newGrepType(args.FileType); err != nil {
			return "", err
		}
	}

	var files []grep.File
	collect := func(path string, info os.FileInfo) error {
		if inVCSDir(searchPath, path) {
			return nil
		}
		if globPattern != "" && !grepGlobMatches(globPattern, t.workspace, path) {
			return nil
		}
		if fileType != nil && !fileType.matches(info.Name()) {
			return nil
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			if info, err = os.Stat(path); err != nil {
				//nolint:nilerr // A broken link has nothing to search.
				return nil
			}
		}
		// A pipe or device could block the search for good.
		if info.Mode().IsRegular() {
			files = append(files, grep.File{Path: path, Size: info.Size(), Modified: info.ModTime(), Named: path == searchPath})
		}
		return nil
	}
	var listErr error
	if listed, ok := gitListedFiles(ctx, searchPath); ok {
		listErr = searchListed(ctx, listed, denied, collect)
	} else {
		listErr = filepath.WalkDir(searchPath, func(path string, d fs.DirEntry, err error) error {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if err != nil {
				//nolint:nilerr // A search skips inaccessible paths.
				return nil
			}
			if denied.WalkDenied(path, symlinkInfo(d)) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				// A search that names a skipped directory, such as a gitignored node_modules, still reads it.
				if path != searchPath && (skipDirs[d.Name()] || slices.Contains(vcsDirs, d.Name())) {
					return filepath.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil {
				//nolint:nilerr // A file removed mid-walk has nothing left to search.
				return nil
			}
			return collect(path, info)
		})
	}
	// A search cut off at its deadline still returns what it found.
	if listErr != nil && !errors.Is(listErr, context.DeadlineExceeded) {
		return "", listErr
	}

	found, err := m.Search(ctx, files, offset, headLimit)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return "", err
	}
	return t.view(args, searchPath, offset, headLimit).show(outputMode, found), nil
}

// gitListedFiles lists what a search of dir reads in a git work tree, as ripgrep reads one: the files .gitignore doesn't cover, tracked or not, sorted. It reports false outside a work tree, or when git lists nothing, as for a folder .gitignore covers, which a walk then reads since the search named it.
func gitListedFiles(ctx context.Context, dir string) ([]string, bool) {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, false
	}
	inside, err := gitrepo.Output(ctx, dir, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(inside) != "true" {
		return nil, false
	}
	// ripgrep reads .gitignore, not the index, so it passes over a tracked file .gitignore covers.
	var ignored string
	var ignoredErr error
	listedIgnored := make(chan struct{})
	go func() {
		defer close(listedIgnored)
		ignored, ignoredErr = gitrepo.Output(ctx, dir, "ls-files", "-z", "--cached", "--ignored", "--exclude-standard")
	}()
	out, err := gitrepo.Output(ctx, dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	<-listedIgnored
	if err != nil || ignoredErr != nil {
		return nil, false
	}
	skip := map[string]bool{}
	for rel := range strings.SplitSeq(ignored, "\x00") {
		skip[rel] = true
	}
	var files []string
	for rel := range strings.SplitSeq(out, "\x00") {
		// An uninitialized submodule lists itself as ./, which searchListed would otherwise read again until the deadline.
		if file := filepath.Join(dir, filepath.FromSlash(rel)); rel != "" && !skip[rel] && file != filepath.Clean(dir) {
			files = append(files, file)
		}
	}
	if len(files) == 0 {
		return nil, false
	}
	slices.Sort(files)
	// An unmerged file is listed once per stage.
	return slices.Compact(files), true
}

// searchListed searches the files git listed, and the repositories nested among them, which git lists as folders and ripgrep reads as their own .gitignore says.
func searchListed(ctx context.Context, files []string, denied pathguard.Rules, search func(string, os.FileInfo) error) error {
	for _, path := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil || denied.WalkDenied(path, info) {
			continue
		}
		if info.IsDir() {
			if nested, ok := gitListedFiles(ctx, path); ok {
				if err := searchListed(ctx, nested, denied, search); err != nil {
					return err
				}
			}
			continue
		}
		if err := search(path, info); err != nil {
			return err
		}
	}
	return nil
}

// grepType matches a file's name against the globs of one of ripgrep's file types.
type grepType struct {
	names map[string]bool
	// endings hold what follows the * of a glob with no other pattern, such as .go of *.go.
	endings map[string]bool
	globs   []string
}

// newGrepType is the file type ripgrep names name, every type for "all"; as in ripgrep, a name it doesn't know fails.
func newGrepType(name string) (*grepType, error) {
	globs := rgFileTypes[name]
	if name == "all" {
		for _, more := range rgFileTypes {
			globs = append(globs, more...)
		}
	} else if globs == nil {
		return nil, fmt.Errorf("unrecognized file type: %s", name)
	}
	t := &grepType{names: map[string]bool{}, endings: map[string]bool{}}
	for _, glob := range globs {
		ending, wild := strings.CutPrefix(glob, "*")
		switch {
		case !strings.ContainsAny(glob, `*?[{\`):
			t.names[glob] = true
		case wild && !strings.ContainsAny(ending, `*?[{\`):
			t.endings[ending] = true
		default:
			t.globs = append(t.globs, glob)
		}
	}
	return t, nil
}

// matches reports whether a file's name matches, case-sensitively as in ripgrep.
func (t *grepType) matches(name string) bool {
	if t.names[name] {
		return true
	}
	for i := range len(name) {
		if t.endings[name[i:]] {
			return true
		}
	}
	return slices.ContainsFunc(t.globs, func(glob string) bool {
		matched, _ := doublestar.Match(glob, name)
		return matched
	})
}
