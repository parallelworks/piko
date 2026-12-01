package code

import (
	"os"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// maxKeptReadBytes bounds what each keptReads holds, by the size of the files read; one let go is read again when next wanted.
const maxKeptReadBytes = 32 << 20

// savedTranscript is what a session nobody hosts reads from its file.
type savedTranscript struct {
	summary       SessionSummary
	claudeAccount string
	history       []serverapi.HistoryItem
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

func (r compactedRead) clone() compactedRead {
	r.history = slices.Clone(r.history)
	return r
}

// copied is what a reader changes, and so is handed a copy of.
type copied[T any] interface {
	clone() T
}

// keptReads keeps what was read from each file until the file's size or mtime changes.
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
