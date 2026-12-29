package piko

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/statedirs"
)

// The index caches per-session summaries keyed by the transcript's size+mtime,
// so listing doesn't re-parse every JSONL (each holds full message bodies). It
// is purely derived state: missing, corrupt, or lost-update index files only
// cost a re-parse.
const sessionIndexFile = "index.json"

const sessionIndexVersion = 4

type sessionIndexEntry struct {
	Summary SessionSummary `json:"summary"`
	// Hidden marks header-only unnamed sessions, cached so they don't get
	// re-parsed on every listing just to be skipped again.
	Hidden  bool  `json:"hidden,omitempty"`
	Size    int64 `json:"size"`
	MtimeNs int64 `json:"mtime_ns"`
}

type sessionIndex struct {
	Version int                          `json:"version"`
	Entries map[string]sessionIndexEntry `json:"entries"`
}

var sessionIndexMu sync.Mutex

// summaryMemo caches summaries for the sessions the disk index refuses to
// store — hosted and leased ones, whose stamp moves every turn. Between two
// polls of a quiet hosted session the stamp is unchanged, and without this
// the daemon re-reads and re-parses the full transcript on every listing and
// detail request for exactly the sessions being worked in.
var (
	summaryMemoMu sync.Mutex
	summaryMemo   = map[string]sessionIndexEntry{}
)

func memoSummary(id string, size, mtimeNs int64) (sessionIndexEntry, bool) {
	summaryMemoMu.Lock()
	defer summaryMemoMu.Unlock()
	e, ok := summaryMemo[id]
	if !ok || e.Size != size || e.MtimeNs != mtimeNs {
		return sessionIndexEntry{}, false
	}
	return e, true
}

func storeMemoSummary(id string, e sessionIndexEntry) {
	summaryMemoMu.Lock()
	summaryMemo[id] = e
	summaryMemoMu.Unlock()
}

func pruneMemoSummaries(live map[string]bool) {
	summaryMemoMu.Lock()
	for id := range summaryMemo {
		if !live[id] {
			delete(summaryMemo, id)
		}
	}
	for id := range summaryFolds {
		if !live[id] {
			delete(summaryFolds, id)
		}
	}
	summaryMemoMu.Unlock()
}

func loadSessionIndex(dir string) sessionIndex {
	idx := sessionIndex{Version: sessionIndexVersion, Entries: map[string]sessionIndexEntry{}}
	data, err := os.ReadFile(filepath.Join(dir, sessionIndexFile))
	if err != nil {
		return idx
	}
	var loaded sessionIndex
	if json.Unmarshal(data, &loaded) != nil || loaded.Version != sessionIndexVersion || loaded.Entries == nil {
		return idx
	}
	return loaded
}

// cachedSummary returns one session's listing summary, reusing the index while
// the transcript is unchanged. It is the single-session counterpart of
// summarize, for a caller that needs the metadata of one session and not its
// messages. Nothing is written back to disk — the caller's sessions are the
// hosted ones, whose stamp moves every turn, so a stored entry would rewrite
// the whole index per poll — but the in-process memo serves the polls between
// turns.
func cachedSummary(id string) (SessionSummary, error) {
	summary, _, err := cachedListing(id)
	return summary, err
}

// cachedListing is cachedSummary plus whether the listing hides the session.
func cachedListing(id string) (SessionSummary, bool, error) {
	dir, err := statedirs.Sessions()
	if err != nil {
		return SessionSummary{}, false, err
	}
	info, statErr := os.Stat(filepath.Join(dir, id+".jsonl"))
	if statErr != nil {
		return SessionSummary{}, false, statErr
	}
	// Memo first: the callers' sessions are the hosted ones, which the disk
	// index refuses to store, so on the steady-state poll the memo is what
	// answers — reading the index first would re-parse every session's summary
	// from disk per request just to miss.
	if cached, ok := memoSummary(id, info.Size(), info.ModTime().UnixNano()); ok {
		return cached.Summary, cached.Hidden, nil
	}
	// The parse below happens outside the index lock; holding a process-global
	// mutex across a full transcript read would serialize every listing and
	// detail request behind the largest session's parse.
	sessionIndexMu.Lock()
	idx := loadSessionIndex(dir)
	sessionIndexMu.Unlock()
	if cached, ok := idx.Entries[id]; ok && cached.Size == info.Size() && cached.MtimeNs == info.ModTime().UnixNano() {
		return cached.Summary, cached.Hidden, nil
	}
	summary, hidden, err := foldedSummary(id)
	if err != nil {
		return SessionSummary{}, false, err
	}
	storeMemoSummary(id, sessionIndexEntry{Summary: summary, Hidden: hidden, Size: info.Size(), MtimeNs: info.ModTime().UnixNano()})
	return summary, hidden, nil
}

func saveSessionIndex(dir string, idx sessionIndex) {
	data, err := json.Marshal(idx)
	if err != nil {
		return
	}
	_ = atomicfile.WriteFile(filepath.Join(dir, sessionIndexFile), data, 0o600)
}
