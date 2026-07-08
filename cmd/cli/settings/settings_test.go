package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMCPServerTimeoutParsing(t *testing.T) {
	cases := []struct {
		name string
		json string
		want time.Duration
	}{
		{"bare number is milliseconds", `{"timeout": 60000}`, 60 * time.Second},
		{"float number is milliseconds", `{"timeout": 1500.5}`, 1500500 * time.Microsecond},
		{"unit suffix seconds", `{"timeout": "60s"}`, 60 * time.Second},
		{"unit suffix minutes", `{"timeout": "2m"}`, 2 * time.Minute},
		{"string number is milliseconds", `{"timeout": "500"}`, 500 * time.Millisecond},
		{"omitted is zero", `{}`, 0},
		{"invalid string is unset, not an error", `{"timeout": "soon"}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cfg MCPServerConfig
			if err := json.Unmarshal([]byte(tc.json), &cfg); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := time.Duration(cfg.Timeout); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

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
// resolve under <home>/.config/agents deterministically.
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

func TestMigratesLegacyCodeKey(t *testing.T) {
	home := xdgHome(t)
	// Merged pw code stored its config under the `code` key in the shared pw file.
	pwFile := filepath.Join(home, ".config", "pw", "settings.json")
	writeJSON(t, pwFile, map[string]any{
		"code":  map[string]any{"model": "claude-opus-4-8", "permissionMode": "accept-edits"},
		"other": map[string]any{"keep": true},
	})

	got := LoadCode()
	if got.Model != "claude-opus-4-8" || got.PermissionMode != "accept-edits" {
		t.Fatalf("legacy code settings not migrated: %+v", got)
	}

	if _, err := os.Stat(filepath.Join(home, ".config", "agents", "settings.json")); err != nil {
		t.Fatalf("agents settings not created on migration: %v", err)
	}

	// The code key is stripped from the pw file; sibling keys survive.
	data, err := os.ReadFile(pwFile)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["code"]; ok {
		t.Error("code key should be stripped from pw settings after migration")
	}
	if _, ok := raw["other"]; !ok {
		t.Error("sibling keys should be preserved in pw settings")
	}
}

func TestLoadFromXDG(t *testing.T) {
	home := xdgHome(t)
	writeJSON(t, filepath.Join(home, ".config", "agents", "settings.json"),
		map[string]any{"allocation": "alloc-1"})

	if got := LoadCode(); got.Allocation != "alloc-1" {
		t.Fatalf("allocation not loaded from XDG: %+v", got)
	}
}

func TestSaveWritesXDGAndPreservesUnmodeled(t *testing.T) {
	home := xdgHome(t)
	path := filepath.Join(home, ".config", "agents", "settings.json")
	writeJSON(t, path, map[string]any{"future": 1})

	SaveCodeModel("claude-sonnet-4-6")

	data, err := os.ReadFile(path)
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
	if _, ok := raw["model"]; !ok {
		t.Fatal("model key not written")
	}
}

func TestSaveCodeModelAtNullFile(t *testing.T) {
	home := xdgHome(t)
	path := filepath.Join(home, ".config", "agents", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("null"), 0o644); err != nil {
		t.Fatal(err)
	}

	SaveCodeModel("claude-sonnet-4-6")

	if got := LoadCode(); got.Model != "claude-sonnet-4-6" {
		t.Fatalf("model not saved over a null settings file: %+v", got)
	}
}

func TestLoadNeither(t *testing.T) {
	xdgHome(t)
	got := LoadCode()
	if got.Model != "" || got.Allocation != "" || got.PermissionMode != "" || len(got.AllowedTools) != 0 {
		t.Fatalf("expected empty settings, got %+v", got)
	}
}
