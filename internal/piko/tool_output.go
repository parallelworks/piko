package piko

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/textutil"
)

const (
	maxToolOutputBytes     = 50 * 1024
	maxWebFetchOutputBytes = 32 * 1024
	toolOutputRetention    = 7 * 24 * time.Hour
)

func toolOutputLimit(name string) int {
	if name == "WebFetch" {
		return maxWebFetchOutputBytes
	}
	return maxToolOutputBytes
}

func (r *ToolRegistry) limitToolResult(name string, result ToolResult) ToolResult {
	limit := toolOutputLimit(name)
	if len(result.Text) <= limit {
		return result
	}

	path, err := r.writeToolOutput("tool-*.txt", []byte(result.Text))
	hint := "Use a narrower tool call to inspect the omitted content."
	if err == nil {
		hint = fmt.Sprintf("Full output saved to: %s\nUse ReadFile with offset/limit to inspect it.", path)
	}
	notice := fmt.Sprintf("\n\n... output truncated to %dKB ...\n\n%s", limit/1024, hint)
	omitted := len(result.Text)
	var head, tail []byte
	var middle string
	for range 2 {
		middle = fmt.Sprintf("\n\n... %d bytes omitted ...\n\n", omitted)
		previewBudget := max(0, limit-len(notice)-len(middle))
		headBudget := previewBudget / 2
		tailBudget := previewBudget - headBudget
		head = textutil.TruncateUTF8([]byte(result.Text), headBudget)
		tail = truncateUTF8Suffix([]byte(result.Text), tailBudget)
		omitted = len(result.Text) - len(head) - len(tail)
	}
	middle = fmt.Sprintf("\n\n... %d bytes omitted ...\n\n", omitted)
	result.Text = string(head) + middle + string(tail) + notice
	return result
}

// writeToolOutput writes content to a new file named by pattern, which starts with "tool-" so the cleanup finds it.
func (r *ToolRegistry) writeToolOutput(pattern string, content []byte) (string, error) {
	r.toolOutputMu.Lock()
	defer r.toolOutputMu.Unlock()

	if r.toolOutputDir == "" {
		stateDir, err := appdirs.StateDir()
		if err != nil {
			return "", err
		}
		outputDir := filepath.Join(stateDir, "code-tool-output")
		if err := os.MkdirAll(outputDir, 0o700); err != nil {
			return "", err
		}
		if err := os.Chmod(outputDir, 0o700); err != nil {
			return "", err
		}
		cleanupToolOutputs(outputDir, time.Now().Add(-toolOutputRetention))
		if r.access != nil {
			r.access.read.add(outputDir, true)
		}
		r.toolOutputDir = outputDir
	}

	f, err := os.CreateTemp(r.toolOutputDir, pattern)
	if err != nil {
		return "", err
	}
	path := f.Name()
	defer func() {
		_ = f.Close()
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	if _, err := f.Write(content); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func cleanupToolOutputs(dir string, before time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "tool-") {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.ModTime().Before(before) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

func truncateUTF8Suffix(data []byte, maxBytes int) []byte {
	if len(data) <= maxBytes {
		return data
	}
	truncated := data[len(data)-maxBytes:]
	for len(truncated) > 0 && !utf8.Valid(truncated) {
		truncated = truncated[1:]
	}
	return truncated
}
