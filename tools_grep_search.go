package code

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"regexp"
	"regexp/syntax"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"

	"github.com/bmatcuk/doublestar/v4"
)

// wholeReadMax is the largest file a search reads whole, so one pass can rule it out; a larger one streams by line.
const wholeReadMax = 32 << 20

// grepChunk is how much of a large file one goroutine checks for a match, so one big file doesn't hold up a search.
const grepChunk = 1 << 20

// bigReads lets the process read one file over wholeReadMax whole at a time, as only a multiline search does.
var bigReads = make(chan struct{}, 1)

// grepLookahead bounds how many files a search reads past the first one it hasn't reported yet.
const grepLookahead = 512

// grepMatcher searches a file as ripgrep does: a line at a time, or over the whole file when matches can span lines.
type grepMatcher struct {
	re *regexp.Regexp
	// wholeFile is set when re run over a whole file finds every file one of its lines matches in, which \A or \z breaks.
	wholeFile bool
	// spans is set for a multiline pattern that can match a newline; each match shows every line it touches.
	spans bool
	// multiline is ripgrep's multiline mode, which reads a file whole before searching it.
	multiline     bool
	mode          string
	before, after int
}

type grepFile struct {
	path     string
	size     int64
	modified time.Time
}

func newGrepMatcher(args grepArgs, mode string) (*grepMatcher, error) {
	// ^ and $ match at line ends, as in ripgrep, which also makes re over a whole file agree with re over each line.
	flags := "m"
	multiline := args.Multiline != nil && *args.Multiline
	if multiline {
		flags += "s"
	}
	if args.CaseInsens != nil && *args.CaseInsens {
		flags += "i"
	}
	expr := "(?" + flags + ")" + args.Pattern
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid regex: %w", err)
	}
	parsed, err := syntax.Parse(expr, syntax.Perl)
	if err != nil {
		return nil, fmt.Errorf("invalid regex: %w", err)
	}
	lines := resolveContextLines(args)
	m := &grepMatcher{
		re:        re,
		wholeFile: !hasRegexpOp(parsed, syntax.OpBeginText, syntax.OpEndText),
		spans:     multiline && matchesNewline(parsed),
		multiline: multiline,
		mode:      mode,
	}
	if mode == "content" {
		m.before, m.after = max(lines.before, 0), max(lines.after, 0)
	}
	return m, nil
}

func hasRegexpOp(re *syntax.Regexp, ops ...syntax.Op) bool {
	return slices.Contains(ops, re.Op) || slices.ContainsFunc(re.Sub, func(sub *syntax.Regexp) bool { return hasRegexpOp(sub, ops...) })
}

// matchesNewline reports whether re can match a newline, without which ripgrep's multiline mode searches by line.
func matchesNewline(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpAnyChar:
		return true
	case syntax.OpLiteral:
		return slices.Contains(re.Rune, '\n')
	case syntax.OpCharClass:
		for i := 0; i+1 < len(re.Rune); i += 2 {
			if re.Rune[i] <= '\n' && '\n' <= re.Rune[i+1] {
				return true
			}
		}
		return false
	}
	return slices.ContainsFunc(re.Sub, matchesNewline)
}

// search returns what a search found in one file, at most need rows of it.
func (m *grepMatcher) search(ctx context.Context, f grepFile, named bool, need int) grepFileResult {
	out := &grepOutput{m: m, file: f, need: need, binaryAt: -1}
	if m.multiline || f.size <= wholeReadMax {
		if f.size > wholeReadMax {
			select {
			case bigReads <- struct{}{}:
			case <-ctx.Done():
				return grepFileResult{}
			}
			defer func() { <-bigReads }()
		}
		data, ok := readText(f, named)
		if !ok {
			return grepFileResult{}
		}
		if named {
			out.binaryAt = nulsToNewlines(data, 0)
		} else if before, _, binary := bytes.Cut(data, []byte{0}); binary {
			// ripgrep skips a binary file it found: in multiline mode wherever its NUL is, and counting it at all.
			if m.multiline || m.mode == "count" || m.wholeFile && !m.re.Match(before) {
				return grepFileResult{}
			}
			out.binaryAt = out.fills(ctx, bytes.NewReader(data))
			return out.result()
		}
		switch {
		case m.spans:
			out.spans(ctx, data)
		case !m.wholeFile:
			out.lines(ctx, linesOf(data), nil)
		case len(data) > grepChunk:
			out.chunks(ctx, data)
		case m.re.Match(data):
			out.lines(ctx, linesOf(data), nil)
		}
		return out.result()
	}
	file, err := os.Open(f.path)
	if err != nil {
		return grepFileResult{}
	}
	defer file.Close()
	if !named {
		if out.binaryAt = out.fills(ctx, file); out.binaryAt >= 0 && m.mode == "count" {
			return grepFileResult{}
		}
		return out.result()
	}
	nuls := &nulLines{r: file, first: -1}
	out.lines(ctx, linesFrom(bufio.NewReaderSize(nuls, 64<<10)), nil)
	out.binaryAt = nuls.first
	return out.result()
}

// rgBufferSize is how much ripgrep's line buffer holds at first; a line longer than it grows it to three times.
const rgBufferSize = 64 << 10

// fills searches a found file a buffer at a time as ripgrep does, stopping before the buffer a NUL arrives in; it returns that NUL's offset, or -1.
func (o *grepOutput) fills(ctx context.Context, r io.Reader) int {
	// ripgrep keeps the lines context may need when it lets go of what it searched, which leaves less room to read.
	keep := max(o.m.before, o.m.after)
	buf := make([]byte, rgBufferSize)
	// base is the offset of buf[0] in the file; buf[searched:end] is read but not yet searched.
	base, searched, end, n := 0, 0, 0, 0
	for {
		if ctx.Err() != nil {
			return -1
		}
		gone := searched
		if keep > 0 {
			gone = max(precedingLines(buf[:searched], keep), o.visited)
		}
		copy(buf, buf[gone:end])
		base, searched, end, o.visited = base+gone, searched-gone, end-gone, 0
		lines, eof := -1, false
		for lines < 0 && !eof {
			if end == len(buf) {
				buf = append(buf, make([]byte, 2*len(buf))...)
			}
			k, err := r.Read(buf[end:])
			read := buf[end : end+k]
			if i := bytes.IndexByte(read, 0); i >= 0 {
				return base + end + i
			}
			end += k
			if i := bytes.LastIndexByte(read, '\n'); i >= 0 {
				lines = end - k + i + 1
			}
			eof = err != nil
		}
		if lines < 0 {
			lines = end
		}
		for searched < lines {
			next := lines
			if i := bytes.IndexByte(buf[searched:lines], '\n'); i >= 0 {
				next = searched + i + 1
			}
			n++
			text := bytes.TrimSuffix(buf[searched:next], []byte("\n"))
			if !o.line(n, text, o.m.re.Match(text)) {
				return -1
			}
			if o.last == n {
				o.visited = next
			}
			searched = next
		}
		if eof {
			return -1
		}
	}
}

// precedingLines is where ripgrep's lines::preceding puts the start of the count lines before buf's last line.
func precedingLines(buf []byte, count int) int {
	pos := len(buf)
	if pos > 0 && buf[pos-1] == '\n' {
		pos--
	}
	for {
		i := bytes.LastIndexByte(buf[:pos], '\n')
		switch {
		case i < 0:
			return 0
		case count == 0:
			return i + 1
		case i == 0:
			return 0
		}
		count--
		pos = i
	}
}

// nulsToNewlines makes each NUL a line break, as ripgrep reads a named binary file; it returns at plus the first's index, or -1.
func nulsToNewlines(data []byte, at int) int {
	first := bytes.IndexByte(data, 0)
	if first < 0 {
		return -1
	}
	for i := first; i < len(data); i++ {
		if data[i] == 0 {
			data[i] = '\n'
		}
	}
	return at + first
}

// nulLines reads r with each NUL as a line break, noting where the first was.
type nulLines struct {
	r     io.Reader
	read  int
	first int
}

func (n *nulLines) Read(p []byte) (int, error) {
	k, err := n.r.Read(p)
	if at := nulsToNewlines(p[:k], n.read); n.first < 0 {
		n.first = at
	}
	n.read += k
	return k, err
}

// readText reads a file whole, but no further than its first 8000 bytes when they mark it binary, as most assets are.
func readText(f grepFile, named bool) ([]byte, bool) {
	file, err := os.Open(f.path)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	size := max(f.size, 0)
	head := make([]byte, min(size, binarySniffBytes), min(size, binarySniffBytes)+1)
	n, err := io.ReadFull(file, head)
	if !named && looksBinary(head[:n]) {
		return nil, false
	}
	if err != nil {
		return head[:n], errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	}
	data := head[:n]
	if size > int64(n) {
		data = make([]byte, n, size+1)
		copy(data, head)
	}
	for {
		if len(data) == cap(data) {
			data = append(data, 0)[:len(data)]
		}
		read, err := file.Read(data[len(data):cap(data)])
		data = data[:len(data)+read]
		if errors.Is(err, io.EOF) {
			return data, true
		}
		if err != nil {
			return nil, false
		}
	}
}

// looksBinary reports a NUL in data's first 8000 bytes, which marks a file binary to ripgrep and git.
func looksBinary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), binarySniffBytes)], 0) >= 0
}

// linesOf yields data's lines, numbered from 1, without their "\n".
func linesOf(data []byte) iter.Seq2[int, []byte] {
	return func(yield func(int, []byte) bool) {
		n := 0
		for line := range bytes.Lines(data) {
			n++
			if !yield(n, bytes.TrimSuffix(line, []byte("\n"))) {
				return
			}
		}
	}
}

// linesFrom yields r's lines as linesOf does, however long, until r ends or fails; each is valid until the next.
func linesFrom(r *bufio.Reader) iter.Seq2[int, []byte] {
	return func(yield func(int, []byte) bool) {
		n := 0
		var long []byte
		for {
			part, err := r.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				long = append(long, part...)
				continue
			}
			line := part
			if len(long) > 0 {
				line = append(long, part...)
				long = line[:0]
			}
			if len(line) == 0 {
				return
			}
			n++
			if !yield(n, bytes.TrimSuffix(line, []byte("\n"))) || err != nil {
				return
			}
		}
	}
}

// grepOutput collects what a search found in one file.
type grepOutput struct {
	m     *grepMatcher
	file  grepFile
	need  int
	rows  []grepRow
	count int
	// binaryAt is where a named file's first NUL is, which makes it binary, or -1.
	binaryAt int
	// last is the number of the last line shown, which a gap after puts a "--" between.
	last int
	// visited is where in fills' buffer the last line shown ends.
	visited int
	// afterLeft is how many lines after a match still show; held are the lines before the next that may.
	afterLeft int
	held      []grepRow
}

// grepFileResult is what a search found in one file: how many lines matched, and in content mode its rows.
type grepFileResult struct {
	file  grepFile
	rows  []grepRow
	count int
}

// lines takes lines, numbered on from *from when set, and reports whether the file still has anything to show.
func (o *grepOutput) lines(ctx context.Context, lines iter.Seq2[int, []byte], from *int) bool {
	start := 0
	if from != nil {
		start = *from
		defer func() { *from = start }()
	}
	for n, line := range lines {
		start++
		if n%(1<<16) == 0 && ctx.Err() != nil {
			return false
		}
		if !o.line(start, line, o.m.re.Match(line)) {
			return false
		}
	}
	return true
}

// chunks checks a large file's chunks for a match in parallel, then reads by line only those that have one.
func (o *grepOutput) chunks(ctx context.Context, data []byte) {
	var parts [][]byte
	for len(data) > 0 {
		end := len(data)
		if end > grepChunk {
			// A chunk ends with a line, so ^ and $ match at its ends as they do in the file.
			end = grepChunk + bytes.IndexByte(data[grepChunk:], '\n') + 1
			if end == grepChunk {
				end = len(data)
			}
		}
		parts = append(parts, data[:end])
		data = data[end:]
	}
	found := make([]bool, len(parts))
	var wg sync.WaitGroup
	for i, part := range parts {
		wg.Go(func() { found[i] = o.m.re.Match(part) })
	}
	wg.Wait()
	n := 0
	for i, part := range parts {
		// A chunk with no match shows nothing unless context reaches into it.
		if !found[i] && o.m.before == 0 && o.afterLeft == 0 {
			n += bytes.Count(part, []byte("\n"))
			continue
		}
		if found[i] {
			if !o.lines(ctx, linesOf(part), &n) {
				return
			}
			continue
		}
		for _, line := range linesOf(part) {
			n++
			if !o.line(n, line, false) {
				return
			}
		}
	}
}

// spans shows the lines each match touches; count is the number of matches, as ripgrep's is in multiline mode.
func (o *grepOutput) spans(ctx context.Context, data []byte) {
	matches := o.m.re.FindAllIndex(data, -1)
	if len(matches) == 0 || o.m.mode != "content" {
		o.count = len(matches)
		return
	}
	j, start := 0, 0
	for n := 1; start < len(data); n++ {
		if n%(1<<16) == 0 && ctx.Err() != nil {
			return
		}
		end, next := len(data), len(data)
		if i := bytes.IndexByte(data[start:], '\n'); i >= 0 {
			end, next = start+i, start+i+1
		}
		// A match touches the lines from its first byte to its last, which for one ending in a newline is that line's.
		for j < len(matches) && max(matches[j][0], matches[j][1]-1) < start {
			j++
		}
		if !o.line(n, data[start:end], j < len(matches) && matches[j][0] <= end) {
			return
		}
		start = next
	}
}

// line takes line n of the file, and reports whether the file still has anything to show.
func (o *grepOutput) line(n int, text []byte, match bool) bool {
	m := o.m
	switch {
	case match:
		o.count++
		switch m.mode {
		case "files_with_matches":
			return false
		case "count":
			return true
		}
		for _, h := range o.held {
			o.show(h)
		}
		o.held = o.held[:0]
		o.show(grepRow{path: o.file.path, n: n, sep: ':', text: grepLine(text, true)})
		o.afterLeft = m.after
	case o.afterLeft > 0:
		o.afterLeft--
		o.show(grepRow{path: o.file.path, n: n, sep: '-', text: grepLine(text, false)})
	case m.before > 0:
		if len(o.held) == m.before {
			o.held = slices.Delete(o.held, 0, 1)
		}
		o.held = append(o.held, grepRow{path: o.file.path, n: n, sep: '-', text: grepLine(text, false)})
	}
	return len(o.rows) < o.need
}

func (o *grepOutput) show(row grepRow) {
	if (o.m.before > 0 || o.m.after > 0) && o.last > 0 && row.n > o.last+1 {
		o.rows = append(o.rows, grepRow{})
	}
	o.last = row.n
	o.rows = append(o.rows, row)
}

func (o *grepOutput) result() grepFileResult {
	if o.count == 0 {
		return grepFileResult{}
	}
	rows := o.rows
	// After the lines of a binary file it was given, ripgrep says where the file's first NUL was.
	if o.binaryAt >= 0 && len(rows) > 0 {
		rows = append(rows, grepRow{path: o.file.path, sep: ':', text: binaryMatchNote(o.binaryAt)})
	}
	return grepFileResult{file: o.file, rows: rows, count: o.count}
}

// binaryMatchNote is what ripgrep says after the lines of a binary file it was given.
func binaryMatchNote(at int) string {
	return fmt.Sprintf(`binary file matches (found "\0" byte around offset %d)`, at)
}

// grepLineMax is the longest line a search shows, counted as a JavaScript string's length is; a longer one is left out.
const grepLineMax = 500

// grepLine is a line as a search shows it: without a carriage return at its end, and named only when too long.
func grepLine(text []byte, match bool) string {
	text = bytes.ToValidUTF8(bytes.TrimSuffix(text, []byte("\r")), []byte("\uFFFD"))
	// No line of grepLineMax bytes or fewer can be longer than that in UTF-16 units.
	if len(text) > grepLineMax {
		units := 0
		for _, r := range string(text) {
			if units += utf16.RuneLen(r); units > grepLineMax {
				if match {
					return "[Omitted long matching line]"
				}
				return "[Omitted long context line]"
			}
		}
	}
	return string(text)
}

// inOrder runs work on 0..n-1 in parallel and passes each result to take in order; take returning false stops it.
func inOrder[T any](ctx context.Context, n int, work func(context.Context, int) T, take func(T) bool) error {
	inner, cancel := context.WithCancel(ctx)
	// A worker takes an index only while fewer than grepLookahead results wait, so the index's slot is free by then.
	window := make(chan struct{}, grepLookahead)
	slots := make([]chan T, min(n, grepLookahead))
	for i := range slots {
		slots[i] = make(chan T, 1)
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), n) {
		wg.Go(func() {
			for {
				select {
				case window <- struct{}{}:
				case <-inner.Done():
					return
				}
				i := int(next.Add(1) - 1)
				if i >= n {
					<-window
					return
				}
				slots[i%len(slots)] <- work(inner, i)
			}
		})
	}
	defer func() {
		cancel()
		wg.Wait()
	}()
	for i := range n {
		var v T
		select {
		case v = <-slots[i%len(slots)]:
		case <-ctx.Done():
			return ctx.Err()
		}
		<-window
		if !take(v) {
			return nil
		}
	}
	return nil
}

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

// grepRow is a row of a content search: a line of a file, a note about one (n 0), or a "--" between groups (no path).
type grepRow struct {
	path string
	n    int
	sep  byte
	text string
}

type grepCount struct {
	path string
	n    int
}

type grepHit struct {
	path     string
	modified time.Time
}

// grepFound is what a search found, before it is paged and shown.
type grepFound struct {
	rows   []grepRow
	counts []grepCount
	files  []grepHit
}

// grepView shows what a search found as Claude Code's Grep shows it.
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
		workspace: t.workspace, canonical: canonicalizePath(t.workspace),
		single:  err == nil && !info.IsDir(),
		numbers: args.LineNums == nil || *args.LineNums,
		offset:  offset, limit: limit,
	}
}

func (v grepView) show(mode string, found grepFound) string {
	switch mode {
	case "content":
		return v.content(found.rows)
	case "count":
		return v.counts(found.counts)
	}
	return v.files(found.files)
}

func (v grepView) content(rows []grepRow) string {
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

func (v grepView) row(row grepRow) string {
	if row.path == "" {
		return "--"
	}
	var b strings.Builder
	if !v.single {
		b.WriteString(v.path(row.path))
		b.WriteByte(row.sep)
	}
	if row.n > 0 && v.numbers {
		b.WriteString(strconv.Itoa(row.n))
		b.WriteByte(row.sep)
	}
	b.WriteString(row.text)
	return b.String()
}

func (v grepView) counts(counts []grepCount) string {
	total := 0
	for _, c := range counts {
		total += c.n
	}
	page, paging := grepPage(counts, v.offset, v.limit)
	lines := make([]string, len(page))
	for i, c := range page {
		lines[i] = v.path(c.path) + ":" + strconv.Itoa(c.n)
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
func (v grepView) files(hits []grepHit) string {
	slices.SortStableFunc(hits, func(a, b grepHit) int {
		return cmp.Or(b.modified.Compare(a.modified), strings.Compare(a.path, b.path))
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
		b.WriteString("\n" + v.path(h.path))
	}
	return b.String()
}

// path is p from the workspace, or whole when it is outside.
func (v grepView) path(p string) string {
	for _, base := range []string{v.workspace, v.canonical} {
		if pathWithin(base, p) {
			rel, _ := filepath.Rel(base, p)
			return rel
		}
	}
	return p
}

// grepPage is items from offset on, at most limit of them, and Claude Code's words for the paging that applied.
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
