package code

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

const attributionMarker = "Generated with [pw code](https://parallelworks.com)"

func newTestRegistry(ws string) *ToolRegistry {
	return NewToolRegistry(ToolRegistryConfig{
		Workspace: ws,
		Engine:    permissions.NewEngine(permissions.ModeReadOnly, nil),
	})
}

func TestBuildSystemPromptIncludesAttributionByDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir reads USERPROFILE on Windows

	ws := t.TempDir()
	prompt := BuildSystemPrompt(ws, permissions.ModeReadOnly, newTestRegistry(ws))
	if !strings.Contains(prompt, attributionMarker) {
		t.Error("expected attribution instruction in the default system prompt")
	}
}

func TestBuildSystemPromptOmitsAttributionWhenDisabled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	ws := t.TempDir()
	cfgDir := filepath.Join(ws, ".pw", "code")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"includeCoAuthoredBy": false}`), 0o644); err != nil {
		t.Fatal(err)
	}

	prompt := BuildSystemPrompt(ws, permissions.ModeReadOnly, newTestRegistry(ws))
	if !strings.Contains(prompt, "You are a coding agent") {
		t.Fatal("system prompt did not render; the absence assertion would be vacuous")
	}
	if strings.Contains(prompt, attributionMarker) {
		t.Error("expected no attribution instruction when includeCoAuthoredBy is false")
	}
}
