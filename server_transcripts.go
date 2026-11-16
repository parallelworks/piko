package code

import (
	"os"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// maxSavedTranscriptBytes bounds the transcripts kept, by the size of their files; one let go is read again when next opened.
const maxSavedTranscriptBytes = 32 << 20

// savedTranscript is what a session nobody hosts reads from its file.
type savedTranscript struct {
	summary       SessionSummary
	claudeAccount string
	history       []serverapi.HistoryItem
}

// savedTranscripts keeps each session file's transcript until the file's size or mtime changes.
type savedTranscripts struct {
	mu     sync.Mutex
	byPath map[string]keptTranscript
	order  []string
	bytes  int64
}

type keptTranscript struct {
	savedTranscript
	size    int64
	modTime time.Time
}

// find hands out its own copy of the history, which every reader changes.
func (c *savedTranscripts) find(path string, info os.FileInfo) (savedTranscript, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept, ok := c.byPath[path]
	if !ok || kept.size != info.Size() || !kept.modTime.Equal(info.ModTime()) {
		return savedTranscript{}, false
	}
	kept.history = slices.Clone(kept.history)
	return kept.savedTranscript, true
}

// keep takes the file's stat from before it was read: one that grew since is then kept under a size it no longer has.
func (c *savedTranscripts) keep(path string, info os.FileInfo, transcript savedTranscript) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.byPath[path]; ok {
		c.bytes -= old.size
		delete(c.byPath, path)
		c.order = slices.DeleteFunc(c.order, func(kept string) bool { return kept == path })
	}
	if info.Size() > maxSavedTranscriptBytes {
		return
	}
	for c.bytes+info.Size() > maxSavedTranscriptBytes {
		oldest := c.order[0]
		c.order = c.order[1:]
		c.bytes -= c.byPath[oldest].size
		delete(c.byPath, oldest)
	}
	if c.byPath == nil {
		c.byPath = map[string]keptTranscript{}
	}
	transcript.history = slices.Clone(transcript.history)
	c.byPath[path] = keptTranscript{savedTranscript: transcript, size: info.Size(), modTime: info.ModTime()}
	c.order = append(c.order, path)
	c.bytes += info.Size()
}
