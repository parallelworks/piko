package piko

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLimitToolResultSavesFullOutputAndKeepsHeadAndTail(t *testing.T) {
	setTestHome(t)
	approved := map[string]bool{}
	registry := &ToolRegistry{access: &workspaceAccess{read: newApprovedDirectories(approved)}}
	full := "HEAD\n" + strings.Repeat("é middle ", maxToolOutputBytes) + "\nTAIL"

	result := registry.limitToolResult("WebFetch", TextResult(full))

	assert.LessOrEqual(t, len(result.Text), maxWebFetchOutputBytes)
	assert.True(t, utf8.ValidString(result.Text))
	assert.Contains(t, result.Text, "HEAD")
	assert.Contains(t, result.Text, "TAIL")
	assert.Contains(t, result.Text, "output truncated to 32KB")
	marker := "Full output saved to: "
	start := strings.Index(result.Text, marker)
	require.NotEqual(t, -1, start)
	path, _, _ := strings.Cut(result.Text[start+len(marker):], "\n")
	saved, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, full, string(saved))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	assert.True(t, dirSetContains(approved, fspath.Canonicalize(path)))
}

func TestLimitToolResultUsesSharedDefaultForOtherTools(t *testing.T) {
	setTestHome(t)
	registry := &ToolRegistry{}
	result := registry.limitToolResult("mcp__docs__lookup", TextResult(strings.Repeat("x", maxToolOutputBytes+1)))
	assert.Contains(t, result.Text, "output truncated to 50KB")
}

// The transcript detects a spilled result by the opening text of the notice
// below, which it cannot import (tui cannot depend on code). This pins the two
// ends together so a reworded notice fails here rather than silently turning
// every oversized result's summary into a wrong line count.
func TestOversizedResultReadsAsTruncated(t *testing.T) {
	setTestHome(t)
	registry := &ToolRegistry{access: &workspaceAccess{read: newApprovedDirectories(nil)}}
	var full strings.Builder
	for i := 1; full.Len() <= maxToolOutputBytes; i++ {
		fmt.Fprintf(&full, "%6d\tline %d\n", i, i)
	}

	limited := registry.limitToolResult("ReadFile", TextResult(full.String()))

	summary := tui.ToolSummary("ReadFile", `{"file_path":"big.go"}`, limited.Text, false)
	assert.Contains(t, summary, "(output truncated)")
	assert.Contains(t, summary, "Read ")
	// The notice itself must not be counted as file content.
	assert.NotContains(t, summary, "output truncated to")
}
