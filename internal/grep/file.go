package grep

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"slices"
	"sync"
	"unicode/utf16"
)

// wholeReadMax is the largest file a search reads whole, so one pass can rule it out; a larger one streams by line.
const wholeReadMax = 32 << 20

// chunkSize is how much of a large file one goroutine checks for a match, so one big file doesn't hold up a search.
const chunkSize = 1 << 20

// bigReads lets the process read one file over wholeReadMax whole at a time, as only a multiline search does.
var bigReads = make(chan struct{}, 1)

// search returns what a search found in one file, at most need rows of it.
func (m *Matcher) search(ctx context.Context, f File, need int) fileResult {
	out := &output{m: m, file: f, need: need, binaryAt: -1}
	if m.multiline || f.Size <= wholeReadMax {
		if f.Size > wholeReadMax {
			select {
			case bigReads <- struct{}{}:
			case <-ctx.Done():
				return fileResult{}
			}
			defer func() { <-bigReads }()
		}
		data, ok := readText(f)
		if !ok {
			return fileResult{}
		}
		if f.Named {
			out.binaryAt = nulsToNewlines(data, 0)
		} else if before, _, binary := bytes.Cut(data, []byte{0}); binary {
			// ripgrep skips a binary file it found: in multiline mode wherever its NUL is, and counting it at all.
			if m.multiline || m.mode == "count" || m.wholeFile && !m.re.Match(before) {
				return fileResult{}
			}
			out.binaryAt = out.fills(ctx, bytes.NewReader(data))
			return out.result()
		}
		switch {
		case m.spans:
			out.spans(ctx, data)
		case !m.wholeFile:
			out.lines(ctx, linesOf(data), nil)
		case len(data) > chunkSize:
			out.chunks(ctx, data)
		case m.re.Match(data):
			out.lines(ctx, linesOf(data), nil)
		}
		return out.result()
	}
	file, err := os.Open(f.Path)
	if err != nil {
		return fileResult{}
	}
	defer file.Close()
	if !f.Named {
		if out.binaryAt = out.fills(ctx, file); out.binaryAt >= 0 && m.mode == "count" {
			return fileResult{}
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
func (o *output) fills(ctx context.Context, r io.Reader) int {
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

const binarySniffBytes = 8000

// readText reads a file whole, but no further than its first 8000 bytes when they mark it binary, as most assets are.
func readText(f File) ([]byte, bool) {
	file, err := os.Open(f.Path)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	size := max(f.Size, 0)
	head := make([]byte, min(size, binarySniffBytes), min(size, binarySniffBytes)+1)
	n, err := io.ReadFull(file, head)
	if !f.Named && looksBinary(head[:n]) {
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

// output collects what a search found in one file.
type output struct {
	m     *Matcher
	file  File
	need  int
	rows  []Row
	count int
	// binaryAt is where a named file's first NUL is, which makes it binary, or -1.
	binaryAt int
	// last is the number of the last line shown, which a gap after puts a "--" between.
	last int
	// visited is where in fills' buffer the last line shown ends.
	visited int
	// afterLeft is how many lines after a match still show; held are the lines before the next that may.
	afterLeft int
	held      []Row
}

// fileResult is what a search found in one file: how many lines matched, and in content mode its rows.
type fileResult struct {
	file  File
	rows  []Row
	count int
}

// lines takes lines, numbered on from *from when set, and reports whether the file still has anything to show.
func (o *output) lines(ctx context.Context, lines iter.Seq2[int, []byte], from *int) bool {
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
func (o *output) chunks(ctx context.Context, data []byte) {
	var parts [][]byte
	for len(data) > 0 {
		end := len(data)
		if end > chunkSize {
			// A chunk ends with a line, so ^ and $ match at its ends as they do in the file.
			end = chunkSize + bytes.IndexByte(data[chunkSize:], '\n') + 1
			if end == chunkSize {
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
func (o *output) spans(ctx context.Context, data []byte) {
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
func (o *output) line(n int, text []byte, match bool) bool {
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
		o.show(Row{Path: o.file.Path, Number: n, Sep: ':', Text: lineText(text, true)})
		o.afterLeft = m.after
	case o.afterLeft > 0:
		o.afterLeft--
		o.show(Row{Path: o.file.Path, Number: n, Sep: '-', Text: lineText(text, false)})
	case m.before > 0:
		if len(o.held) == m.before {
			o.held = slices.Delete(o.held, 0, 1)
		}
		o.held = append(o.held, Row{Path: o.file.Path, Number: n, Sep: '-', Text: lineText(text, false)})
	}
	return len(o.rows) < o.need
}

func (o *output) show(row Row) {
	if (o.m.before > 0 || o.m.after > 0) && o.last > 0 && row.Number > o.last+1 {
		o.rows = append(o.rows, Row{})
	}
	o.last = row.Number
	o.rows = append(o.rows, row)
}

func (o *output) result() fileResult {
	if o.count == 0 {
		return fileResult{}
	}
	rows := o.rows
	// After the lines of a binary file it was given, ripgrep says where the file's first NUL was.
	if o.binaryAt >= 0 && len(rows) > 0 {
		rows = append(rows, Row{Path: o.file.Path, Sep: ':', Text: binaryMatchNote(o.binaryAt)})
	}
	return fileResult{file: o.file, rows: rows, count: o.count}
}

// binaryMatchNote is what ripgrep says after the lines of a binary file it was given.
func binaryMatchNote(at int) string {
	return fmt.Sprintf(`binary file matches (found "\0" byte around offset %d)`, at)
}

// lineMax is the longest line a search shows, counted as a JavaScript string's length is; a longer one is left out.
const lineMax = 500

// lineText is a line as a search shows it: without a carriage return at its end, and named only when too long.
func lineText(text []byte, match bool) string {
	text = bytes.ToValidUTF8(bytes.TrimSuffix(text, []byte("\r")), []byte("\uFFFD"))
	// No line of lineMax bytes or fewer can be longer than that in UTF-16 units.
	if len(text) > lineMax {
		units := 0
		for _, r := range string(text) {
			if units += utf16.RuneLen(r); units > lineMax {
				if match {
					return "[Omitted long matching line]"
				}
				return "[Omitted long context line]"
			}
		}
	}
	return string(text)
}
