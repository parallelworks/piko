package code

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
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
		// The refusal above judged the one file.
		denied = nil
	}

	// Resolve output mode.
	outputMode := "files_with_matches"
	if args.OutputMode != "" {
		outputMode = args.OutputMode
	}

	// 0 shows every result, as in Claude Code.
	headLimit := 250
	if args.HeadLimit != nil && *args.HeadLimit >= 0 {
		headLimit = *args.HeadLimit
	}

	offset := 0
	if args.Offset != nil && *args.Offset > 0 {
		offset = *args.Offset
	}

	timeout := cmp.Or(t.timeout, searchTimeout)
	searchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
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
	out = withSearchNote(out, denied.searchNote(searchPath))
	if searchCtx.Err() != nil {
		out = withSearchNote(out, searchCutOffNote(timeout))
	}
	return out, nil
}

func (t *GrepTool) executeRipgrep(ctx context.Context, rgPath string, args grepArgs, searchPath, outputMode string, headLimit, offset int, denied pathRules) (string, error) {
	// As in Claude Code's Grep, hidden files are searched and version control folders aren't.
	rgArgs := []string{"--color=never", "--hidden"}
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
		// JSON gives each line whole and says whether it matched, which the rows are built from as Claude Code builds them.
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
	cmd.Env = childEnv()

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

	var found grepFound
	switch outputMode {
	case "files_with_matches":
		for p := range strings.SplitSeq(string(out), "\x00") {
			if p == "" || denied.searchDenied(p) {
				continue
			}
			hit := grepHit{path: p}
			if info, err := os.Stat(p); err == nil {
				hit.modified = info.ModTime()
			}
			found.files = append(found.files, hit)
		}
	case "count":
		for _, c := range ripgrepCounts(out) {
			if !denied.searchDenied(c.path) {
				found.counts = append(found.counts, c)
			}
		}
	default:
		found.rows = denied.searchRows(ripgrepRows(out, contextLines.before > 0 || contextLines.after > 0))
	}
	return t.view(args, searchPath, offset, headLimit).show(outputMode, found), nil
}

// ripgrepCounts reads rg --count --with-filename --null: each file's path, a NUL, and how many lines matched.
func ripgrepCounts(out []byte) []grepCount {
	var counts []grepCount
	for len(out) > 0 {
		path, rest, ok := bytes.Cut(out, []byte{0})
		if !ok {
			break
		}
		count, after, _ := bytes.Cut(rest, []byte("\n"))
		if n, err := strconv.Atoi(string(bytes.TrimPrefix(count, []byte(":")))); err == nil && n > 0 {
			counts = append(counts, grepCount{path: string(path), n: n})
		}
		out = after
	}
	return counts
}

// rgText is a path or lines in rg's JSON: UTF-8 text, or base64 bytes when they aren't valid UTF-8.
type rgText struct {
	Text  *string `json:"text"`
	Bytes []byte  `json:"bytes"`
}

func (t rgText) String() string {
	if t.Text != nil {
		return *t.Text
	}
	return string(t.Bytes)
}

// ripgrepRows builds a content search's rows from rg --json as Claude Code's Grep builds its lines.
func ripgrepRows(out []byte, separate bool) []grepRow {
	var rows, file []grepRow
	lastPath, lastLine := "", 0
	for line := range bytes.Lines(out) {
		var event struct {
			Type string `json:"type"`
			Data struct {
				Path         rgText `json:"path"`
				Lines        rgText `json:"lines"`
				LineNumber   int    `json:"line_number"`
				BinaryOffset *int   `json:"binary_offset"`
			} `json:"data"`
		}
		if !bytes.HasPrefix(line, []byte("{")) || json.Unmarshal(line, &event) != nil {
			continue
		}
		data := event.Data
		switch event.Type {
		case "begin":
			file = nil
		case "end":
			rows = append(rows, file...)
			// rg read a binary file it was given with each NUL as a line break, and says where the first was.
			if data.BinaryOffset != nil && len(file) > 0 {
				rows = append(rows, grepRow{path: data.Path.String(), sep: ':', text: binaryMatchNote(*data.BinaryOffset)})
			}
			file = nil
		case "match", "context":
			path, n := data.Path.String(), data.LineNumber
			if separate && lastPath != "" && (path != lastPath || n > lastLine+1) {
				file = append(file, grepRow{})
			}
			match, sep := event.Type == "match", byte('-')
			if match {
				sep = ':'
			}
			text := strings.TrimSuffix(data.Lines.String(), "\n")
			// A multiline match covers several lines, each shown on its own.
			parts := strings.Split(text, "\n")
			for i, part := range parts {
				file = append(file, grepRow{path: path, n: n + i, sep: sep, text: grepLine([]byte(part), match)})
			}
			lastPath, lastLine = path, n+len(parts)-1
		}
	}
	// A search cut off at its deadline ends mid-file.
	return append(rows, file...)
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

const binarySniffBytes = 8000

// vcsDirs are the version control folders a search leaves out, the list Claude Code's Grep passes ripgrep.
var vcsDirs = []string{".git", ".svn", ".hg", ".bzr", ".jj", ".sl"}

// inVCSDir reports whether path, under root, is inside a version control folder.
func inVCSDir(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(strings.Split(filepath.ToSlash(rel), "/"), func(part string) bool { return slices.Contains(vcsDirs, part) })
}

func (t *GrepTool) executeFallback(ctx context.Context, args grepArgs, searchPath, outputMode string, headLimit, offset int, denied pathRules) (string, error) {
	m, err := newGrepMatcher(args, outputMode)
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

	var files []grepFile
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
			files = append(files, grepFile{path: path, size: info.Size(), modified: info.ModTime()})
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
			if denied.walkDenied(path, symlinkInfo(d)) {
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

	// Count and files modes show totals and an order over every file, so only content mode stops at the page's end.
	need := math.MaxInt
	if outputMode == "content" && headLimit > 0 {
		need = offset + headLimit + 1
	}
	separate := m.before > 0 || m.after > 0
	var found grepFound
	err = inOrder(ctx, len(files), func(ctx context.Context, i int) grepFileResult {
		// A file named outright is searched whatever its content, e.g. a saved paste.
		return m.search(ctx, files[i], files[i].path == searchPath, need)
	}, func(r grepFileResult) bool {
		switch {
		case r.count == 0:
		case outputMode == "count":
			found.counts = append(found.counts, grepCount{path: r.file.path, n: r.count})
		case outputMode == "files_with_matches":
			found.files = append(found.files, grepHit{path: r.file.path, modified: r.file.modified})
		default:
			if separate && len(found.rows) > 0 {
				found.rows = append(found.rows, grepRow{})
			}
			found.rows = append(found.rows, r.rows...)
		}
		return len(found.rows) < need
	})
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
	inside, err := runGitCmd(ctx, dir, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(inside) != "true" {
		return nil, false
	}
	// ripgrep reads .gitignore, not the index, so it passes over a tracked file .gitignore covers.
	var ignored string
	var ignoredErr error
	listedIgnored := make(chan struct{})
	go func() {
		defer close(listedIgnored)
		ignored, ignoredErr = runGitCmd(ctx, dir, "ls-files", "-z", "--cached", "--ignored", "--exclude-standard")
	}()
	out, err := runGitCmd(ctx, dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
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
func searchListed(ctx context.Context, files []string, denied pathRules, search func(string, os.FileInfo) error) error {
	for _, path := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil || denied.walkDenied(path, info) {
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
