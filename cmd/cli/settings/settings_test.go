package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestAttributionEnabled(t *testing.T) {
	on := true
	off := false
	cases := []struct {
		name string
		val  *bool
		want bool
	}{
		{"unset defaults on", nil, true},
		{"explicitly on", &on, true},
		{"explicitly off", &off, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := CodeSettings{IncludeCoAuthoredBy: tc.val}
			if got := c.AttributionEnabled(); got != tc.want {
				t.Errorf("AttributionEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
}

// xdgHome points HOME at a fresh temp dir and clears XDG overrides so settings
// resolve under <home>/.config/pw deterministically.
func xdgHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(v, "")
	}
	return home
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMigratesLegacy(t *testing.T) {
	home := xdgHome(t)
	legacy := filepath.Join(home, "pw", "settings.json")
	writeJSON(t, legacy, map[string]any{"code": map[string]any{"model": "claude-opus-4-8"}})

	if got := LoadCode(); got.Model != "claude-opus-4-8" {
		t.Fatalf("model not loaded from legacy: %+v", got)
	}

	newPath := filepath.Join(home, ".config", "pw", "settings.json")
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("settings not migrated to XDG: %v", err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("legacy settings should be gone after migration")
	}
}

func TestLoadFromXDG(t *testing.T) {
	home := xdgHome(t)
	writeJSON(t, filepath.Join(home, ".config", "pw", "settings.json"),
		map[string]any{"code": map[string]any{"allocation": "alloc-1"}})

	if got := LoadCode(); got.Allocation != "alloc-1" {
		t.Fatalf("allocation not loaded from XDG: %+v", got)
	}
}

func TestSaveWritesXDGAndPreservesUnmodeled(t *testing.T) {
	home := xdgHome(t)
	legacy := filepath.Join(home, "pw", "settings.json")
	writeJSON(t, legacy, map[string]any{"future": map[string]any{"x": 1}})

	SaveCodeModel("claude-sonnet-4-6")

	newPath := filepath.Join(home, ".config", "pw", "settings.json")
	data, err := os.ReadFile(newPath)
	if err != nil {
		t.Fatalf("settings not written to XDG: %v", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["future"]; !ok {
		t.Fatal("unmodeled 'future' key was dropped on save")
	}
	if _, ok := raw["code"]; !ok {
		t.Fatal("code key not written")
	}
}

func TestLoadNeither(t *testing.T) {
	xdgHome(t)
	got := LoadCode()
	if got.Model != "" || got.Allocation != "" || got.PermissionMode != "" || len(got.AllowedTools) != 0 {
		t.Fatalf("expected empty settings, got %+v", got)
	}
}
