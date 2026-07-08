package mcp

import (
	"path/filepath"
	"testing"

	"github.com/parallelworks/core/cmd/cli/settings"
)

func TestScopePath(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cases := map[string]string{
		scopeProject: filepath.Join(ws, ".mcp.json"),
		scopeAgents:  filepath.Join(ws, ".agents", "settings.json"),
		scopeLocal:   filepath.Join(ws, ".agents", "settings.local.json"),
	}
	for scope, want := range cases {
		got, err := scopePath(scope, ws)
		if err != nil || got != want {
			t.Errorf("scopePath(%s): got %s, %v; want %s", scope, got, err, want)
		}
	}
	if got, err := scopePath(scopeUser, ws); err != nil || got == "" {
		t.Errorf("scopePath(user): got %q, %v", got, err)
	}
	if _, err := scopePath("bogus", ws); err == nil {
		t.Error("invalid scope should error")
	}
}

func TestEffectiveIndex(t *testing.T) {
	srv := map[string]settings.MCPServerConfig{"a": {Command: "x"}}
	cases := []struct {
		name string
		all  []map[string]settings.MCPServerConfig
		want int
	}{
		{"none", []map[string]settings.MCPServerConfig{nil, nil, nil, nil}, -1},
		{"global only", []map[string]settings.MCPServerConfig{srv, nil, nil, nil}, 0},
		{"local shadows global", []map[string]settings.MCPServerConfig{srv, nil, nil, srv}, 3},
		{"mcp.json shadows global", []map[string]settings.MCPServerConfig{srv, srv, nil, nil}, 1},
	}
	for _, tc := range cases {
		if got := effectiveIndex(tc.all); got != tc.want {
			t.Errorf("%s: got %d want %d", tc.name, got, tc.want)
		}
	}
}
