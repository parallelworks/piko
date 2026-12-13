package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	"github.com/parallelworks/foundation/fsutil"
)

// ContextWindow asks Claude Code for cfg.Model's context window without running a prompt.
func ContextWindow(ctx context.Context, cfg Config) (int64, error) {
	data, err := metadataRequest(ctx, cfg, map[string]any{"subtype": "get_context_usage"})
	if err != nil {
		return 0, err
	}
	var usage struct {
		MaxTokens int64 `json:"maxTokens"`
	}
	if err := json.Unmarshal(data, &usage); err != nil {
		return 0, fmt.Errorf("Claude Code returned an unsupported context usage response: %w", err)
	}
	if usage.MaxTokens <= 0 {
		return 0, errors.New("Claude Code did not report a context window")
	}
	return usage.MaxTokens, nil
}

type contextWindowEntry struct {
	Runtime string `json:"runtime"`
	Window  int64  `json:"window"`
}

// account -> model choice -> the window the installed Claude Code reported.
type contextWindowCache map[string]map[string]contextWindowEntry

var contextWindowCacheMu sync.Mutex

// CachedContextWindow returns the window Claude Code last reported for account's model, or 0 when the installed Claude Code never reported one.
func CachedContextWindow(account, model string) int64 {
	runtime := runtimeIdentity()
	if runtime == "" {
		return 0
	}
	contextWindowCacheMu.Lock()
	defer contextWindowCacheMu.Unlock()
	entry := readContextWindowCache()[AccountName(account)][model]
	if entry.Runtime != runtime {
		return 0
	}
	return entry.Window
}

// RecordContextWindow remembers the window Claude Code reported for account's model until Claude Code changes.
func RecordContextWindow(account, model string, window int64) error {
	runtime := runtimeIdentity()
	if runtime == "" || window <= 0 {
		return nil
	}
	contextWindowCacheMu.Lock()
	defer contextWindowCacheMu.Unlock()
	cache := readContextWindowCache()
	account = AccountName(account)
	entry := contextWindowEntry{Runtime: runtime, Window: window}
	if cache[account][model] == entry {
		return nil
	}
	if cache[account] == nil {
		cache[account] = map[string]contextWindowEntry{}
	}
	cache[account][model] = entry
	data, err := json.Marshal(cache)
	if err != nil {
		return err
	}
	path, err := appdirs.CacheFile("claude-code", "context-windows.json")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, data, 0600)
}

func readContextWindowCache() contextWindowCache {
	cache := contextWindowCache{}
	path, err := appdirs.CachePath("claude-code", "context-windows.json")
	if err != nil {
		return cache
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &cache) != nil {
		return contextWindowCache{}
	}
	return cache
}

// runtimeIdentity names the installed Claude Code build without running it: an upgrade replaces the file the command resolves to.
func runtimeIdentity() string {
	path, err := exec.LookPath(executable("claude"))
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s:%d:%d", path, info.Size(), info.ModTime().UnixNano())
}
