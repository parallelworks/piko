package piko

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadVideoUnavailableOnWindows(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"ffmpeg.exe", "ffprobe.exe"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("placeholder"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	if _, _, ok := videoReaders(); ok {
		t.Fatal("ReadVideo registered without secure file-descriptor access")
	}
	tool := &ReadVideoTool{workspace: dir}
	if _, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"capture.mp4"}`)); err == nil || !strings.Contains(err.Error(), "unavailable on Windows") {
		t.Fatalf("direct ReadVideo execution error = %v", err)
	}
}
