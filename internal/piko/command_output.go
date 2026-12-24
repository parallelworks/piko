package piko

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// retainedOutput is a background command's output, addressed by how many bytes the command had written before it.
type retainedOutput interface {
	readFrom(pos int) (chunk string, newPos, dropped int)
	// tail returns up to n of the newest retained bytes, and how many were ever written.
	tail(n int) (content string, written int)
}

const (
	outputSegmentPrefix = "output-"
	// outputSegmentBytes caps a segment. Only the newest two are kept, so a server that logs for days can't fill a home
	// folder's quota.
	outputSegmentBytes = 1 << 20
)

// outputWriter saves a command's output in dir as segments, each named for the offset it starts at.
type outputWriter struct {
	dir     string
	segment int

	mu          sync.Mutex
	file        *os.File
	start, size int
	previous    string
}

func newOutputWriter(dir string) *outputWriter {
	return &outputWriter{dir: dir, segment: outputSegmentBytes}
}

func outputSegmentPath(dir string, start int) string {
	return filepath.Join(dir, fmt.Sprintf("%s%020d", outputSegmentPrefix, start))
}

// Write never fails: an error would close the command's pipe and kill it, and a full disk should cost it only its output.
func (w *outputWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil || w.size >= w.segment {
		w.rotate()
	}
	if w.file != nil {
		n, _ := w.file.Write(p)
		w.size += n
	}
	return len(p), nil
}

func (w *outputWriter) rotate() {
	next := w.start + w.size
	file, err := os.OpenFile(outputSegmentPath(w.dir, next), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	if w.file != nil {
		_ = w.file.Close()
		if w.previous != "" {
			_ = os.Remove(w.previous)
		}
		w.previous = w.file.Name()
	}
	w.file, w.start, w.size = file, next, 0
}

func (w *outputWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	return w.file.Close()
}

// savedOutput reads what an outputWriter saved in dir, in this process or another.
type savedOutput struct{ dir string }

type outputSegment struct {
	path        string
	start, size int
}

func (o savedOutput) segments() []outputSegment {
	entries, err := os.ReadDir(o.dir)
	if err != nil {
		return nil
	}
	var out []outputSegment
	for _, e := range entries {
		offset, ok := strings.CutPrefix(e.Name(), outputSegmentPrefix)
		if !ok {
			continue
		}
		start, err := strconv.Atoi(offset)
		if err != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, outputSegment{path: filepath.Join(o.dir, e.Name()), start: start, size: int(info.Size())})
	}
	return out
}

func (o savedOutput) readFrom(pos int) (chunk string, newPos, dropped int) {
	segments := o.segments()
	if len(segments) == 0 {
		return "", pos, 0
	}
	last := segments[len(segments)-1]
	written := last.start + last.size
	if oldest := max(segments[0].start, written-maxShellBufferBytes); pos < oldest {
		dropped = oldest - pos
		pos = oldest
	}
	var b strings.Builder
	for _, s := range segments {
		if pos >= s.start+s.size {
			continue
		}
		data, err := readSegment(s, pos-s.start)
		b.Write(data)
		pos += len(data)
		if err != nil {
			break
		}
	}
	return b.String(), pos, dropped
}

// readSegment reads s from offset to the size it was listed at, leaving what was written since for the next read.
func readSegment(s outputSegment, offset int) ([]byte, error) {
	f, err := os.Open(s.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.NewSectionReader(f, int64(offset), int64(s.size-offset)))
}

func (o savedOutput) tail(n int) (content string, written int) {
	segments := o.segments()
	if len(segments) == 0 {
		return "", 0
	}
	last := segments[len(segments)-1]
	content, written, _ = o.readFrom(max(last.start+last.size-n, 0))
	return content, written
}
