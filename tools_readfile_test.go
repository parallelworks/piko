package code

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
