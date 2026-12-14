//go:build !windows

package piko

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A SKILL.md that is a FIFO (e.g. committed as a symlink to a pipe/device)
// must be skipped before the read: without the regular-file guard this test
// would hang forever on the open.
func TestLoadSkillsSkipsNonRegularSkillFile(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	root := filepath.Join(ws, ".agents", "skills", "fifo-skill")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "SKILL.md"), 0o644); err != nil {
		t.Fatal(err)
	}

	skills, diags := LoadSkillsWithDiagnostics(ws)
	if _, ok := skills["fifo-skill"]; ok {
		t.Error("non-regular SKILL.md was loaded")
	}
	found := false
	for _, d := range diags {
		if strings.Contains(d.Path, "fifo-skill") && strings.Contains(d.Reason, "not a regular file") {
			found = true
		}
	}
	if !found {
		t.Errorf("no diagnostic for the non-regular SKILL.md: %+v", diags)
	}
}

func TestLoadSkillsSkipsNonDirectorySkillRoot(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	root := filepath.Join(ws, ".agents", "skills")
	if err := os.MkdirAll(filepath.Dir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(root, 0o644); err != nil {
		t.Fatal(err)
	}

	skills, diags := LoadSkillsWithDiagnostics(ws)
	if discovered := discoveredSkills(skills); len(discovered) != 0 {
		t.Fatalf("skills loaded from a non-directory root: %+v", discovered)
	}
	found := false
	for _, d := range diags {
		if d.Path == root && strings.Contains(d.Reason, "not a directory") {
			found = true
		}
	}
	if !found {
		t.Errorf("no diagnostic for the non-directory root: %+v", diags)
	}
}
