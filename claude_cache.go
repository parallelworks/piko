package code

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
)

func (a *Agent) pruneClaudeHistory(keep ...string) {
	// Sessionless reviewers and hook verifiers share the cache root, where another may still be resuming its copy.
	if a.SessionId() == "" {
		return
	}
	dir, err := appdirs.CachePath("code-claude", a.SessionId())
	if err != nil {
		return
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type transcript struct {
		path string
		at   time.Time
	}
	var files []transcript
	preserved := 0
	for _, entry := range entries {
		name := strings.TrimSuffix(entry.Name(), ".jsonl")
		id, err := uuid.Parse(name)
		if err != nil || id.String()+".jsonl" != entry.Name() || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if slices.Contains(keep, path) {
			preserved++
			continue
		}
		if info, err := entry.Info(); err == nil {
			files = append(files, transcript{path, info.ModTime()})
		}
	}
	slices.SortFunc(files, func(a, b transcript) int { return b.at.Compare(a.at) })
	for i, file := range files {
		// Keep one previous copy as well as the published resume path.
		if i+preserved >= 2 {
			_ = os.Remove(file.path)
		}
	}
}
