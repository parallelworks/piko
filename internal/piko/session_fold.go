package piko

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/maphash"
	"io"
	"math"
	"os"
	"sync"
)

// foldTailBytes is how much of a transcript before the end of the last read is read again, to
// tell a file that was written over from one that grew.
const foldTailBytes = 64

// maxSummaryFolds bounds the transcripts kept as read. Past it they are all let go, which costs
// each one whole read the next time it is listed.
const maxSummaryFolds = 128

var foldSeed = maphash.MakeSeed()

// transcriptFold is what a listing needs of a transcript, kept as read. A transcript is only
// appended to, so one that grew is read from where the last read of it ended rather than whole:
// a session at work is listed every few seconds, and its transcript runs to megabytes.
type transcriptFold struct {
	mu sync.Mutex
	// offset is the end of the last line read, and tail the bytes before it.
	offset int64
	tail   []byte
	// file is the transcript read: one renamed over it can end with the same bytes.
	file os.FileInfo

	session *Session
	// usage holds each request counted, by its id's hash.
	usage                     map[uint64]struct{}
	inputTokens, outputTokens int64
	said                      listedMessages
	hasContent                bool
}

// read takes in what the transcript holds past the last read, as readSessionEntries reads it.
func (f *transcriptFold) read(sessionId, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("read session file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("read session file: %w", err)
	}
	data, err := readFrom(file, f.offset-int64(len(f.tail)))
	if err != nil {
		return fmt.Errorf("read session file: %w", err)
	}
	if !bytes.HasPrefix(data, f.tail) || f.file != nil && !os.SameFile(f.file, info) {
		f.offset, f.tail, f.session, f.usage = 0, nil, nil, nil
		f.inputTokens, f.outputTokens, f.said, f.hasContent = 0, 0, listedMessages{}, false
		if data, err = readFrom(file, 0); err != nil {
			return fmt.Errorf("read session file: %w", err)
		}
	}
	data = data[len(f.tail):]
	f.file = info

	read := 0
	for {
		end := bytes.IndexByte(data[read:], '\n')
		if end < 0 {
			break
		}
		f.take(sessionId, data[read:read+end])
		read += end + 1
	}
	// A last line without its newline is read once it is whole; until then a write is under way.
	if rest := data[read:]; json.Valid(rest) {
		f.take(sessionId, rest)
		read = len(data)
	}
	f.offset += int64(read)
	if read >= foldTailBytes {
		f.tail = bytes.Clone(data[read-foldTailBytes : read])
	} else {
		f.tail = append(f.tail, data[:read]...)
		f.tail = f.tail[max(0, len(f.tail)-foldTailBytes):]
	}
	return nil
}

func readFrom(file *os.File, offset int64) ([]byte, error) {
	return io.ReadAll(io.NewSectionReader(file, offset, math.MaxInt64-offset))
}

func (f *transcriptFold) take(sessionId string, line []byte) {
	var entry SessionMessage
	if json.Unmarshal(line, &entry) != nil {
		return
	}
	switch entry.Type {
	case "usage":
		u := entry.Usage
		if u == nil || u.SessionID != sessionId || u.RequestID == "" {
			return
		}
		request := maphash.String(foldSeed, u.RequestID)
		if _, counted := f.usage[request]; counted {
			return
		}
		if f.usage == nil {
			f.usage = map[uint64]struct{}{}
		}
		f.usage[request] = struct{}{}
		f.inputTokens += u.Usage.PromptTokens
		f.outputTokens += u.Usage.CompletionTokens
		f.hasContent = true
	case "session":
		f.session = entry.Session
	case "message", "display":
		if entry.Message != nil {
			f.said.add(entry)
			f.hasContent = f.hasContent || !noticeKind(entry.DisplayKind)
		}
	case "compaction":
		f.said = listedMessages{}
		f.hasContent = true
	}
}

func (f *transcriptFold) summary(sessionId, path string) (SessionSummary, bool, error) {
	session := f.session
	if session == nil {
		if !f.hasContent {
			return SessionSummary{}, false, errNoSessionHeader
		}
		session = &Session{Id: sessionId}
		if info, err := os.Stat(path); err == nil {
			session.CreatedAt = info.ModTime()
			session.UpdatedAt = info.ModTime()
		}
	}
	summary, hidden := f.said.summary(session, f.inputTokens, f.outputTokens, f.hasContent)
	return summary, hidden, nil
}

var summaryFolds = map[string]*transcriptFold{}

// foldedSummary is a transcript's listing summary as summarizeSession reads it, read from where
// the last read of the transcript ended. It is for a session at work, whose transcript will have
// grown by the next call; what it answers is never written to the index on disk.
func foldedSummary(id string) (SessionSummary, bool, error) {
	path, err := sessionFilePath(id)
	if err != nil {
		return SessionSummary{}, false, err
	}
	summaryMemoMu.Lock()
	fold := summaryFolds[id]
	if fold == nil {
		if len(summaryFolds) >= maxSummaryFolds {
			clear(summaryFolds)
		}
		fold = &transcriptFold{}
		summaryFolds[id] = fold
	}
	summaryMemoMu.Unlock()

	fold.mu.Lock()
	defer fold.mu.Unlock()
	if err := fold.read(id, path); err != nil {
		return SessionSummary{}, false, err
	}
	return fold.summary(id, path)
}

// forgetFold lets go of what was read of a transcript whose session is no longer at work.
func forgetFold(id string) {
	summaryMemoMu.Lock()
	delete(summaryFolds, id)
	summaryMemoMu.Unlock()
}
