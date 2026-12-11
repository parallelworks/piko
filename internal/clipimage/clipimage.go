package clipimage

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // register GIF decoder for image.Decode/DecodeConfig
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register WebP decoder
)

// FileExts are the image files a prompt can attach by path.
var FileExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
}

// ErrNoClipboardImage indicates the system clipboard holds no image data.
var ErrNoClipboardImage = errors.New("no image on clipboard")

// Read returns the clipboard's image contents as PNG bytes plus
// its mime type. Returns ErrNoClipboardImage when the clipboard has no image.
func Read(ctx context.Context) ([]byte, string, error) {
	switch runtime.GOOS {
	case "darwin":
		return readClipboardImageDarwin(ctx)
	case "linux":
		return readClipboardImageLinux(ctx)
	default:
		return nil, "", ErrNoClipboardImage
	}
}

func readClipboardImageDarwin(ctx context.Context) ([]byte, string, error) {
	if path, err := exec.LookPath("pngpaste"); err == nil {
		out, err := exec.CommandContext(ctx, path, "-").Output()
		if err != nil || len(out) == 0 {
			return nil, "", ErrNoClipboardImage
		}
		return out, "image/png", nil
	}
	out, err := exec.CommandContext(ctx, "osascript", "-e", "the clipboard as «class PNGf»").Output()
	if err != nil {
		// osascript exits non-zero ("Can't make some data into the expected
		// type.") when the clipboard can't be coerced to PNG.
		return nil, "", ErrNoClipboardImage
	}
	data, err := parseOsascriptData(string(out))
	if err != nil {
		return nil, "", ErrNoClipboardImage
	}
	return data, "image/png", nil
}

// parseOsascriptData decodes osascript's AppleScript data literal output,
// «data PNGf<HEX>», into raw bytes.
func parseOsascriptData(out string) ([]byte, error) {
	s := strings.TrimSpace(out)
	start := strings.Index(s, "«data ")
	if start < 0 {
		return nil, errors.New("unexpected osascript output")
	}
	s = s[start+len("«data "):]
	end := strings.Index(s, "»")
	if end < 0 {
		return nil, errors.New("unterminated osascript data literal")
	}
	s = s[:end]
	if len(s) <= 4 {
		return nil, errors.New("osascript data literal too short")
	}
	return hex.DecodeString(s[4:]) // skip the 4-char type code (PNGf)
}

func readClipboardImageLinux(ctx context.Context) ([]byte, string, error) {
	if env.WaylandDisplay() != "" {
		if path, err := exec.LookPath("wl-paste"); err == nil {
			return readClipboardImageWayland(ctx, path)
		}
	}
	if path, err := exec.LookPath("xclip"); err == nil {
		return readClipboardImageX11(ctx, path)
	}
	return nil, "", errors.New("clipboard access requires xclip or wl-clipboard")
}

func readClipboardImageWayland(ctx context.Context, wlPaste string) ([]byte, string, error) {
	types, err := exec.CommandContext(ctx, wlPaste, "--list-types").Output()
	if err != nil || !slices.Contains(strings.Fields(string(types)), "image/png") {
		return nil, "", ErrNoClipboardImage
	}
	out, err := exec.CommandContext(ctx, wlPaste, "--no-newline", "--type", "image/png").Output()
	if err != nil || len(out) == 0 {
		return nil, "", ErrNoClipboardImage
	}
	return out, "image/png", nil
}

func readClipboardImageX11(ctx context.Context, xclip string) ([]byte, string, error) {
	targets, err := exec.CommandContext(ctx, xclip, "-selection", "clipboard", "-t", "TARGETS", "-o").Output()
	if err != nil || !slices.Contains(strings.Fields(string(targets)), "image/png") {
		return nil, "", ErrNoClipboardImage
	}
	out, err := exec.CommandContext(ctx, xclip, "-selection", "clipboard", "-t", "image/png", "-o").Output()
	if err != nil || len(out) == 0 {
		return nil, "", ErrNoClipboardImage
	}
	return out, "image/png", nil
}

// maxDecodePixels caps the decoded bitmap (~512MB RGBA): a compressed PNG can
// declare enormous dimensions that would OOM the process on decode.
const maxDecodePixels = 128 << 20

// jpegQuality matches the default Claude Code writes a resized JPEG at.
const jpegQuality = 80

// Size is the width and height of image data in pixels, read from its header; zero for data
// that is not an image this package decodes.
func Size(data []byte) (width, height int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

// Fit downscales image data to within maxBytes and maxDim a side, returning data that fits unchanged.
// A JPEG stays JPEG, since a photo as PNG is several times larger; anything else becomes PNG.
func Fit(data []byte, maxBytes, maxDim int) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if len(data) <= maxBytes && cfg.Width <= maxDim && cfg.Height <= maxDim {
		return data, nil
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxDecodePixels {
		return nil, fmt.Errorf("image is %dx%d pixels, too large to process", cfg.Width, cfg.Height)
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	encode := png.Encode
	if format == "jpeg" {
		encode = func(w io.Writer, m image.Image) error { return jpeg.Encode(w, m, &jpeg.Options{Quality: jpegQuality}) }
	}
	// Encoded size doesn't scale linearly with pixel count, so re-check and
	// shrink again until both limits hold.
	for range 8 {
		scale := 1.0
		b := img.Bounds()
		if b.Dx() > maxDim || b.Dy() > maxDim {
			scale = min(float64(maxDim)/float64(b.Dx()), float64(maxDim)/float64(b.Dy()))
		}
		if len(data) > maxBytes {
			scale = min(scale, math.Sqrt(float64(maxBytes)/float64(len(data))))
		}
		if scale < 1.0 {
			w := max(int(float64(b.Dx())*scale), 1)
			h := max(int(float64(b.Dy())*scale), 1)
			dst := image.NewRGBA(image.Rect(0, 0, w, h))
			draw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
			img = dst
		}
		var buf bytes.Buffer
		if err := encode(&buf, img); err != nil {
			return nil, err
		}
		data = buf.Bytes()
		bounds := img.Bounds()
		if len(data) <= maxBytes && bounds.Dx() <= maxDim && bounds.Dy() <= maxDim {
			return data, nil
		}
	}
	return nil, fmt.Errorf("image could not be reduced below %d bytes", maxBytes)
}
