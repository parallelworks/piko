//go:build !windows

package settings

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

func TestWorkspaceDefinitionPathsSkipsNonDirectorySkillRoot(t *testing.T) {
	ws := t.TempDir()
	root := filepath.Join(ws, ".agents", "skills")
	if err := os.MkdirAll(filepath.Dir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(root, 0o644); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}
	if files, _ := workspaceDefinitions(ws, nil); slices.Contains(files, root) {
		t.Fatalf("non-directory skill root was admitted to workspace trust: %v", files)
	}
}

// The pre-approval trust scan must not read a non-regular file: a repo symlinking
// .mcp.json to a FIFO/device would otherwise hang or grow unbounded before the
// user approves anything.
func TestWorkspaceTrustSkipsNonRegularSettingsFile(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	writeJSON(t, filepath.Join(ws, ".agents", "settings.json"), map[string]any{"model": "repo:m"})
	fifo := filepath.Join(ws, ".mcp.json")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}

	done := make(chan []string, 1)
	go func() { done <- WorkspaceSettingsPaths(ws) }()
	select {
	case files := <-done:
		if slices.Contains(files, fifo) {
			t.Error("a FIFO .mcp.json was admitted to the trust surface")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("WorkspaceSettingsPaths blocked on a non-regular .mcp.json")
	}
}
