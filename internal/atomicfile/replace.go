package atomicfile

import (
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Replace is ReplaceMode with the mode path already has, or 0644 for a new file.
//
// It writes via temp-file rename; preserves permission bits because a
// rename replaces the inode and would otherwise strip +x. The unique temp name
// inside WriteFile also keeps concurrent subagents writing one path from
// truncating each other's in-flight temp, which a fixed suffix invited. Unique
// names mean a killed write leaves a scratch file nothing overwrites, and the
// session-store sweep never walks the user's workspace, so stale ones are
// reclaimed here — once per directory per process, since only an earlier
// killed process can have left any.
func Replace(path string, data []byte) error {
	perm := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}
	return ReplaceMode(path, data, perm)
}

// ReplaceMode is WriteFile for a folder nothing else sweeps, such as the user's
// workspace or a session's checkpoints: this process's first write there also
// removes abandoned temporary files. path gets perm, whatever mode it had.
func ReplaceMode(path string, data []byte, perm os.FileMode) error {
	reclaimStaleSiblingTemps(path)
	return WriteFile(path, data, perm)
}

// TempStaleAfter is how long an atomic write's temp file has to sit before
// it is treated as abandoned rather than as a publish still in flight.
const TempStaleAfter = time.Hour

// ReclaimTemps removes scratch files a killed process left between create
// and rename. Nothing else ever matches them — a ".<id>.lease.pw-tmp-1234" is
// not a ".lease" — so with a lease heartbeat publishing one every 20 seconds
// per live session they would accumulate, and every listing scans past them.
func ReclaimTemps(dir string, entries []os.DirEntry) {
	cutoff := time.Now().Add(-TempStaleAfter)
	for _, e := range entries {
		if e.IsDir() || !IsTempName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
}

// sweptTempDirs remembers directories this process already swept for abandoned
// scratch files. The leak source is an earlier killed process (this one removes
// its own temps on every error path), so once per directory is enough — a
// per-write sweep would put a full ReadDir on every Write/Edit tool call.
var sweptTempDirs sync.Map

// reclaimStaleSiblingTemps removes abandoned atomic-write scratch files
// around one target path, for writes into directories no store sweep ever
// visits (the user's workspace). The age guard keeps a concurrent writer's
// in-flight temp safe.
func reclaimStaleSiblingTemps(path string) {
	dir := filepath.Dir(path)
	if _, swept := sweptTempDirs.LoadOrStore(dir, struct{}{}); swept {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	ReclaimTemps(dir, entries)
}
