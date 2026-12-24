package piko

import (
	"bytes"
	"encoding/json"
	"errors"
	"hash/maphash"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/piko/serverapi"
)

// maxKeptReadBytes bounds what each keptReads holds, by the size of the files read; one let go is read again when next wanted.
const maxKeptReadBytes = 32 << 20

// savedTranscript is what a session nobody hosts reads from its file.
type savedTranscript struct {
	summary            SessionSummary
	claudeAccount      string
	antigravityAccount string
	context            serverapi.ContextUsage
	history            []serverapi.HistoryItem
}

func (t savedTranscript) clone() savedTranscript {
	t.history = slices.Clone(t.history)
	return t
}

// compactedRead is what compaction took out of a hosted session's conversation, which only its file holds.
type compactedRead struct {
	history []serverapi.HistoryItem
	// skip counts the conversation's opening summary and kept copies, which history already shows.
	skip int
}

// copied is what a reader changes, and so is handed a copy of.
type copied[T any] interface {
	clone() T
}

// keptReads keeps what was read from each file, which find gives only while the file's size and mtime are as they were.
type keptReads[T copied[T]] struct {
	mu     sync.Mutex
	byPath map[string]keptRead[T]
	order  []string
	bytes  int64
}

type keptRead[T any] struct {
	read    T
	size    int64
	modTime time.Time
}

// find hands out its own copy of what was read, which every reader changes.
func (c *keptReads[T]) find(path string, info os.FileInfo) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept, ok := c.byPath[path]
	if !ok || kept.size != info.Size() || !kept.modTime.Equal(info.ModTime()) {
		var none T
		return none, false
	}
	return kept.read.clone(), true
}

// newest is what was last read from the file at path, whatever the file is now.
func (c *keptReads[T]) newest(path string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept, ok := c.byPath[path]
	if !ok {
		var none T
		return none, false
	}
	return kept.read.clone(), true
}

// keep takes the file's stat from before it was read: one that grew since is then kept under a size it no longer has.
func (c *keptReads[T]) keep(path string, info os.FileInfo, read T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.byPath[path]; ok {
		c.bytes -= old.size
		delete(c.byPath, path)
		c.order = slices.DeleteFunc(c.order, func(kept string) bool { return kept == path })
	}
	if info.Size() > maxKeptReadBytes {
		return
	}
	for c.bytes+info.Size() > maxKeptReadBytes {
		oldest := c.order[0]
		c.order = c.order[1:]
		c.bytes -= c.byPath[oldest].size
		delete(c.byPath, oldest)
	}
	if c.byPath == nil {
		c.byPath = map[string]keptRead[T]{}
	}
	c.byPath[path] = keptRead[T]{read: read.clone(), size: info.Size(), modTime: info.ModTime()}
	c.order = append(c.order, path)
	c.bytes += info.Size()
}

// compactedFile is what was read of a compacted hosted session's file: every complete line parsed,
// so that a reader of the file after a turn appended to it parses only what was appended, and what
// those lines show. Whoever reads it holds its lock.
type compactedFile struct {
	mu    sync.Mutex
	parse *sessionParse
	log   compactionLog
	// read is where the file's last complete line ends, and sum the hash of the file up to there.
	read int64
	sum  uint64
	// settled shows each span but the last, which no line after it changes.
	settled []serverapi.HistoryItem
	frozen  int
	// last shows the last span, and skip the conversation the spans already show, as the file read at size and modTime.
	last    []serverapi.HistoryItem
	skip    int
	size    int64
	modTime time.Time
}

// clone shares the file, whose reader holds its lock.
func (f *compactedFile) clone() *compactedFile { return f }

// readOn reads what compaction took out of the conversation as the file at path is now, parsing
// only what was appended to it since it was last read when the file still opens with every byte
// parsed then. It gives the stat of the file it read when that is what is kept.
func (f *compactedFile) readOn(id, path string) (compactedRead, os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return compactedRead{}, nil, err
	}
	if f.parse != nil && f.size == info.Size() && f.modTime.Equal(info.ModTime()) {
		read, err := f.answer()
		return read, nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return compactedRead{}, nil, err
	}
	defer file.Close()
	if info, err = file.Stat(); err != nil {
		return compactedRead{}, nil, err
	}
	var parsed maphash.Hash
	parsed.SetSeed(foldSeed)
	from := int64(0)
	if f.parse != nil && info.Size() >= f.read && f.unchanged(file, &parsed) {
		from = f.read
	} else {
		parsed.Reset()
	}
	data := make([]byte, info.Size()-from)
	n, err := file.ReadAt(data, from)
	if n < len(data) && !errors.Is(err, io.EOF) {
		return compactedRead{}, nil, err
	}
	whole := bytes.LastIndexByte(data, '\n') + 1
	// A file that shrank since its stat is being written over. A last line whole but for its
	// newline is read as a line, but may yet run into the line written after it.
	if n < len(data) || json.Valid(data[whole:]) {
		read, err := compactedFromWholeFile(id)
		return read, nil, err
	}
	if from == 0 {
		f.log, f.settled, f.frozen = compactionLog{}, nil, 0
		f.parse = newSessionParse(id, &f.log)
	}
	for line := range bytes.SplitSeq(data[:whole], []byte("\n")) {
		f.parse.add(line)
	}
	parsed.Write(data[:whole])
	f.read, f.sum = from+int64(whole), parsed.Sum64()
	f.size, f.modTime = info.Size(), info.ModTime()
	f.show()
	read, err := f.answer()
	return read, info, err
}

// unchanged reports whether the file still opens with the bytes parsed from it, leaving their hash in parsed.
func (f *compactedFile) unchanged(file *os.File, parsed *maphash.Hash) bool {
	n, err := io.CopyBuffer(parsed, io.NewSectionReader(file, 0, f.read), make([]byte, 256<<10))
	return err == nil && n == f.read && parsed.Sum64() == f.sum
}

// show shows each span the file's last line left as it is for good, and the last as the file reads now.
func (f *compactedFile) show() {
	spans := f.log.spans
	if f.log.reset {
		f.settled, f.frozen, f.log.reset = nil, 0, false
	}
	for ; f.frozen < len(spans)-1; f.frozen++ {
		f.settled = append(f.settled, spanHistory(spans[f.frozen], nil)...)
		spans[f.frozen].messages = nil
	}
	f.last = nil
	var shown []SessionMessage
	if len(spans) > 0 {
		// A copy: settled onto the conversation after it as it reads now, which the lines yet to be appended can change.
		shown = slices.Clone(spans[len(spans)-1].messages)
	}
	n := f.parse.settleOnto(shown, f.parse.messages)
	if len(spans) > 0 {
		f.last = spanHistory(compactedSpan{messages: shown, marker: spans[len(spans)-1].marker}, nil)
	}
	f.skip = len(conversationEntries(f.parse.messages[:n]))
}

func (f *compactedFile) answer() (compactedRead, error) {
	if f.parse.session == nil && !f.parse.hasContent {
		return compactedRead{}, errNoSessionHeader
	}
	return compactedRead{history: slices.Concat(f.settled, f.last), skip: f.skip}, nil
}

// showPlansAsTheyReadNow fills in each plan a kept history names: the file kept only names it.
func showPlansAsTheyReadNow(history []serverapi.HistoryItem) {
	for i := range history {
		if history[i].Kind == "plan_view" {
			history[i].PlanBody = planBodyForRecord(history[i].ToolName, history[i].Text)
		}
	}
}

// withDecisions shows who answered each tool call's approval as the session knows it now.
func withDecisions(history []serverapi.HistoryItem, decisions map[string]serverapi.ToolDecision) []serverapi.HistoryItem {
	for i := range history {
		if history[i].Kind != "tool_call" {
			continue
		}
		history[i].Decision = nil
		if dec, ok := decisions[history[i].CallId]; ok {
			history[i].Decision = &dec
		}
	}
	return history
}
