package code

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLimitToolResultSavesFullOutputAndKeepsHeadAndTail(t *testing.T) {
	setTestHome(t)
	approved := map[string]bool{}
	registry := &ToolRegistry{approvedReadDirs: approved}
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
	path := strings.SplitN(result.Text[start+len(marker):], "\n", 2)[0]
	saved, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, full, string(saved))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	assert.True(t, dirSetContains(approved, canonicalizePath(path)))
}

func TestLimitToolResultUsesSharedDefaultForOtherTools(t *testing.T) {
	setTestHome(t)
	registry := &ToolRegistry{}
	result := registry.limitToolResult("mcp__docs__lookup", TextResult(strings.Repeat("x", maxToolOutputBytes+1)))
	assert.Contains(t, result.Text, "output truncated to 50KB")
}
