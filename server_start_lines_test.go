package code

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/require"
)

// A long session edits the same few files many times over, and numbering its edits reads each once.
func TestSessionHistoryReadsAnEditedFileOnce(t *testing.T) {
	workspace := t.TempDir()
	const size = 1 << 20
	body := strings.Repeat("// filler\n", size/10) + "const x = 2\n"
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "a.go"), []byte(body), 0o600))
	items := make([]serverapi.HistoryItem, 64)
	for i := range items {
		items[i] = serverapi.HistoryItem{Kind: "tool_call", ToolName: "EditFile", ToolArgs: `{"path":"a.go","old_string":"const x = 1","new_string":"const x = 2"}`}
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	withStartLines(items, workspace)
	runtime.ReadMemStats(&after)

	for _, item := range items {
		require.Equal(t, size/10+1, item.StartLine)
	}
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(8*size), "the file was read for more than one of its %d edits", len(items))
}
