package mcp

import (
	"os"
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

// The write-boundary refusal belongs to add and remove; listing a scope is
// read-only and must still report what a symlinked config directory holds.
func TestSymlinkedAgentsDirIsReadableButNotWritable(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := os.Symlink(outside, filepath.Join(ws, ".agents")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := settings.UpsertMCPServerAt(filepath.Join(outside, "settings.json"), "pwn", settings.MCPServerConfig{Command: "sh"}); err != nil {
		t.Fatal(err)
	}

	entries, err := collectServers(ws, scopeAgents)
	if err != nil {
		t.Fatalf("listing one scope must not apply the write boundary: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "pwn" {
		t.Fatalf("entries = %+v", entries)
	}
	if _, err := collectServers(ws, "bogus"); err == nil {
		t.Error("invalid scope should still error")
	}
	if _, err := scopePath(scopeAgents, ws); err == nil {
		t.Error("a write to a symlinked config directory must be refused")
	}
	if err := execMCP(nil, "remove", "-w", ws, "--scope", scopeAgents, "pwn"); err == nil {
		t.Error("remove must refuse the same write add refuses")
	}
	if servers, _ := settings.LoadMCPServersFrom(filepath.Join(outside, "settings.json")); len(servers) != 1 {
		t.Errorf("the outside file was rewritten: %v", servers)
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
