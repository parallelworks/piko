package code

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"

	"github.com/parallelworks/core/internal/paths"
)

// maxInputHistory caps prompts kept in memory and on load.
const maxInputHistory = 500

// historyFilePath returns the per-workspace history file, keyed by a hash of the workspace path.
func historyFilePath(workspace string) (string, error) {
	sum := sha256.Sum256([]byte(workspace))
	return paths.StatePath("code-history", hex.EncodeToString(sum[:8])+".jsonl")
}

// LoadInputHistory returns the workspace's prompts oldest-first, capped to the last maxInputHistory.
func LoadInputHistory(workspace string) []string {
	path, err := historyFilePath(workspace)
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}

	var out []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var text string
		if err := json.Unmarshal([]byte(line), &text); err != nil {
			continue // skip malformed lines
		}
		out = append(out, text)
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

// AppendInputHistory appends one prompt as a JSON line so multi-line inputs survive.
func AppendInputHistory(workspace, text string) error {
	path, err := historyFilePath(workspace)
	if err != nil {
		return err
	}
	if err := paths.EnsureParent(path); err != nil {
		return err
	}
	return appendJSONL(path, text)
}

// rewriteHistory atomically replaces the file; recall history is non-critical if a crash interrupts it.
func rewriteHistory(path string, entries []string) error {
	var b strings.Builder
	for _, e := range entries {
		data, err := json.Marshal(e)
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
