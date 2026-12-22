package antigravity

import (
	"encoding/json"
	"os"
	"sync"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/atomicfile"
)

var contextWindowsMu sync.Mutex

// CachedContextWindow is the context window agy last reported for model on this computer, or 0 when it never did: agy names one only once a turn runs.
func CachedContextWindow(model string) int64 {
	contextWindowsMu.Lock()
	defer contextWindowsMu.Unlock()
	return readContextWindows()[model]
}

// RecordContextWindow remembers the window agy reported for model.
func RecordContextWindow(model string, window int64) error {
	contextWindowsMu.Lock()
	defer contextWindowsMu.Unlock()
	windows := readContextWindows()
	if window <= 0 || windows[model] == window {
		return nil
	}
	windows[model] = window
	data, err := json.Marshal(windows)
	if err != nil {
		return err
	}
	path, err := appdirs.CacheFile("antigravity", "context-windows.json")
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, data, 0o600)
}

func readContextWindows() map[string]int64 {
	windows := map[string]int64{}
	path, err := appdirs.CachePath("antigravity", "context-windows.json")
	if err != nil {
		return windows
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &windows) != nil || windows == nil {
		return map[string]int64{}
	}
	return windows
}
