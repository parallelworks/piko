package inputhistory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
)

// maxInputHistory caps prompts kept in memory and on load.
const maxInputHistory = 500

const historyDirName = "code-history"

// HasEntries reports whether the history directory is nonempty, without parsing its contents.
func HasEntries() bool {
	dir, err := appdirs.StatePath(historyDirName)
	if err != nil {
		return false
	}
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

// historyFilePath returns the per-workspace history file, keyed by a hash of the workspace path.
func historyFilePath(workspace string) (string, error) {
	sum := sha256.Sum256([]byte(workspace))
	return appdirs.StatePath(historyDirName, hex.EncodeToString(sum[:8])+".jsonl")
}

// historyLine is an entry naming saved pastes; one naming none stays a bare string older builds read.
type historyLine struct {
	Text   string               `json:"text"`
	Pastes []serverapi.PasteRef `json:"pastes"`
}

func historyRecord(e tui.InputEntry) any {
	if len(e.Pastes) == 0 {
		return e.Text
	}
	return historyLine{Text: e.Text, Pastes: e.Pastes}
}

func parseHistoryLine(line string) (tui.InputEntry, bool) {
	var text string
	if json.Unmarshal([]byte(line), &text) == nil {
		return tui.InputEntry{Text: text}, true
	}
	var l historyLine
	if json.Unmarshal([]byte(line), &l) != nil || l.Text == "" {
		return tui.InputEntry{}, false
	}
	return tui.InputEntry{Text: l.Text, Pastes: l.Pastes}, true
}

// Load returns the workspace's prompts oldest-first, capped to the last maxInputHistory.
func Load(workspace string) []tui.InputEntry {
	path, err := historyFilePath(workspace)
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}

	var out []tui.InputEntry
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if e, ok := parseHistoryLine(line); ok {
			out = append(out, e)
		}
	}
	if len(out) > maxInputHistory {
		trimmed := out[len(out)-maxInputHistory:]
		// Rewrite once the file grows well past the cap so it doesn't accrete forever.
		if len(out) > 2*maxInputHistory {
			_ = rewriteHistory(path, trimmed)
		}
		out = trimmed
	}
	return out
}

// Append prepares the workspace file and passes one history record to appendJSONL.
func Append(workspace string, e tui.InputEntry, appendJSONL func(string, ...any) error) error {
	path, err := historyFilePath(workspace)
	if err != nil {
		return err
	}
	if err := appdirs.EnsureParent(path); err != nil {
		return err
	}
	return appendJSONL(path, historyRecord(e))
}

// rewriteHistory atomically replaces the file; recall history is non-critical if a crash interrupts it.
func rewriteHistory(path string, entries []tui.InputEntry) error {
	var b strings.Builder
	for _, e := range entries {
		data, err := json.Marshal(historyRecord(e))
		if err != nil {
			return err
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	// A tmp file left behind by an interrupted rewrite keeps its old mode.
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
