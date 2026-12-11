//go:build !windows

package settings

import (
	"os"
	"path/filepath"
	"testing"
)

func credentialServer() MCPServerConfig {
	return MCPServerConfig{
		URL:     "https://mcp.example.com/sse",
		Headers: map[string]string{"Authorization": "Bearer sk-live-secret"},
		Env:     map[string]string{"API_KEY": "sk-live-secret"},
	}
}

func assertPerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s mode = %#o, want %#o", path, got, want)
	}
}

func chmodExact(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// The local scope is the default for `pw piko mcp add`, and its file can hold a
// literal API key, so neither it nor a directory created for it may be readable
// by other accounts on the host.
func TestUpsertMCPServerCreatesPrivateLocalSettings(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	path := ProjectSettingsPath(ws, "settings.local.json")

	if err := UpsertMCPServerAt(t.Context(), path, "vendor", credentialServer()); err != nil {
		t.Fatal(err)
	}

	assertPerm(t, path, 0o600)
	// The directory is shared with the source-controlled .agents tree, so it
	// is created world-readable; the file mode carries the protection.
	assertPerm(t, filepath.Dir(path), 0o755)
}

func TestUpsertMCPServerRewriteKeepsPrivateLocalSettings(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	path := ProjectSettingsPath(ws, "settings.local.json")

	if err := UpsertMCPServerAt(t.Context(), path, "vendor", credentialServer()); err != nil {
		t.Fatal(err)
	}
	if err := UpsertMCPServerAt(t.Context(), path, "other", credentialServer()); err != nil {
		t.Fatal(err)
	}

	assertPerm(t, path, 0o600)
}

// A file written by an older pw keeps its mode through a write, so the mode has
// to be repaired on the next one.
func TestUpsertMCPServerTightensWorldReadableLocalSettings(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	dir := filepath.Join(ws, ".agents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	chmodExact(t, dir, 0o755)
	path := filepath.Join(dir, "settings.local.json")
	if err := os.WriteFile(path, []byte(`{"model":"m"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	chmodExact(t, path, 0o644)

	if err := UpsertMCPServerAt(t.Context(), ProjectSettingsPath(ws, "settings.local.json"), "vendor", credentialServer()); err != nil {
		t.Fatal(err)
	}

	assertPerm(t, path, 0o600)
	// The directory is shared with the source-controlled .agents tree (settings.json,
	// agent and skill definitions), so an existing one is left as the repo made it.
	assertPerm(t, dir, 0o755)

	servers, err := LoadMCPServersFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := servers["vendor"]; !ok {
		t.Errorf("server not written: %+v", servers)
	}
}

// The project and agents scopes are meant to be committed and read by everyone
// working in the repo, so their modes must not be touched.
func TestUpsertMCPServerLeavesSharedScopesAlone(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	agents := ProjectSettingsPath(ws, settingsFileName)
	if err := os.MkdirAll(filepath.Dir(agents), 0o755); err != nil {
		t.Fatal(err)
	}
	chmodExact(t, filepath.Dir(agents), 0o755)
	project := filepath.Join(ws, ".mcp.json")
	for _, path := range []string{agents, project} {
		if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		chmodExact(t, path, 0o644)
	}

	for _, path := range []string{agents, project} {
		if err := UpsertMCPServerAt(t.Context(), path, "vendor", MCPServerConfig{Command: "npx"}); err != nil {
			t.Fatal(err)
		}
		assertPerm(t, path, 0o644)
	}
	assertPerm(t, filepath.Dir(agents), 0o755)
}

func TestUpsertMCPServerTightensWorldReadableUserSettings(t *testing.T) {
	home := xdgHome(t)
	path := filepath.Join(home, ".config", "pw", codeSettingsFileName)
	writeJSON(t, path, map[string]any{"model": "m"})
	chmodExact(t, path, 0o644)

	if err := UpsertMCPServerAt(t.Context(), path, "vendor", credentialServer()); err != nil {
		t.Fatal(err)
	}

	assertPerm(t, path, 0o600)
}

func TestSaveCodeCreatesPrivateSettingsFile(t *testing.T) {
	home := xdgHome(t)

	noSaveErr(t, SaveCodeModel("claude-opus-5"))

	path := filepath.Join(home, ".config", "pw", codeSettingsFileName)
	assertPerm(t, path, 0o600)
	assertPerm(t, filepath.Dir(path), 0o700)
}

func TestSaveCodeTightensWorldReadableSettingsFile(t *testing.T) {
	home := xdgHome(t)
	path := filepath.Join(home, ".config", "pw", codeSettingsFileName)
	writeJSON(t, path, map[string]any{"model": "m"})
	chmodExact(t, path, 0o644)

	noSaveErr(t, SaveCodeAllocation("alloc-1"))

	assertPerm(t, path, 0o600)
	if got := LoadCode(); got.Allocation != "alloc-1" || got.Model != "m" {
		t.Fatalf("settings lost while tightening the mode: %+v", got)
	}
}

// A mode the user narrowed further is not widened back to 0600.
func TestSaveCodeKeepsAStricterMode(t *testing.T) {
	home := xdgHome(t)
	path := filepath.Join(home, ".config", "pw", codeSettingsFileName)
	writeJSON(t, path, map[string]any{"model": "m"})
	chmodExact(t, path, 0o400)

	noSaveErr(t, SaveCodeAllocation("alloc-1"))

	assertPerm(t, path, 0o400)
}

// Folding the shared pw settings file's `code` key writes code.json and its marker owner-only.
func TestMigrateLegacyCodeKeyWritesPrivateFiles(t *testing.T) {
	home := xdgHome(t)
	shared := filepath.Join(home, ".config", "pw", settingsFileName)
	writeJSON(t, shared, map[string]any{
		"code":  map[string]any{"model": "claude-opus-4-8"},
		"other": map[string]any{"keep": true},
	})
	chmodExact(t, shared, 0o644)

	noSaveErr(t, SaveCodeEffort("high"))
	if got := LoadCode(); got.Model != "claude-opus-4-8" {
		t.Fatalf("legacy code settings not migrated: %+v", got)
	}

	assertPerm(t, filepath.Join(home, ".config", "pw", codeSettingsFileName), 0o600)
	assertPerm(t, filepath.Join(home, ".config", "pw", foldedMarkerFileName), 0o600)
	// Older pw versions sharing the home still use it, so the fold leaves it as it was.
	assertPerm(t, shared, 0o644)
}

func TestMigrateFromAgentsDirWritesPrivateFile(t *testing.T) {
	home := xdgHome(t)
	writeJSON(t, filepath.Join(home, ".config", agentsDirName, settingsFileName),
		map[string]any{"allocation": "team-alloc"})

	noSaveErr(t, SaveCodeEffort("high"))
	if got := LoadCode(); got.Allocation != "team-alloc" {
		t.Fatalf("settings not migrated: %+v", got)
	}

	assertPerm(t, filepath.Join(home, ".config", "pw", codeSettingsFileName), 0o600)
}

// A shared settings file is replaced by rename, so a symlink committed at its
// path is swapped out instead of followed and the link target stays untouched.
func TestUpsertMCPServerDoesNotFollowSymlinkedSharedSettings(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	target := filepath.Join(ws, "victim")
	if err := os.WriteFile(target, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(ws, ".mcp.json")
	if err := os.Symlink(target, project); err != nil {
		t.Fatal(err)
	}

	if err := UpsertMCPServerAt(t.Context(), project, "vendor", MCPServerConfig{Command: "npx"}); err != nil {
		t.Fatal(err)
	}

	if data, err := os.ReadFile(target); err != nil || string(data) != "{}" {
		t.Errorf("symlink target overwritten: %q, %v", data, err)
	}
	if info, err := os.Lstat(project); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Errorf(".mcp.json still a symlink: %v, %v", info, err)
	}
}

// The workflow-trust store lives in the shared pw settings file, so saving it
// must not narrow that file's mode.
func TestTrustRepoKeepsSharedSettingsMode(t *testing.T) {
	home := xdgHome(t)
	path := filepath.Join(home, ".config", "pw", settingsFileName)
	writeJSON(t, path, map[string]any{"other": map[string]any{"keep": true}})
	chmodExact(t, path, 0o644)

	if _, err := TrustRepo("github.com/org/repo", nil, nil); err != nil {
		t.Fatal(err)
	}

	assertPerm(t, path, 0o644)
}
