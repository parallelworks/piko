package antigravity

import (
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

func TestPromptKeepsToAgysMediaLimitByLeavingOutTheOldestImages(t *testing.T) {
	image := acp.ImageBlock(strings.Repeat("A", 16<<20), "image/png") // 12 MiB decoded
	prompt := []acp.ContentBlock{acp.TextBlock("three frames"), image, image, acp.TextBlock("and one more"), image}
	fit := withinMediaLimit(prompt)
	require.Len(t, fit, 5)
	require.Equal(t, imageLeftOut, fit[1].Text.Text)
	require.NotNil(t, fit[2].Image)
	require.NotNil(t, fit[4].Image)
	require.NotNil(t, prompt[1].Image, "the caller's blocks changed")
	require.Equal(t, prompt[2:], withinMediaLimit(prompt[2:]))
}
