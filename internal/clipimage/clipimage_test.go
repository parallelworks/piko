package clipimage

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"strings"
	"testing"
)

func TestParseOsascriptData(t *testing.T) {
	data, err := parseOsascriptData("«data PNGf89504E470D0A1A0A»\n")
	if err != nil {
		t.Fatalf("parseOsascriptData: %v", err)
	}
	want := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	if !bytes.Equal(data, want) {
		t.Fatalf("got %x, want %x", data, want)
	}

	for _, bad := range []string{"", "no data here", "«data PNGf», ", "«data PNGfZZ»"} {
		if _, err := parseOsascriptData(bad); err == nil {
			t.Errorf("parseOsascriptData(%q) expected error", bad)
		}
	}
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestFitImageUnchangedWithinLimits(t *testing.T) {
	data := encodePNG(t, image.NewRGBA(image.Rect(0, 0, 10, 10)))
	out, err := Fit(data, 1<<20, 100)
	if err != nil {
		t.Fatalf("Fit: %v", err)
	}
	if !bytes.Equal(out, data) {
		t.Fatal("in-limit image should be returned unchanged")
	}
}

func TestFitImageDimensionCap(t *testing.T) {
	data := encodePNG(t, image.NewRGBA(image.Rect(0, 0, 900, 30)))
	out, err := Fit(data, 1<<20, 100)
	if err != nil {
		t.Fatalf("Fit: %v", err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("DecodeConfig: %v", err)
	}
	if cfg.Width > 100 || cfg.Height > 100 {
		t.Fatalf("dimensions %dx%d exceed cap 100", cfg.Width, cfg.Height)
	}
}

func TestFitImageByteCap(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	img := image.NewRGBA(image.Rect(0, 0, 256, 256))
	for i := range img.Pix {
		img.Pix[i] = byte(rng.Intn(256))
	}
	data := encodePNG(t, img)
	const maxBytes = 20 << 10
	if len(data) <= maxBytes {
		t.Fatalf("noise PNG unexpectedly small (%d bytes); test needs an oversized input", len(data))
	}
	out, err := Fit(data, maxBytes, 8000)
	if err != nil {
		t.Fatalf("Fit: %v", err)
	}
	if len(out) > maxBytes {
		t.Fatalf("output %d bytes exceeds cap %d", len(out), maxBytes)
	}
	if _, err := png.Decode(bytes.NewReader(out)); err != nil {
		t.Fatalf("output is not valid PNG: %v", err)
	}
}

func TestFitImageKeepsJPEGAsJPEG(t *testing.T) {
	var data bytes.Buffer
	if err := jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 900, 30)), nil); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	out, err := Fit(data.Bytes(), 1<<20, 100)
	if err != nil {
		t.Fatalf("Fit: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("DecodeConfig: %v", err)
	}
	if format != "jpeg" || cfg.Width > 100 {
		t.Fatalf("got a %dx%d %s, want a JPEG within 100px", cfg.Width, cfg.Height, format)
	}
}

func TestFitImageOpaquePixelsSurvive(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 400, 400))
	for y := range 400 {
		for x := range 400 {
			img.Set(x, y, color.RGBA{R: 200, G: 10, B: 10, A: 255})
		}
	}
	out, err := Fit(encodePNG(t, img), 1<<20, 100)
	if err != nil {
		t.Fatalf("Fit: %v", err)
	}
	decoded, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	r, _, _, a := decoded.At(50, 50).RGBA()
	if a != 0xffff || r < 0xb000 {
		t.Fatalf("scaled pixel lost color: r=%x a=%x", r, a)
	}
}

// forgePNGHeader builds a valid PNG signature+IHDR declaring w x h with no
// pixel data, so dimension gates can be tested without allocating the bitmap.
func forgePNGHeader(t *testing.T, w, h uint32) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	chunk := make([]byte, 0, 17)
	chunk = append(chunk, "IHDR"...)
	chunk = binary.BigEndian.AppendUint32(chunk, w)
	chunk = binary.BigEndian.AppendUint32(chunk, h)
	chunk = append(chunk, 8, 2, 0, 0, 0)
	if err := binary.Write(&buf, binary.BigEndian, uint32(13)); err != nil {
		t.Fatalf("write length: %v", err)
	}
	buf.Write(chunk)
	if err := binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(chunk)); err != nil {
		t.Fatalf("write crc: %v", err)
	}
	return buf.Bytes()
}

func TestFitImageRejectsHugeDeclaredDimensions(t *testing.T) {
	data := forgePNGHeader(t, 30000, 30000)
	_, err := Fit(data, 5<<20, 8000)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("declared 30000x30000 must be rejected before decode, got err=%v", err)
	}
}
