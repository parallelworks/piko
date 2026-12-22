package antigravity

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"slices"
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

func TestPromptLeavesOutImagesAgyWouldRefuse(t *testing.T) {
	picture := image.NewPaletted(image.Rect(0, 0, 40, 40), color.Palette{color.Black, color.White})
	var pngData, gifData bytes.Buffer
	require.NoError(t, png.Encode(&pngData, picture))
	require.NoError(t, gif.Encode(&gifData, picture, nil))
	block := func(data []byte, mime string) acp.ContentBlock {
		return acp.ImageBlock(base64.StdEncoding.EncodeToString(data), mime)
	}
	whole, animation := block(pngData.Bytes(), "image/png"), block(gifData.Bytes(), "image/gif")
	note := acp.TextBlock(ImageUnreadable)
	prompt := []acp.ContentBlock{
		acp.TextBlock("look"), whole, animation,
		block(pngData.Bytes(), "image/jpeg"),
		block(pngData.Bytes()[:pngData.Len()/2], "image/png"),
		block(gifData.Bytes()[:gifData.Len()/2], "image/gif"),
		acp.ImageBlock("not base64", "image/png"),
	}
	before := slices.Clone(prompt)
	require.Equal(t, []acp.ContentBlock{acp.TextBlock("look"), whole, animation, whole, note, note, note}, readableImages(prompt))
	require.Equal(t, before, prompt, "the caller's blocks changed")
}
