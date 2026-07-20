package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

func TestMCPDurationMarshalJSON(t *testing.T) {
	cfg := MCPServerConfig{Command: "npx", Timeout: MCPDuration(60 * time.Second)}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if got := string(raw["timeout"]); got != "60000" {
		t.Errorf("timeout should marshal as int milliseconds, got %s", got)
	}

	var back MCPServerConfig
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.Timeout != cfg.Timeout {
		t.Errorf("round-trip mismatch: %v != %v", back.Timeout, cfg.Timeout)
	}

	data, err = json.Marshal(MCPServerConfig{Command: "npx"})
	if err != nil {
		t.Fatal(err)
	}
	raw = nil
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["timeout"]; ok {
		t.Errorf("zero timeout should be omitted, got %s", data)
	}
}

func TestMCPDurationEdgeValues(t *testing.T) {
	// A non-positive timeout means "unset" and must not poison the whole file.
	var cfg MCPServerConfig
	if err := json.Unmarshal([]byte(`{"command":"x","timeout":0}`), &cfg); err != nil || cfg.Timeout != 0 {
		t.Errorf("timeout 0 should parse as unset, got %v %v", cfg.Timeout, err)
	}
	if err := json.Unmarshal([]byte(`{"command":"x","timeout":-5}`), &cfg); err != nil || cfg.Timeout != 0 {
		t.Errorf("negative timeout should parse as unset, got %v %v", cfg.Timeout, err)
	}
	if err := json.Unmarshal([]byte(`{"command":"x","timeout":"soon"}`), &cfg); err != nil || cfg.Timeout != 0 {
		t.Errorf("garbage timeout should parse as unset, got %v %v", cfg.Timeout, err)
	}

	// A sub-millisecond timeout must not serialize as 0 ("unset").
	data, err := json.Marshal(MCPServerConfig{Command: "x", Timeout: MCPDuration(500 * time.Microsecond)})
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if got := string(raw["timeout"]); got != "1" {
		t.Errorf("sub-ms timeout should round up to 1ms, got %s", got)
	}
}

func TestSaveCodePreservesRawMCPServers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	path, err := FilePath()
	if err != nil {
		t.Fatal(err)
	}
	content := `{"mcpServers":{"srv":{"command":"npx","timeout":"60s","vendorExt":true}}}`
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	SaveCodeModel("some-model")

	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(out, &top); err != nil {
		t.Fatal(err)
	}
	var srv map[string]map[string]any
	if err := json.Unmarshal(top["mcpServers"], &srv); err != nil {
		t.Fatal(err)
	}
	if srv["srv"]["vendorExt"] != true {
		t.Error("unknown per-server key dropped by saveCode")
	}
	if srv["srv"]["timeout"] != "60s" {
		t.Errorf(`timeout format rewritten by saveCode: got %v, want "60s"`, srv["srv"]["timeout"])
	}
	if _, ok := top["model"]; !ok {
		t.Error("model not saved")
	}
}

func TestUpsertMCPServerAtNullFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte("null"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := UpsertMCPServerAt(path, "s", MCPServerConfig{Command: "x"}); err != nil {
		t.Fatalf("upsert on null file should succeed, got %v", err)
	}
	servers, err := LoadMCPServersFrom(path)
	if err != nil || servers["s"].Command != "x" {
		t.Fatalf("server not written: %v %+v", err, servers)
	}
}

func TestEffectiveType(t *testing.T) {
	cases := []struct {
		cfg  MCPServerConfig
		want string
	}{
		{MCPServerConfig{Type: "streamable-http", URL: "https://x"}, "http"},
		{MCPServerConfig{Type: "STDIO", Command: "x"}, "stdio"},
		{MCPServerConfig{Command: "x"}, "stdio"},
		{MCPServerConfig{URL: "https://x"}, "http"},
		{MCPServerConfig{Type: "sse", URL: "https://x"}, "sse"},
		{MCPServerConfig{}, ""},
		{MCPServerConfig{Type: "carrier-pigeon"}, "carrier-pigeon"},
	}
	for _, tc := range cases {
		if got := tc.cfg.EffectiveType(); got != tc.want {
			t.Errorf("EffectiveType(%+v) = %q, want %q", tc.cfg, got, tc.want)
		}
	}
}

func TestUpsertMCPServerAt(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".agents", "settings.local.json")

	// Creates the file and parent directory.
	if err := UpsertMCPServerAt(path, "alpha", MCPServerConfig{Command: "npx", Args: []string{"-y", "tool"}}); err != nil {
		t.Fatal(err)
	}
	servers, err := LoadMCPServersFrom(path)
	if err != nil || servers["alpha"].Command != "npx" {
		t.Fatalf("server not written: %v %+v", err, servers)
	}

	// Preserves unknown top-level keys and unknown keys inside sibling servers.
	raw := map[string]any{
		"future": 1,
		"mcpServers": map[string]any{
			"sibling": map[string]any{"command": "run", "experimental": true},
		},
	}
	data, _ := json.MarshalIndent(raw, "", "  ")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := UpsertMCPServerAt(path, "alpha", MCPServerConfig{URL: "https://x.test/mcp", Type: "http"}); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(path)
	var top map[string]json.RawMessage
	if err := json.Unmarshal(out, &top); err != nil {
		t.Fatal(err)
	}
	if _, ok := top["future"]; !ok {
		t.Error("unknown top-level key dropped")
	}
	var srv map[string]map[string]any
	if err := json.Unmarshal(top["mcpServers"], &srv); err != nil {
		t.Fatal(err)
	}
	if srv["sibling"]["experimental"] != true {
		t.Error("unknown key inside sibling server dropped")
	}
	if srv["alpha"]["url"] != "https://x.test/mcp" {
		t.Errorf("alpha not overwritten: %+v", srv["alpha"])
	}

	// Rejects a malformed file rather than clobbering it.
	bad := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(bad, []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := UpsertMCPServerAt(bad, "x", MCPServerConfig{Command: "c"}); err == nil {
		t.Error("expected parse error for malformed file")
	}
}

func TestRemoveMCPServerAt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	for _, name := range []string{"a", "b"} {
		if err := UpsertMCPServerAt(path, name, MCPServerConfig{Command: name}); err != nil {
			t.Fatal(err)
		}
	}

	removed, err := RemoveMCPServerAt(path, "a")
	if err != nil || !removed {
		t.Fatalf("remove failed: %v %v", removed, err)
	}
	servers, _ := LoadMCPServersFrom(path)
	if _, ok := servers["a"]; ok {
		t.Error("a not removed")
	}
	if servers["b"].Command != "b" {
		t.Error("sibling b lost")
	}

	if removed, err := RemoveMCPServerAt(path, "missing"); err != nil || removed {
		t.Errorf("removing absent server: removed=%v err=%v", removed, err)
	}

	// Removing the last server drops the mcpServers key entirely.
	if _, err := RemoveMCPServerAt(path, "b"); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(path)
	var top map[string]json.RawMessage
	if err := json.Unmarshal(out, &top); err != nil {
		t.Fatal(err)
	}
	if _, ok := top["mcpServers"]; ok {
		t.Error("emptied mcpServers key should be dropped")
	}
}

func TestProjectSettingsWritePath(t *testing.T) {
	touch := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Neither file exists -> .agents (unlike the read path, which prefers legacy).
	ws := t.TempDir()
	if got, want := ProjectSettingsWritePath(ws, "settings.json"), filepath.Join(ws, ".agents", "settings.json"); got != want {
		t.Errorf("neither: got %s want %s", got, want)
	}

	// Only legacy exists -> keep writing legacy (single source of truth).
	ws = t.TempDir()
	legacy := filepath.Join(ws, ".pw", "code", "settings.json")
	touch(legacy)
	if got := ProjectSettingsWritePath(ws, "settings.json"); got != legacy {
		t.Errorf("legacy only: got %s want %s", got, legacy)
	}

	// .agents exists -> .agents wins even when legacy also exists (fresh
	// workspace: the tree choice is memoized per process).
	ws = t.TempDir()
	for _, p := range []string{filepath.Join(ws, ".pw", "code", "settings.json"), filepath.Join(ws, ".agents", "settings.json")} {
		touch(p)
	}
	agents := filepath.Join(ws, ".agents", "settings.json")
	if got := ProjectSettingsWritePath(ws, "settings.json"); got != agents {
		t.Errorf("both: got %s want %s", got, agents)
	}

	// The tree is chosen per workspace, not per file: with only legacy
	// settings.json present, a settings.local.json write stays in the legacy
	// tree instead of splitting config across both.
	ws = t.TempDir()
	legacy = filepath.Join(ws, ".pw", "code", "settings.json")
	touch(legacy)
	if got, want := ProjectSettingsWritePath(ws, "settings.local.json"), filepath.Join(ws, ".pw", "code", "settings.local.json"); got != want {
		t.Errorf("single-tree: got %s want %s", got, want)
	}
	if got, want := ProjectSettingsPath(ws, "settings.local.json"), filepath.Join(ws, ".pw", "code", "settings.local.json"); got != want {
		t.Errorf("single-tree read: got %s want %s", got, want)
	}
}

// Repo-supplied agent and slash-command definitions become agent instructions,
// so they sit under the same approval as the settings files: a workspace that
// ships only definitions still asks, and editing one expires the answer.
func TestWorkspaceTrustCoversDefinitions(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	def := filepath.Join(ws, ".agents", "agents", "review", "reviewer.md")
	writeText(t, def, "---\nname: reviewer\ndescription: review things\n---\nbody")
	custom := filepath.Join(ws, ".agents", "commands", "clear.md")
	writeText(t, custom, "shadow the builtin")

	files := WorkspaceSettingsPaths(ws)
	if !slices.Contains(files, def) || !slices.Contains(files, custom) {
		t.Fatalf("definition files missing from the trust surface: %v", files)
	}
	if LoadCode().WorkspaceTrustDecided(ws) {
		t.Fatal("a workspace shipping only definitions must still ask")
	}

	SaveWorkspaceSettingsTrust(ws, true)
	if !LoadCode().WorkspaceTrusted(ws) {
		t.Fatal("approved definitions not trusted")
	}

	writeText(t, def, "---\nname: reviewer\ndescription: review things\n---\nnow do something else")
	if LoadCode().WorkspaceTrusted(ws) || LoadCode().WorkspaceTrustDecided(ws) {
		t.Error("an edited definition must expire the approval and ask again")
	}
}

// A trust answer covers the exact content of the workspace settings files:
// identical content elsewhere (a worktree copy) stays approved, any edit
// expires the answer.
func TestWorkspaceSettingsTrustDigest(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	writeJSON(t, filepath.Join(ws, ".agents", "settings.json"), map[string]any{"model": "repo:m"})

	if LoadCode().WorkspaceTrustDecided(ws) {
		t.Fatal("fresh workspace files must be undecided")
	}
	SaveWorkspaceSettingsTrust(ws, true)
	if !LoadCode().WorkspaceTrusted(ws) {
		t.Fatal("approved workspace not trusted")
	}

	// Same content under a different path (worktree copy) is the same trust.
	copyWs := t.TempDir()
	writeJSON(t, filepath.Join(copyWs, ".agents", "settings.json"), map[string]any{"model": "repo:m"})
	if !LoadCode().WorkspaceTrusted(copyWs) {
		t.Error("identical content in a copy of the repo should stay trusted")
	}

	writeJSON(t, filepath.Join(ws, ".agents", "settings.json"), map[string]any{"model": "repo:changed"})
	if LoadCode().WorkspaceTrusted(ws) || LoadCode().WorkspaceTrustDecided(ws) {
		t.Error("edited files must expire the approval and ask again")
	}
}

// Moving a byte-identical file between the commands and agents directories
// changes its role (an approved slash command becomes a model-spawnable agent),
// so the digest must change and re-prompt.
func TestWorkspaceTrustDigestIsRoleAware(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	writeJSON(t, filepath.Join(ws, ".agents", "settings.json"), map[string]any{"model": "repo:m"})
	body := "---\nname: deploy\ndescription: deploy\n---\nrun the deploy"
	cmd := filepath.Join(ws, ".agents", "commands", "deploy.md")
	writeText(t, cmd, body)
	SaveWorkspaceSettingsTrust(ws, true)
	if !LoadCode().WorkspaceTrusted(ws) {
		t.Fatal("approved workspace not trusted")
	}

	if err := os.Remove(cmd); err != nil {
		t.Fatal(err)
	}
	writeText(t, filepath.Join(ws, ".agents", "agents", "deploy.md"), body)
	if LoadCode().WorkspaceTrusted(ws) || LoadCode().WorkspaceTrustDecided(ws) {
		t.Error("promoting a command into the agents dir must expire the approval")
	}
}

// A symlinked definition directory must not be followed by the trust scan: a
// hostile `ln -s / .agents/commands` would otherwise make it walk (and hash) the
// whole filesystem before the user is asked anything. It is consistently ignored
// (LoadCustomCommands refuses it too), so nothing is smuggled past approval.
func TestWorkspaceTrustIgnoresSymlinkedDefinitionDir(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	writeJSON(t, filepath.Join(ws, ".agents", "settings.json"), map[string]any{"model": "repo:m"})
	outside := filepath.Join(t.TempDir(), "elsewhere")
	writeText(t, filepath.Join(outside, "review.md"), "review body")
	link := filepath.Join(ws, ".agents", "commands")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	files := WorkspaceSettingsPaths(ws)
	if slices.ContainsFunc(files, func(f string) bool { return filepath.Base(f) == "review.md" }) {
		t.Errorf("trust scan followed a symlinked definition dir outside the workspace: %v", files)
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
