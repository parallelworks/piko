package antigravity

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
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

// agy passes on an animated WebP without decoding it, and the model's API refuses the request over a damaged one.
func TestImageTypeReadsAnimatedWebPs(t *testing.T) {
	for name, encoded := range map[string]string{
		"lossless": "UklGRoQAAABXRUJQVlA4WAoAAAACAAAADwAADwAAQU5JTQYAAAD/////AABBTk1GKAAAAAAAAAAAAA8AAA8AAGQAAAJWUDhMDwAAAC8PwAMABxD1j/4HIqL/AQBBTk1GKAAAAAAAAAAAAA8AAA8AAGQAAABWUDhMDwAAAC8PwAMABxDR//4HIqL/AQA=",
		"lossy":    "UklGRsAAAABXRUJQVlA4WAoAAAACAAAADwAADwAAQU5JTQYAAAD/////AABBTk1GSAAAAAAAAAAAAA8AAA8AAGQAAAJWUDggMAAAANABAJ0BKhAAEAACADQloAJ0ugH4AAOwAP7w6Pf/ILlhdcjX/yA/5Af8gP/48gAAAEFOTUZEAAAAAAAAAAAADwAADwAAZAAAAFZQOCAsAAAAlAEAnQEqEAAQAAAANCWgAnS6AAOYAP75k2//kB//kB//kB//ID/iF3sgMAA=",
		"alpha":    "UklGRiwBAABXRUJQVlA4WAoAAAASAAAADwAADwAAQU5JTQYAAAD/////AABBTk1GdAAAAAAAAAAAAA8AAA8AAGQAAAJBTFBIJAAAAAF/IBBIMtifeIWISB3MAkCjEEssscQSSyyxzGB/RP8DlNPdX1ZQOCAwAAAA0AEAnQEqEAAQAAIANCWgAnS6AfgAA7AA/vDEC/8guWF1yNf/ID/kB/yA//jyAAAAQU5NRoQAAAAAAAAAAAAPAAAPAABkAAACQUxQSDgAAAABfyAQSDLYn3iFiEgdUEW2DRVUUEEFFVRQQQUVVFBBBRVUUMHXdojofwYiiUyh0ugMJovN4fL4AFZQOCAsAAAAkAEAnQEqEAAQAAIANCWgAnS6AAOYAP75k2//kB//kB//kB//ID/iF3sgMAA=",
	} {
		t.Run(name, func(t *testing.T) {
			data, err := base64.StdEncoding.DecodeString(encoded)
			require.NoError(t, err)
			mime, ok := ImageType(data)
			require.True(t, ok)
			require.Equal(t, "image/webp", mime)
			frame := bytes.Index(data, []byte("ANMF"))
			// edited is the file with b at offset at from its first frame, the frame's header being the chunk's first 16 bytes.
			edited := func(at int, b ...byte) []byte {
				return slices.Replace(slices.Clone(data), frame+at, frame+at+len(b), b...)
			}
			// sized is the start of the file as a whole one, naming its own length.
			sized := func(end int) []byte {
				cut := slices.Clone(data[:end])
				binary.LittleEndian.PutUint32(cut[4:], uint32(end-8))
				return cut
			}
			for damage, damaged := range map[string][]byte{
				"cut short":                     data[:len(data)-4],
				"cut in its first frame":        sized(frame + 40),
				"no frames":                     sized(frame),
				"a frame larger than the image": edited(8+6, 0xff, 0x3f, 0, 0xff, 0x3f, 0),
				"a frame of another size":       edited(8+6, 7, 0, 0, 7, 0, 0),
				"a frame with no image":         edited(bytes.Index(data[frame:], []byte("VP8")), 'X'),
			} {
				_, ok := ImageType(damaged)
				require.False(t, ok, damage)
			}
		})
	}
}
