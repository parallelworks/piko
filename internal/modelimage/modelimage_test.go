package modelimage

import (
	"bytes"
	"image"
	"image/color/palette"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A GIF over the model's size limit comes back within it as a PNG, and is labelled as one.
func TestReadFileFitsTheImageAndNamesItsNewType(t *testing.T) {
	var data bytes.Buffer
	require.NoError(t, gif.Encode(&data, image.NewPaletted(image.Rect(0, 0, MaxDim+100, 20), palette.Plan9), nil))
	path := filepath.Join(t.TempDir(), "wide.gif")
	require.NoError(t, os.WriteFile(path, data.Bytes(), 0o600))
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()

	img, ok := ReadFile(f, path)
	require.True(t, ok)
	cfg, format, err := image.DecodeConfig(bytes.NewReader(img.Data))
	require.NoError(t, err)
	require.Equal(t, MaxDim, cfg.Width)
	require.Equal(t, "png", format)
	require.Equal(t, "image/png", img.Mime)
}

// The decoders skip what follows a picture, so padding makes a small one too large for the model.
func TestFitKeepsToTheByteLimit(t *testing.T) {
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 20, 20))))
	data.Write(make([]byte, MaxBytes))

	fitted, err := Fit(data.Bytes())
	require.NoError(t, err)
	require.LessOrEqual(t, len(fitted), MaxBytes)
	_, err = png.Decode(bytes.NewReader(fitted))
	require.NoError(t, err)
}
