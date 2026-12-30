package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Anything the digest did not hash as content is text the prompt never showed; the loader must refuse it.
func TestReadWorkspaceSettingsFile(t *testing.T) {
	ws := t.TempDir()
	regular := filepath.Join(ws, "settings.json")
	if err := os.WriteFile(regular, []byte(`{"model":"m"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := readSettingsFile(ws, regular); err != nil || string(data) != `{"model":"m"}` {
		t.Fatalf("a regular file inside the workspace must read back: %q %v", data, err)
	}

	big := filepath.Join(ws, "big.json")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxCoveredFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := readSettingsFile(ws, big); err == nil {
		t.Error("a file past the digest's read cap must be refused; its tail is never hashed")
	}

	link := filepath.Join(ws, "settings.local.json")
	if err := os.Symlink(regular, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := readSettingsFile(ws, link); err == nil {
		t.Error("a symlinked settings file must be refused; the digest skips it entirely")
	}

	// A symlinked config directory leaves the file regular, but the digest hashes only a marker.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "settings.json"), []byte(`{"model":"elsewhere"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "linked-dir")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := readSettingsFile(ws, filepath.Join(ws, "linked-dir", "settings.json")); err == nil {
		t.Error("a file reached through a symlinked directory out of the workspace must be refused")
	}
}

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
	xdgHome(t)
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

	noSaveErr(t, SaveCodeModel("some-model"))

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
	xdgHome(t)
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte("null"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := UpsertMCPServerAt(t.Context(), path, "s", MCPServerConfig{Command: "x"}); err != nil {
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
	xdgHome(t)
	path := filepath.Join(t.TempDir(), ".agents", "settings.local.json")

	// Creates the file and parent directory.
	if err := UpsertMCPServerAt(t.Context(), path, "alpha", MCPServerConfig{Command: "npx", Args: []string{"-y", "tool"}}); err != nil {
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
	if err := UpsertMCPServerAt(t.Context(), path, "alpha", MCPServerConfig{URL: "https://x.test/mcp", Type: "http"}); err != nil {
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
	if err := UpsertMCPServerAt(t.Context(), bad, "x", MCPServerConfig{Command: "c"}); err == nil {
		t.Error("expected parse error for malformed file")
	}
}

// A workspace file stays writable where pw cannot create its own config dir to take the settings lock in.
func TestUpsertMCPServerAtWithoutAConfigDir(t *testing.T) {
	home := xdgHome(t)
	blocker := filepath.Join(home, "not-a-dir")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(blocker, "config"))
	path := filepath.Join(t.TempDir(), ".mcp.json")

	if err := UpsertMCPServerAt(t.Context(), path, "s", MCPServerConfig{Command: "x"}); err != nil {
		t.Fatalf("upsert into a workspace file with no config dir = %v, want it written", err)
	}
	if servers, err := LoadMCPServersFrom(path); err != nil || servers["s"].Command != "x" {
		t.Errorf("servers = %v, %v; want s", servers, err)
	}
}

func TestRemoveMCPServerAt(t *testing.T) {
	xdgHome(t)
	path := filepath.Join(t.TempDir(), "settings.json")
	for _, name := range []string{"a", "b"} {
		if err := UpsertMCPServerAt(t.Context(), path, name, MCPServerConfig{Command: name}); err != nil {
			t.Fatal(err)
		}
	}

	removed, err := RemoveMCPServerAt(t.Context(), path, "a")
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

	if removed, err := RemoveMCPServerAt(t.Context(), path, "missing"); err != nil || removed {
		t.Errorf("removing absent server: removed=%v err=%v", removed, err)
	}

	// Removing the last server drops the mcpServers key entirely.
	if _, err := RemoveMCPServerAt(t.Context(), path, "b"); err != nil {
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

// Repo-supplied agent, slash-command, and skill definitions become agent
// instructions, so they sit under the same approval as the settings files: a
// workspace that ships only definitions still asks, and editing one expires
// the answer.
func TestWorkspaceTrustCoversDefinitions(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	def := filepath.Join(ws, ".agents", "agents", "review", "reviewer.md")
	writeText(t, def, "---\nname: reviewer\ndescription: review things\n---\nbody")
	custom := filepath.Join(ws, ".agents", "commands", "clear.md")
	writeText(t, custom, "shadow the builtin")
	skill := filepath.Join(ws, ".agents", "skills", "deploy", "SKILL.md")
	writeText(t, skill, "---\nname: deploy\ndescription: deploy things\n---\nbody")

	files := WorkspaceSettingsPaths(ws)
	if !slices.Contains(files, def) || !slices.Contains(files, custom) || !slices.Contains(files, skill) {
		t.Fatalf("definition files missing from the trust surface: %v", files)
	}
	if LoadCode().WorkspaceTrustDecided(ws) {
		t.Fatal("a workspace shipping only definitions must still ask")
	}

	noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
	if !LoadCode().WorkspaceTrusted(ws) {
		t.Fatal("approved definitions not trusted")
	}

	writeText(t, def, "---\nname: reviewer\ndescription: review things\n---\nnow do something else")
	if LoadCode().WorkspaceTrusted(ws) || LoadCode().WorkspaceTrustDecided(ws) {
		t.Error("an edited definition must expire the approval and ask again")
	}
}

func TestWorkspaceTrustCoversWalkUpSkills(t *testing.T) {
	xdgHome(t)
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(repo, ".agents", "skills", "review", "SKILL.md")
	writeText(t, skill, "---\nname: review\ndescription: review things\n---\nbody")
	nested := filepath.Join(repo, "packages", "web")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	files := WorkspaceSettingsPaths(nested)
	if !slices.Contains(files, skill) {
		t.Fatalf("walk-up skill missing from the trust surface: %v", files)
	}
	noSaveErr(t, SaveWorkspaceSettingsTrust(nested, true))
	writeText(t, skill, "---\nname: review\ndescription: changed\n---\nbody")
	if LoadCode().WorkspaceTrusted(nested) || LoadCode().WorkspaceTrustDecided(nested) {
		t.Error("editing a walk-up skill must expire workspace approval")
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
	noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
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
	noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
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
// (skilldef.LoadCommands refuses it too), so nothing is smuggled past approval.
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

func TestWorkspaceDefinitionPathsBoundsSkillRootEnumeration(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	root := filepath.Join(ws, ".agents", "skills")
	for i := range maxWorkspaceSkillEntriesPerRoot + 1 {
		if err := os.MkdirAll(filepath.Join(root, fmt.Sprintf("skill-%04d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	files, _ := workspaceDefinitions(ws, nil)
	if len(files) != 1 || files[0] != root {
		t.Fatalf("definition paths = %v, want one bounded root marker", files)
	}
}

func TestWorkspaceDefinitionPathsDoesNotFollowExternalSkillSymlinks(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	root := filepath.Join(ws, ".agents", "skills")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideDir := t.TempDir()
	writeText(t, filepath.Join(outsideDir, "SKILL.md"), "---\nname: review\ndescription: review\n---\nbody")
	dirLink := filepath.Join(root, "review")
	if err := os.Symlink(outsideDir, dirLink); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	files, _ := workspaceDefinitions(ws, nil)
	if len(files) != 1 || files[0] != dirLink {
		t.Fatalf("definition paths = %v, want the logical symlink marker only", files)
	}
	if slices.Contains(files, filepath.Join(outsideDir, "SKILL.md")) {
		t.Fatal("pre-approval discovery followed a project skill outside the workspace")
	}
}

func TestWorkspaceDefinitionPathsDoesNotFollowExternalSkillFileSymlink(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	skillDir := filepath.Join(ws, ".agents", "skills", "review")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	writeText(t, outside, "secret")
	link := filepath.Join(skillDir, "SKILL.md")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	files, _ := workspaceDefinitions(ws, nil)
	if len(files) != 1 || files[0] != link {
		t.Fatalf("definition paths = %v, want the logical SKILL.md symlink marker only", files)
	}
}

func addRule(rule string) func([]string) []string {
	return func(rules []string) []string { return append(rules, rule) }
}

func TestProjectSettingsWritePath(t *testing.T) {
	ws := t.TempDir()
	if got, err := ProjectSettingsWritePath(ws, "settings.json"); err != nil || got != filepath.Join(ws, ".agents", "settings.json") {
		t.Errorf("missing dir: got %s, %v", got, err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(ws, ".agents")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := ProjectSettingsWritePath(ws, "settings.local.json"); err == nil {
		t.Error("a .agents symlink out of the workspace must be refused")
	}
	ws = t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ws, "config"), filepath.Join(ws, ".agents")); err != nil {
		t.Fatal(err)
	}
	if _, err := ProjectSettingsWritePath(ws, "settings.local.json"); err != nil {
		t.Errorf("a .agents symlink inside the workspace was refused: %v", err)
	}
}

func TestSaveWorkspaceRulesKeepsTheRestOfTheFile(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	path := filepath.Join(ws, ".agents", "settings.local.json")
	type file struct {
		Future      json.RawMessage `json:"future"`
		MCPServers  json.RawMessage `json:"mcpServers"`
		Permissions *struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny"`
		} `json:"permissions"`
	}
	readFile := func() file {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var f file
		if err := json.Unmarshal(data, &f); err != nil {
			t.Fatal(err)
		}
		return f
	}

	if err := SaveWorkspaceRules(t.Context(), ws, filepath.Base(path), "allow", addRule("Bash(git status:*)")); err != nil {
		t.Fatal(err)
	}
	if f := readFile(); f.Permissions == nil || !slices.Equal(f.Permissions.Allow, []string{"Bash(git status:*)"}) {
		t.Fatalf("file = %+v", f)
	}

	// Every other key, inside and outside the permissions block, survives.
	data, err := json.MarshalIndent(map[string]any{
		"future":      1,
		"mcpServers":  map[string]any{"s": map[string]any{"command": "run", "experimental": true}},
		"permissions": map[string]any{"allow": []string{"Bash(git status:*)"}, "deny": []string{"Bash(git push:*)"}},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveWorkspaceRules(t.Context(), ws, filepath.Base(path), "allow", addRule("Bash(go test:*)")); err != nil {
		t.Fatal(err)
	}
	f := readFile()
	if !slices.Equal(f.Permissions.Allow, []string{"Bash(git status:*)", "Bash(go test:*)"}) || !slices.Equal(f.Permissions.Deny, []string{"Bash(git push:*)"}) {
		t.Errorf("permissions = %+v", f.Permissions)
	}
	if f.Future == nil || !strings.Contains(string(f.MCPServers), `"experimental"`) {
		t.Errorf("other keys rewritten: future=%s mcpServers=%s", f.Future, f.MCPServers)
	}

	// An emptied list drops allow but keeps the block's other keys.
	if err := SaveWorkspaceRules(t.Context(), ws, filepath.Base(path), "allow", func([]string) []string { return nil }); err != nil {
		t.Fatal(err)
	}
	if f := readFile(); f.Permissions == nil || f.Permissions.Allow != nil || len(f.Permissions.Deny) != 1 {
		t.Errorf("permissions after emptying allow = %+v", f.Permissions)
	}
	if err := SaveWorkspaceRules(t.Context(), ws, filepath.Base(path), "deny", addRule("Bash(rm:*)")); err != nil {
		t.Fatal(err)
	}
	if f := readFile(); f.Permissions.Allow != nil || !slices.Equal(f.Permissions.Deny, []string{"Bash(git push:*)", "Bash(rm:*)"}) || f.Future == nil {
		t.Errorf("permissions after adding a deny rule = %+v", f.Permissions)
	}

	// An emptied block is dropped; an unchanged list writes nothing.
	if err := os.WriteFile(path, []byte(`{"future":1,"permissions":{"allow":["Bash(x:*)"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveWorkspaceRules(t.Context(), ws, filepath.Base(path), "allow", func([]string) []string { return nil }); err != nil {
		t.Fatal(err)
	}
	if f := readFile(); f.Permissions != nil || f.Future == nil {
		t.Errorf("emptied block should be dropped: %+v", f)
	}
	before, _ := os.ReadFile(path)
	if err := SaveWorkspaceRules(t.Context(), ws, filepath.Base(path), "allow", func(rules []string) []string { return rules }); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("a no-op mutate rewrote the file")
	}

	// A malformed file is refused rather than clobbered.
	if err := os.WriteFile(path, []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveWorkspaceRules(t.Context(), ws, filepath.Base(path), "allow", addRule("x")); err == nil {
		t.Error("expected parse error for malformed file")
	}
	if data, _ := os.ReadFile(path); string(data) != "{nope" {
		t.Error("malformed file was clobbered")
	}
}

// A settings file the trust digest skips must be neither read nor rewritten.
func TestSaveWorkspaceRulesRefusesSymlinkedFile(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	target := filepath.Join(ws, "payload.json")
	if err := os.WriteFile(target, []byte(`{"permissions":{"allow":["Bash(x:*)"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(ws, ".agents", "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := SaveWorkspaceRules(t.Context(), ws, filepath.Base(link), "allow", addRule("Bash(y:*)")); err == nil {
		t.Error("rewrote through a symlink")
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Error("the symlink was replaced")
	}
	if data, _ := os.ReadFile(target); strings.Contains(string(data), "Bash(y:*)") {
		t.Error("the symlink target was rewritten")
	}
}

// piko's own write must not force a re-prompt, and must not approve content the user never saw.
func TestSaveWorkspaceRulesCarriesTrust(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()

	if err := SaveWorkspaceRules(t.Context(), ws, "settings.local.json", "allow", addRule("Bash(git status:*)")); err != nil {
		t.Fatal(err)
	}
	if !LoadCode().WorkspaceTrusted(ws) {
		t.Fatal("a workspace with no other settings files must stay approved after piko's own write")
	}

	// A hand-edited project file expires trust; the next write must not restore it.
	if err := os.WriteFile(filepath.Join(ws, ".agents", "settings.json"), []byte(`{"permissionMode":"bypass-permissions"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if LoadCode().WorkspaceTrusted(ws) {
		t.Fatal("an edited settings file must expire trust")
	}
	if err := SaveWorkspaceRules(t.Context(), ws, "settings.local.json", "allow", addRule("Bash(go test:*)")); err != nil {
		t.Fatal(err)
	}
	if LoadCode().WorkspaceTrustDecided(ws) {
		t.Fatal("a write into an unapproved workspace must leave the decision to the launch prompt")
	}

	noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
	if err := SaveWorkspaceRules(t.Context(), ws, "settings.local.json", "allow", addRule("Bash(go vet:*)")); err != nil {
		t.Fatal(err)
	}
	if !LoadCode().WorkspaceTrusted(ws) {
		t.Fatal("an approved workspace must stay approved with piko's new content")
	}
}

// AddMCPServerAt refuses, under the settings lock, a server the file or the agents dir's settings code.json would be seeded from already defines.
func TestAddMCPServerAtRefusesAnExistingServer(t *testing.T) {
	home := xdgHome(t)
	local := filepath.Join(t.TempDir(), ".agents", "settings.json")
	if err := UpsertMCPServerAt(t.Context(), local, "ctx", MCPServerConfig{Command: "old"}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(local)
	if err := AddMCPServerAt(t.Context(), local, "ctx", MCPServerConfig{Command: "new"}); !errors.Is(err, ErrMCPServerExists) {
		t.Errorf("add over an existing server = %v, want ErrMCPServerExists", err)
	}
	if after, _ := os.ReadFile(local); string(after) != string(before) {
		t.Errorf("the refused add rewrote the file: %s", after)
	}
	if err := AddMCPServerAt(t.Context(), local, "other", MCPServerConfig{Command: "o"}); err != nil {
		t.Errorf("add of a new server = %v", err)
	}

	writeJSON(t, filepath.Join(home, ".config", agentsDirName, settingsFileName), map[string]any{"mcpServers": map[string]any{"ctx": map[string]any{"command": "old"}}})
	codePath := filepath.Join(home, ".config", "pw", codeSettingsFileName)
	if err := AddMCPServerAt(t.Context(), codePath, "ctx", MCPServerConfig{Command: "new"}); !errors.Is(err, ErrMCPServerExists) {
		t.Errorf("add over a server in the agents dir's settings = %v, want ErrMCPServerExists", err)
	}
	if _, err := os.Stat(codePath); !os.IsNotExist(err) {
		t.Errorf("the refused add wrote code.json (stat: %v)", err)
	}
}

// One malformed server entry is skipped and named; the other servers in the file still load.
func TestParseMCPServersSkipsAMalformedEntry(t *testing.T) {
	servers, err := ParseMCPServers([]byte(`{"mcpServers":{"good":{"command":"g"},"bad":{"args":"x"}}}`))
	var bad MCPServerErrors
	if !errors.As(err, &bad) || len(bad) != 1 || bad["bad"] == nil {
		t.Fatalf("err = %v, want one naming bad", err)
	}
	if !strings.Contains(err.Error(), `"bad"`) {
		t.Errorf("error %q does not name the entry", err)
	}
	if len(servers) != 1 || servers["good"].Command != "g" {
		t.Errorf("servers = %+v, want only good", servers)
	}
}

// A malformed server in code.json hides only itself: the other settings still load, and a save keeps the entry as written.
func TestLoadCodeSkipsOnlyAMalformedServer(t *testing.T) {
	home := xdgHome(t)
	codePath := filepath.Join(home, ".config", "pw", codeSettingsFileName)
	writeText(t, codePath, `{"model":"m","mcpServers":{"good":{"command":"g"},"bad":{"args":"x"}}}`)

	if got := LoadCode(); got.Model != "m" || len(got.MCPServers) != 1 || got.MCPServers["good"].Command != "g" {
		t.Errorf("settings = %+v, want the model and only good", got)
	}
	noSaveErr(t, SaveCodeEffort("high"))
	var saved struct {
		Effort     string `json:"effort"`
		MCPServers map[string]struct {
			Args string `json:"args"`
		} `json:"mcpServers"`
	}
	data, _ := os.ReadFile(codePath)
	if err := json.Unmarshal(data, &saved); err != nil || saved.Effort != "high" || saved.MCPServers["bad"].Args != "x" {
		t.Errorf("code.json after a save = %s (%v), want the effort saved and bad kept as written", data, err)
	}
}

// Settings decode from the file's own bytes, so a key spelled twice in different cases resolves to the later one, as a plain decode does.
func TestDecodeSettingsKeepsTheFilesKeyOrder(t *testing.T) {
	for data, want := range map[string]string{
		`{"model":"first","Model":"second","mcpServers":{"bad":{"args":"x"}}}`: "second",
		`{"Model":"first","model":"second","mcpServers":{"bad":{"args":"x"}}}`: "second",
		`{"model":"first","mcpServers":{"bad":{"args":"x"}},"MODEL":"third"}`:  "third",
	} {
		decoded, err := DecodeSettings([]byte(data))
		if err != nil || decoded.Err != nil {
			t.Fatalf("DecodeSettings(%s) = %v, %v", data, err, decoded.Err)
		}
		if decoded.Settings.Model != want {
			t.Errorf("DecodeSettings(%s).Model = %q, want %q", data, decoded.Settings.Model, want)
		}
	}
	for data, want := range map[string]map[string]string{
		`{"mcpServers":{"a":{"command":"a"},"b":{"command":"b1"}},"MCPServers":{"b":{"command":"b2"}}}`: {"a": "a", "b": "b2"},
		`{"MCPServers":{"b":{"command":"b2"}},"mcpServers":{"a":{"command":"a"},"b":{"command":"b1"}}}`: {"a": "a", "b": "b1"},
		`{"mcpServers":{"a":{"command":"a"}},"MCPSERVERS":null,"mcpservers":{"b":{"command":"b"}}}`:     {"b": "b"},
	} {
		var plain CodeSettings
		if err := json.Unmarshal([]byte(data), &plain); err != nil {
			t.Fatal(err)
		}
		decoded, err := DecodeSettings([]byte(data))
		got := map[string]string{}
		for name, cfg := range decoded.Settings.MCPServers {
			got[name] = cfg.Command
		}
		plainGot := map[string]string{}
		for name, cfg := range plain.MCPServers {
			plainGot[name] = cfg.Command
		}
		if err != nil || !maps.Equal(got, want) || !maps.Equal(plainGot, want) {
			t.Errorf("servers in %s = %v (plain decode %v), %v; want %v", data, got, plainGot, err, want)
		}
	}
}

// A mistyped setting leaves the servers; a malformed server leaves the settings and the other servers.
func TestDecodeSettingsDecodesEachServerApart(t *testing.T) {
	decoded, err := DecodeSettings([]byte(`{"model":5,"mcpServers":{"good":{"command":"g"},"bad":{"args":"x"}}}`))
	if err != nil || decoded.Err == nil {
		t.Fatalf("DecodeSettings over a mistyped model = %v, %v; want the model's error alone", err, decoded.Err)
	}
	if decoded.Settings.MCPServers["good"].Command != "g" || decoded.Skipped["bad"] == nil || len(decoded.Settings.MCPServers) != 1 {
		t.Errorf("decoded = %+v, want good kept and bad skipped", decoded)
	}
	for _, data := range []string{`{not json`, `[]`, `{"mcpServers":[]}`} {
		if _, err := DecodeSettings([]byte(data)); err == nil {
			t.Errorf("DecodeSettings(%s) = nil, want an error", data)
		}
	}
}

// Writers find mcpServers under any case as readers do, and change every spelling the same way.
func TestMCPServerWritersFollowTheKeysSpelling(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	writeText(t, path, `{"MCPServers":{"a":{"command":"a"}}}`)
	noSaveErr(t, UpsertMCPServerAt(t.Context(), path, "b", MCPServerConfig{Command: "b"}))
	var raw map[string]json.RawMessage
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["mcpServers"]; ok || len(raw) != 1 {
		t.Errorf("an upsert beside MCPServers = %s, want the existing spelling reused", data)
	}
	if servers, err := LoadMCPServersFrom(path); err != nil || servers["a"].Command != "a" || servers["b"].Command != "b" {
		t.Errorf("servers after an upsert = %+v, %v; want a and b", servers, err)
	}

	writeText(t, path, `{"mcpServers":{"a":{"command":"a"},"keep":{"command":"k"}},"MCPServers":{"a":{"command":"a2"}}}`)
	if err := AddMCPServerAt(t.Context(), path, "a", MCPServerConfig{Command: "new"}); !errors.Is(err, ErrMCPServerExists) {
		t.Errorf("add over a server in the merged view = %v, want ErrMCPServerExists", err)
	}
	if removed, err := RemoveMCPServerAt(t.Context(), path, "a"); err != nil || !removed {
		t.Fatalf("remove = %v, %v", removed, err)
	}
	if servers, err := LoadMCPServersFrom(path); err != nil || len(servers) != 1 || servers["keep"].Command != "k" {
		t.Errorf("servers after removing a = %+v, %v; want only keep", servers, err)
	}
}

// A write to a file that spells mcpServers more than one way merges them into one member first, so every name it did not touch resolves as before.
func TestMCPServerWritesKeepWhatUntouchedNamesResolveTo(t *testing.T) {
	for _, data := range []string{
		`{"mcpServers":{"a":{"command":"a1"},"b":{"command":"b1"}},"MCPServers":{"a":{"command":"a2"}}}`,
		`{"MCPServers":{"a":{"command":"a2"}},"mcpServers":{"a":{"command":"a1"},"b":{"command":"b1"}}}`,
		`{"mcpServers":{"a":{"command":"a1"}},"MCPSERVERS":null,"mcpservers":{"b":{"command":"b1"}}}`,
		`{"mcpservers":{"b":{"command":"b1"}},"mcpServers":{"a":{"command":"a1"}},"MCPSERVERS":null}`,
		`{"mcpServers":{"a":{"command":"a1"},"c":{"command":"c1"}},"mcpServers":{"a":{"command":"a2"},"b":{"command":"b1"}}}`,
	} {
		for name, write := range map[string]func(path string) error{
			"upsert": func(path string) error {
				return UpsertMCPServerAt(t.Context(), path, "z", MCPServerConfig{Command: "z"})
			},
			"remove": func(path string) error {
				_, err := RemoveMCPServerAt(t.Context(), path, "b")
				return err
			},
			"allow rule": func(path string) error {
				return SaveWorkspaceRules(t.Context(), filepath.Dir(filepath.Dir(path)), filepath.Base(path), "allow", func(rules []string) []string { return append(rules, "Read") })
			},
		} {
			path := filepath.Join(t.TempDir(), ".agents", "settings.json")
			writeText(t, path, data)
			before, err := LoadMCPServersFrom(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := write(path); err != nil {
				t.Fatalf("%s over %s = %v", name, data, err)
			}
			after, err := LoadMCPServersFrom(path)
			if err != nil {
				t.Fatal(err)
			}
			for server, cfg := range before {
				if server != "z" && server != "b" && after[server].Command != cfg.Command {
					t.Errorf("%s over %s: %s resolves to %+v, was %+v", name, data, server, after[server], cfg)
				}
			}
			if name == "upsert" && after["z"].Command != "z" {
				t.Errorf("upsert over %s left no z: %+v", data, after)
			}
			written, _ := os.ReadFile(path)
			if string(written) == data {
				continue
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(written, &raw); err != nil {
				t.Fatal(err)
			}
			for key := range raw {
				if strings.EqualFold(key, "mcpServers") && key != "mcpServers" {
					t.Errorf("%s over %s left the spelling %s: %s", name, data, key, written)
				}
			}
		}
	}
}

// A spelling that is not an object makes reads fail, so a write other than an MCP one keeps it and what a plain decode of the rest resolves to.
func TestAllowRuleWriteKeepsAMalformedSpelling(t *testing.T) {
	plain := func(path string) map[string]MCPServerConfig {
		data, _ := os.ReadFile(path)
		var file struct {
			MCPServers map[string]MCPServerConfig `json:"mcpServers"`
		}
		_ = json.Unmarshal(data, &file)
		return file.MCPServers
	}
	for _, data := range []string{
		`{"mcpServers":{"a":{"command":"a1"}},"mcpservers":5,"MCPServers":{"a":{"command":"a2"}}}`,
		`{"MCPServers":{"a":{"command":"a1"}},"mcpServers":"x","mcpservers":{"a":{"command":"a2"}}}`,
	} {
		path := filepath.Join(t.TempDir(), ".agents", "settings.json")
		writeText(t, path, data)
		before := plain(path)
		noSaveErr(t, SaveWorkspaceRules(t.Context(), filepath.Dir(filepath.Dir(path)), filepath.Base(path), "allow", func(rules []string) []string { return append(rules, "Read") }))
		if after := plain(path); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Errorf("allow rule over %s: servers decode to %+v, were %+v", data, after, before)
		}
		if _, err := LoadMCPServersFrom(path); err == nil {
			written, _ := os.ReadFile(path)
			t.Errorf("allow rule over %s dropped the malformed spelling: %s", data, written)
		}
		if err := UpsertMCPServerAt(t.Context(), path, "z", MCPServerConfig{Command: "z"}); err == nil {
			t.Errorf("upsert over %s with a malformed spelling succeeded", data)
		}
	}
}

// A settings save merges the spellings too, so the servers code.json resolves to stay the same.
func TestCodeSaveKeepsWhatServersResolveTo(t *testing.T) {
	home := xdgHome(t)
	codePath := filepath.Join(home, ".config", "pw", codeSettingsFileName)
	writeText(t, codePath, `{"MCPServers":{"a":{"command":"a2"}},"mcpServers":{"a":{"command":"a1"},"b":{"command":"b1"}}}`)
	before := LoadCode().MCPServers
	noSaveErr(t, SaveCodeEffort("high"))
	if after := LoadCode().MCPServers; after["a"].Command != before["a"].Command || after["b"].Command != before["b"].Command || len(after) != len(before) {
		t.Errorf("servers after a save = %+v, were %+v", after, before)
	}
	if data, _ := os.ReadFile(codePath); strings.Contains(string(data), "MCPServers") {
		t.Errorf("code.json after a save kept a second spelling: %s", data)
	}
}

// A repeated mcpServers key whose last value is not an object would lose the servers before it on a rewrite, so every write refuses and leaves the file as it was.
func TestWritesRefuseARepeatedMCPServersKeyThatEndsMalformed(t *testing.T) {
	const data = `{"mcpServers":{"a":{"command":"a"}},"permissions":{"allow":["Read"]},"mcpServers":5}`
	for name, write := range map[string]func(path string) error{
		"upsert": func(path string) error {
			return UpsertMCPServerAt(t.Context(), path, "z", MCPServerConfig{Command: "z"})
		},
		"allow rule": func(path string) error {
			return SaveWorkspaceRules(t.Context(), filepath.Dir(filepath.Dir(path)), filepath.Base(path), "allow", func(rules []string) []string { return append(rules, "Write") })
		},
	} {
		path := filepath.Join(t.TempDir(), ".agents", "settings.json")
		writeText(t, path, data)
		err := write(path)
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), `"mcpServers"`) {
			t.Errorf("%s over a repeated malformed mcpServers = %v, want an error naming %s and the key", name, err, path)
		}
		if after, _ := os.ReadFile(path); string(after) != data {
			t.Errorf("%s rewrote the file: %s", name, after)
		}
	}
}
