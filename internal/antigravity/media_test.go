package antigravity

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/gif"
	"image/png"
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

func TestPromptShowsAGIFAsAPNG(t *testing.T) {
	frame := func(c color.Color) *image.Paletted {
		return image.NewPaletted(image.Rect(0, 0, 3, 2), color.Palette{c})
	}
	red := color.RGBA{R: 255, A: 255}
	var data bytes.Buffer
	require.NoError(t, gif.EncodeAll(&data, &gif.GIF{Image: []*image.Paletted{frame(red), frame(color.Black)}, Delay: []int{1, 1}}))
	broken := acp.ImageBlock("AAAA", "image/gif")
	prompt := []acp.ContentBlock{acp.TextBlock("look"), acp.ImageBlock(base64.StdEncoding.EncodeToString(data.Bytes()), "image/gif"), broken}
	shown := withoutGIFs(prompt)
	require.Len(t, shown, 3)
	require.Equal(t, "image/png", shown[1].Image.MimeType)
	first, err := png.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(shown[1].Image.Data)))
	require.NoError(t, err)
	require.Equal(t, image.Rect(0, 0, 3, 2), first.Bounds())
	require.Equal(t, red, color.RGBAModel.Convert(first.At(1, 1)))
	require.Equal(t, acp.TextBlock(GIFLeftOut), shown[2])
	require.Equal(t, "image/gif", prompt[1].Image.MimeType, "the caller's blocks changed")
	require.Equal(t, broken, prompt[2], "the caller's blocks changed")
}
