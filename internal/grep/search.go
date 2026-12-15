// Package grep searches caller-selected files in Go and decodes ripgrep's output
// into the same results. The caller handles path policy, paging and display.
package grep

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"regexp/syntax"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// File is a regular file the caller has approved for reading.
type File struct {
	Path     string
	Size     int64
	Modified time.Time
	// Named files are searched even when binary, unlike files found in a directory.
	Named bool
}

// Row is a line of a file, a note about one (Number 0), or a "--" between groups (no Path).
type Row struct {
	Path   string
	Number int
	Sep    byte
	Text   string
}

type Count struct {
	Path string
	N    int
}

type Hit struct {
	Path     string
	Modified time.Time
}

// Result holds the rows, counts or matching files before paging.
type Result struct {
	Rows   []Row
	Counts []Count
	Files  []Hit
}

type Options struct {
	Mode          string // "content", "count" or "files_with_matches"
	IgnoreCase    bool
	Multiline     bool
	Before, After int
}

// Matcher searches a file as ripgrep does: a line at a time, or over the whole file when matches can span lines.
type Matcher struct {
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

func Compile(pattern string, opts Options) (*Matcher, error) {
	// ^ and $ match at line ends, as in ripgrep, which also makes re over a whole file agree with re over each line.
	flags := "m"
	if opts.Multiline {
		flags += "s"
	}
	if opts.IgnoreCase {
		flags += "i"
	}
	expr := "(?" + flags + ")" + pattern
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid regex: %w", err)
	}
	parsed, err := syntax.Parse(expr, syntax.Perl)
	if err != nil {
		return nil, fmt.Errorf("invalid regex: %w", err)
	}
	m := &Matcher{
		re:        re,
		wholeFile: !hasRegexpOp(parsed, syntax.OpBeginText, syntax.OpEndText),
		spans:     opts.Multiline && matchesNewline(parsed),
		multiline: opts.Multiline,
		mode:      opts.Mode,
	}
	if opts.Mode == "content" {
		m.before, m.after = max(opts.Before, 0), max(opts.After, 0)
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

// Search returns matches in file order, including partial results on a deadline.
// For a limited content page it can stop after finding the first row beyond it.
func (m *Matcher) Search(ctx context.Context, files []File, offset, limit int) (Result, error) {
	// Count and files modes need totals and an order over every file.
	need := math.MaxInt
	if m.mode == "content" && limit > 0 {
		need = offset + limit + 1
	}
	separate := m.before > 0 || m.after > 0
	var found Result
	err := inOrder(ctx, len(files), func(ctx context.Context, i int) fileResult {
		return m.search(ctx, files[i], need)
	}, func(r fileResult) bool {
		switch {
		case r.count == 0:
		case m.mode == "count":
			found.Counts = append(found.Counts, Count{Path: r.file.Path, N: r.count})
		case m.mode == "files_with_matches":
			found.Files = append(found.Files, Hit{Path: r.file.Path, Modified: r.file.Modified})
		default:
			if separate && len(found.Rows) > 0 {
				found.Rows = append(found.Rows, Row{})
			}
			found.Rows = append(found.Rows, r.rows...)
		}
		return len(found.Rows) < need
	})
	return found, err
}

// lookahead bounds how many files a search reads past the first one it hasn't reported yet.
const lookahead = 512

// inOrder runs work on 0..n-1 in parallel and passes each result to take in order; take returning false stops it.
func inOrder[T any](ctx context.Context, n int, work func(context.Context, int) T, take func(T) bool) error {
	inner, cancel := context.WithCancel(ctx)
	// A worker takes an index only while fewer than lookahead results wait, so the index's slot is free by then.
	window := make(chan struct{}, lookahead)
	slots := make([]chan T, min(n, lookahead))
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
