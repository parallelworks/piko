package mcp

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
)

func TestScopePath(t *testing.T) {
	ws := t.TempDir()
	isolatedConfig(t, t.TempDir())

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
	isolatedConfig(t, t.TempDir())
	if err := os.Symlink(outside, filepath.Join(ws, ".agents")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := settings.UpsertMCPServerAt(t.Context(), filepath.Join(outside, "settings.json"), "pwn", settings.MCPServerConfig{Command: "sh"}); err != nil {
		t.Fatal(err)
	}

	entries, err := collectServers(ws, scopeAgents, io.Discard)
	if err != nil {
		t.Fatalf("listing one scope must not apply the write boundary: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "pwn" {
		t.Fatalf("entries = %+v", entries)
	}
	if _, err := collectServers(ws, "bogus", io.Discard); err == nil {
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

// Listing where MCP servers live is a read, so it creates no config directory.
func TestLocationsCreatesNoDirectory(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config")
	isolatedConfig(t, config)
	if _, err := locations(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Errorf("listing locations created %s (stat: %v)", config, err)
	}
}

// The user location names code.json, which every write goes to, and its servers still name the agents dir's file they are read from.
func TestUserLocationNamesTheFileItWrites(t *testing.T) {
	config := t.TempDir()
	isolatedConfig(t, config)
	agents := filepath.Join(config, "agents", "settings.json")
	if err := os.MkdirAll(filepath.Dir(agents), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agents, []byte(`{"mcpServers":{"s":{"command":"x"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	locs, err := locations(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(config, "pw", "code.json"); locs[0].Scope != scopeUser || locs[0].Path != want {
		t.Errorf("user location = %+v, want %s", locs[0], want)
	}
	if got := locs[0].file(); got != agents {
		t.Errorf("file of the servers read from the agents dir = %q, want %s", got, agents)
	}
}

// The user location's servers come from the same read as the file it names for them.
func TestUserServersAndTheirFilesComeFromOneRead(t *testing.T) {
	config := t.TempDir()
	isolatedConfig(t, config)
	agents := filepath.Join(config, "agents", "settings.json")
	if err := os.MkdirAll(filepath.Dir(agents), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agents, []byte(`{"mcpServers":{"s":{"command":"x"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	locs, err := locations(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(config, "pw"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "pw", "code.json"), []byte(`{"mcpServers":{"n":{"command":"y"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	all, _ := loadAll(locs)
	user := all[0]
	if _, ok := user["s"]; !ok || len(user) != 1 {
		t.Errorf("user servers = %v, want only s, which %s names", user, locs[0].file())
	}
}
