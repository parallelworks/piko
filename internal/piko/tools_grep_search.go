package piko

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/grep"
)

// grepGlobMatches matches as ripgrep run in root: a glob without a slash the name, one with a slash the path from root.
func grepGlobMatches(glob, root, path string) bool {
	pattern, excludes := strings.CutPrefix(glob, "!")
	subject := filepath.Base(path)
	if strings.Contains(pattern, "/") {
		if rel, err := filepath.Rel(root, path); err == nil && filepath.IsLocal(rel) {
			path = rel
		}
		pattern, subject = strings.TrimPrefix(pattern, "/"), strings.TrimPrefix(filepath.ToSlash(path), "/")
	}
	matched, _ := doublestar.Match(pattern, subject)
	return matched != excludes
}

// grepView shows what a search found.
type grepView struct {
	workspace, canonical string
	// single is set when the search named one file, whose lines show without its path.
	single  bool
	numbers bool
	offset  int
	// limit is the most results shown, or 0 for all.
	limit int
}

func (t *GrepTool) view(args grepArgs, searchPath string, offset, limit int) grepView {
	info, err := os.Stat(searchPath)
	return grepView{
		workspace: t.workspace, canonical: fspath.Canonicalize(t.workspace),
		single:  err == nil && !info.IsDir(),
		numbers: args.LineNums == nil || *args.LineNums,
		offset:  offset, limit: limit,
	}
}

func (v grepView) show(mode string, found grep.Result) string {
	switch mode {
	case "content":
		return v.content(found.Rows)
	case "count":
		return v.counts(found.Counts)
	}
	return v.files(found.Files)
}

func (v grepView) content(rows []grep.Row) string {
	page, paging := grepPage(rows, v.offset, v.limit)
	lines := make([]string, len(page))
	for i, row := range page {
		lines[i] = v.row(row)
	}
	text := strings.Join(lines, "\n")
	if text == "" {
		text = "No matches found"
		if v.offset > 0 && len(rows) > 0 {
			text = "No entries at this offset"
		}
	}
	if paging != "" {
		text += "\n\n[Showing results with pagination = " + paging + "]"
	}
	return text
}

func (v grepView) row(row grep.Row) string {
	if row.Path == "" {
		return "--"
	}
	var b strings.Builder
	if !v.single {
		b.WriteString(v.path(row.Path))
		b.WriteByte(row.Sep)
	}
	if row.Number > 0 && v.numbers {
		b.WriteString(strconv.Itoa(row.Number))
		b.WriteByte(row.Sep)
	}
	b.WriteString(row.Text)
	return b.String()
}

func (v grepView) counts(counts []grep.Count) string {
	total := 0
	for _, c := range counts {
		total += c.N
	}
	page, paging := grepPage(counts, v.offset, v.limit)
	lines := make([]string, len(page))
	for i, c := range page {
		lines[i] = v.path(c.Path) + ":" + strconv.Itoa(c.N)
	}
	text := strings.Join(lines, "\n")
	if text == "" {
		text = "No matches found"
		if total > 0 {
			text = "No entries at this offset"
		}
	}
	text += fmt.Sprintf("\n\nFound %d total %s across %d %s.", total, grepPlural(total, "occurrence"), len(counts), grepPlural(len(counts), "file"))
	if paging != "" {
		text += " with pagination = " + paging
	}
	return text
}

// files lists the files that matched, the most recently changed first.
func (v grepView) files(hits []grep.Hit) string {
	slices.SortStableFunc(hits, func(a, b grep.Hit) int {
		return cmp.Or(b.Modified.Compare(a.Modified), strings.Compare(a.Path, b.Path))
	})
	page, paging := grepPage(hits, v.offset, v.limit)
	if len(page) == 0 {
		if v.offset > 0 && len(hits) > 0 {
			return "No entries at this offset. [Showing results with pagination = " + paging + "]"
		}
		return "No files found"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Found %d %s", len(page), grepPlural(len(page), "file"))
	if paging != "" {
		b.WriteString(" " + paging)
	}
	for _, h := range page {
		b.WriteString("\n" + v.path(h.Path))
	}
	return b.String()
}

// path is p from the workspace, or whole when it is outside.
func (v grepView) path(p string) string {
	for _, base := range []string{v.workspace, v.canonical} {
		if fspath.Within(base, p) {
			rel, _ := filepath.Rel(base, p)
			return rel
		}
	}
	return p
}

// grepPage is items from offset on, at most limit of them, and the words for the paging that applied.
func grepPage[T any](items []T, offset, limit int) ([]T, string) {
	var page []T
	if offset < len(items) {
		page = items[offset:]
	}
	var paging []string
	if limit > 0 && len(page) > limit {
		page = page[:limit]
		paging = append(paging, "limit: "+strconv.Itoa(limit))
	}
	if offset > 0 {
		paging = append(paging, "offset: "+strconv.Itoa(offset))
	}
	return page, strings.Join(paging, ", ")
}

func grepPlural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
