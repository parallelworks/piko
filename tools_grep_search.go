package code

import (
	"bufio"
	"bytes"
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
	spans         bool
	mode          string
	before, after int
	numbers       bool
}

type grepFile struct {
	path string
	size int64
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
		mode:      mode,
		numbers:   args.LineNums == nil || *args.LineNums,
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

// search returns what a search shows of one file, at most need lines.
func (m *grepMatcher) search(ctx context.Context, f grepFile, rel string, named bool, need int) []string {
	out := &grepOutput{m: m, rel: rel, need: need}
	if m.spans || f.size <= wholeReadMax {
		if f.size > wholeReadMax {
			select {
			case bigReads <- struct{}{}:
			case <-ctx.Done():
				return nil
			}
			defer func() { <-bigReads }()
		}
		data, ok := readText(f, named)
		if !ok {
			return nil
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
		return nil
	}
	defer file.Close()
	r := bufio.NewReaderSize(file, 64<<10)
	if head, _ := r.Peek(binarySniffBytes); !named && looksBinary(head) {
		return nil
	}
	out.lines(ctx, linesFrom(r), nil)
	return out.result()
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

// grepOutput builds what a search shows of one file, in ripgrep's format.
type grepOutput struct {
	m     *grepMatcher
	rel   string
	need  int
	shown []string
	count int
	// last is the number of the last line shown, which a gap after puts a "--" between.
	last int
	// afterLeft is how many lines after a match still show; held are the lines before the next that may.
	afterLeft int
	held      []grepHeldLine
}

type grepHeldLine struct {
	n    int
	text string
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
			o.show(h.n, h.text, '-')
		}
		o.held = o.held[:0]
		o.show(n, string(text), ':')
		o.afterLeft = m.after
	case o.afterLeft > 0:
		o.afterLeft--
		o.show(n, string(text), '-')
	case m.before > 0:
		if len(o.held) == m.before {
			o.held = slices.Delete(o.held, 0, 1)
		}
		o.held = append(o.held, grepHeldLine{n, string(text)})
	}
	return len(o.shown) < o.need
}

func (o *grepOutput) show(n int, text string, sep byte) {
	if (o.m.before > 0 || o.m.after > 0) && o.last > 0 && n > o.last+1 {
		o.shown = append(o.shown, "--")
	}
	o.last = n
	var b strings.Builder
	b.WriteString(o.rel)
	b.WriteByte(sep)
	if o.m.numbers {
		b.WriteString(strconv.Itoa(n))
		b.WriteByte(sep)
	}
	b.WriteString(text)
	o.shown = append(o.shown, b.String())
}

func (o *grepOutput) result() []string {
	if o.count == 0 {
		return nil
	}
	switch o.m.mode {
	case "files_with_matches":
		return []string{o.rel}
	case "count":
		return []string{o.rel + ":" + strconv.Itoa(o.count)}
	}
	return o.shown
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

// pageGrepLines pages a search's output lines as the ripgrep path pages its output.
func pageGrepLines(lines []string, offset, headLimit int) string {
	if len(lines) == 0 {
		return "No matches found."
	}
	if offset >= len(lines) {
		return "No results after applying offset."
	}
	page := lines[offset:]
	more := len(page) > headLimit
	page = page[:min(len(page), headLimit)]
	out := strings.Join(page, "\n") + "\n"
	if more {
		out += fmt.Sprintf("... (showing %d results, more available)\n", headLimit)
	}
	return out
}
