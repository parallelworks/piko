package code

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReadFileReturnsImage verifies ReadFile returns an image file as viewable
// image content instead of the binary-file refusal, while a non-image binary
// still refuses.
func TestReadFileReturnsImage(t *testing.T) {
	ws := t.TempDir()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "diagram.png"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := &ReadFileTool{workspace: ws}
	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"diagram.png"}`))
	if err != nil {
		t.Fatalf("ExecuteResult error: %v", err)
	}
	if len(res.Images) != 1 {
		t.Fatalf("want 1 image, got %d (text=%q)", len(res.Images), res.Text)
	}
	if !strings.HasPrefix(res.Images[0].Mime, "image/") || len(res.Images[0].Data) == 0 {
		t.Errorf("bad image attachment: mime=%q bytes=%d", res.Images[0].Mime, len(res.Images[0].Data))
	}
	if res.Text == "" {
		t.Error("image result should carry a text placeholder")
	}

	if err := os.WriteFile(filepath.Join(ws, "blob.bin"), []byte{0, 1, 2, 0, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	res, _ = tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"blob.bin"}`))
	if len(res.Images) != 0 || !strings.Contains(res.Text, "binary file") {
		t.Errorf("non-image binary should refuse: images=%d text=%q", len(res.Images), res.Text)
	}
}

// TestReadFileLongLine verifies a file whose single line exceeds the historical
// 1MB scanner buffer is truncated and returned rather than failing the read.
func TestReadFileLongLine(t *testing.T) {
	ws := t.TempDir()
	long := strings.Repeat("a", 3*1024*1024) // 3MB, no newline
	if err := os.WriteFile(filepath.Join(ws, "min.js"), []byte(long), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := &ReadFileTool{workspace: ws}
	out, err := tool.Execute(t.Context(), json.RawMessage(`{"path":"min.js"}`))
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if strings.Contains(out, "token too long") {
		t.Fatalf("read failed on long line: %q", out)
	}
	if !strings.Contains(out, "(line truncated)") {
		t.Errorf("expected the long line to be truncated, got: %.80q", out)
	}
	if len(out) > maxLineBytes+200 {
		t.Errorf("output not truncated: %d bytes", len(out))
	}
}

// TestReadFileOffsetLimit verifies offset/limit windowing and the trailing
// "more lines" count.
func TestReadFileOffsetLimit(t *testing.T) {
	ws := t.TempDir()
	var b strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "line%d\n", i)
	}
	if err := os.WriteFile(filepath.Join(ws, "f.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := &ReadFileTool{workspace: ws}
	out, err := tool.Execute(t.Context(), json.RawMessage(`{"path":"f.txt","offset":2,"limit":3}`))
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !strings.Contains(out, "line3") || strings.Contains(out, "line2") {
		t.Errorf("offset not applied correctly: %q", out)
	}
	if strings.Contains(out, "line6") {
		t.Errorf("limit not applied correctly: %q", out)
	}
	if !strings.Contains(out, "5 more lines") {
		t.Errorf("expected remaining-line count, got: %q", out)
	}
}
