package settings

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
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
// resolve under <home>/.config deterministically.
func xdgHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(v, "")
	}
	return home
}

// Reading settings creates nothing; only a save makes the config directory.
func TestLoadingSettingsCreatesNoDirectory(t *testing.T) {
	home := xdgHome(t)
	LoadCode()
	LoadWorkflowSettings()
	if _, err := ReadPath(); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("loading settings created %s", entries[0].Name())
	}
	SaveCodeModel("o:p/m")
	if got := LoadCode().Model; got != "o:p/m" {
		t.Errorf("model after a save into a missing directory = %q, want o:p/m", got)
	}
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

func writeText(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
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

	if _, err := os.Stat(filepath.Join(home, ".config", "pw", "code.json")); err != nil {
		t.Fatalf("pw code settings not created on migration: %v", err)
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
	writeJSON(t, filepath.Join(home, ".config", "pw", "code.json"),
		map[string]any{"allocation": "alloc-1", "subagentMaxTurns": 12, "subagentTimeoutMinutes": -1})

	if got := LoadCode(); got.Allocation != "alloc-1" || got.SubagentMaxTurns != 12 || got.SubagentTimeoutMinutes != -1 {
		t.Fatalf("allocation not loaded from XDG: %+v", got)
	}
}

func TestSaveWritesXDGAndPreservesUnmodeled(t *testing.T) {
	home := xdgHome(t)
	path := filepath.Join(home, ".config", "pw", "code.json")
	writeJSON(t, path, map[string]any{"future": 1})

	SaveCodeModel("claude-sonnet-4-6")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("settings not written to the pw namespace: %v", err)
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
	path := filepath.Join(home, ".config", "pw", "code.json")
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

// The rename installs a new inode, so a user who tightened the file's mode must
// not have it silently widened back to 0644 by the next save.
func TestSaveCodePreservesFileMode(t *testing.T) {
	home := xdgHome(t)
	path := filepath.Join(home, ".config", "pw", "code.json")
	writeJSON(t, path, map[string]any{"model": "m"})
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	SaveCodeAllocation("alloc-1")

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("mode = %v, want 0600", got)
	}
}

// Concurrent saves must never leave a partial file or a stray temp file behind:
// a shared temp name lets two writers interleave and rename corrupt JSON in.
func TestConcurrentSavesLeaveValidSettings(t *testing.T) {
	home := xdgHome(t)
	dir := filepath.Join(home, ".config", "pw")

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			SaveCodeModel(fmt.Sprintf("model-%d", i))
			SaveCodeSubagentDepth(i + 1)
		})
	}
	wg.Wait()

	got := LoadCode()
	if got.Model == "" || got.SubagentDepth == 0 {
		t.Fatalf("concurrent saves lost the settings: %+v", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "code.json" {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

// The pointer-backed toggles default to their unset behavior and round-trip
// through the save/load cycle in both directions.
func TestCodeSettingsToggleDefaults(t *testing.T) {
	on, off := true, false
	cases := []struct {
		name  string
		get   func(CodeSettings) bool
		set   func(*CodeSettings, *bool)
		unset bool
	}{
		{"subagents disabled", CodeSettings.SubagentsDisabled,
			func(c *CodeSettings, v *bool) { c.DisableSubagents = v }, false},
		{"mouse clicks", CodeSettings.MouseClicksEnabled,
			func(c *CodeSettings, v *bool) { c.MouseClicks = v }, false},
		{"auto scroll", CodeSettings.AutoScrollEnabled,
			func(c *CodeSettings, v *bool) { c.AutoScroll = v }, true},
		{"reduce motion", CodeSettings.ReduceMotionEnabled,
			func(c *CodeSettings, v *bool) { c.ReduceMotion = v }, false},
		{"session recap", CodeSettings.RecapEnabled,
			func(c *CodeSettings, v *bool) { c.AwaySummaryEnabled = v }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var c CodeSettings
			if got := tc.get(c); got != tc.unset {
				t.Errorf("unset = %v, want %v", got, tc.unset)
			}
			tc.set(&c, &on)
			if !tc.get(c) {
				t.Error("explicitly on did not report on")
			}
			tc.set(&c, &off)
			if tc.get(c) {
				t.Error("explicitly off did not report off")
			}
		})
	}
}

func TestSaveCodeSettersRoundTrip(t *testing.T) {
	xdgHome(t)

	SaveCodeDisableSubagents(true)
	SaveCodeSubagentModel("me:openai/gpt-5.2")
	SaveCodeSubagentConcurrency(4)
	SaveCodeSubagentDepth(3)
	SaveCodeSessionRetentionDays(7)
	SaveCodeAutoCompactWindow(200_000)
	SaveCodeMouseClicks(true)
	SaveCodeReduceMotion(true)
	SaveCodeRecap(false)
	SaveCodeAllowRules([]string{"ReadFile", "GrepSearch"})
	SaveCodeDisabledSkills([]DisabledSkill{{Name: "deploy", Source: "project", Directory: "/repo/.agents/skills/deploy"}})

	got := LoadCode()
	if !got.SubagentsDisabled() || !got.MouseClicksEnabled() || !got.ReduceMotionEnabled() || got.RecapEnabled() {
		t.Errorf("toggles not persisted: %+v", got)
	}
	if got.SubagentModel != "me:openai/gpt-5.2" || got.SubagentConcurrency != 4 || got.SubagentDepth != 3 || got.SessionRetentionDays != 7 {
		t.Errorf("subagent/retention settings not persisted: %+v", got)
	}
	if got.AutoCompactWindow != 200_000 {
		t.Errorf("auto-compact window not persisted: %+v", got)
	}
	if len(got.AllowRules()) != 2 {
		t.Errorf("allow rules not persisted: %+v", got.AllowRules())
	}
	if len(got.DisabledSkills) != 1 || got.DisabledSkills[0].Name != "deploy" {
		t.Errorf("disabled skills not persisted: %+v", got.DisabledSkills)
	}

	// Clearing the last rule must drop the key, not leave the old list behind.
	SaveCodeAllowRules(nil)
	if rules := LoadCode().AllowRules(); len(rules) != 0 {
		t.Errorf("cleared allow list lingered: %v", rules)
	}

	SaveCodeDisableSubagents(false)
	if LoadCode().SubagentsDisabled() {
		t.Error("re-enabling subagents did not persist")
	}
}

// Legacy allowedTools still apply and move on the next save; unmodeled permissions fields survive it.
func TestLoadCodeFoldsLegacyAllowedTools(t *testing.T) {
	xdgHome(t)
	path, err := FilePath()
	if err != nil {
		t.Fatal(err)
	}
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	permissionsBlock := func() map[string][]string {
		t.Helper()
		var top map[string]json.RawMessage
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &top); err != nil {
			t.Fatal(err)
		}
		if _, ok := top["allowedTools"]; ok {
			t.Error("the legacy key must be dropped on save")
		}
		var perms map[string][]string
		_ = json.Unmarshal(top["permissions"], &perms)
		return perms
	}

	write(`{"allowedTools":["Bash(ls:*)"],"permissions":{"allow":["ReadFile"],"deny":["Bash(rm:*)"]}}`)
	if got := LoadCode().AllowRules(); !slices.Equal(got, []string{"Bash(ls:*)", "ReadFile"}) {
		t.Errorf("legacy rules must apply ahead of permissions.allow: %v", got)
	}

	deny := []string{"Bash(rm:*)"}
	SaveCodeAllowRules([]string{"ReadFile"})
	if perms := permissionsBlock(); !slices.Equal(perms["allow"], []string{"ReadFile"}) || !slices.Equal(perms["deny"], deny) {
		t.Errorf("save must write allow and keep deny: %v", perms)
	}

	SaveCodeAllowRules(nil)
	if perms := permissionsBlock(); perms["allow"] != nil || !slices.Equal(perms["deny"], deny) {
		t.Errorf("clearing allow must leave deny alone: %v", perms)
	}

	write(`{"permissions":{"allow":["ReadFile"]}}`)
	SaveCodeAllowRules(nil)
	if perms := permissionsBlock(); perms != nil {
		t.Errorf("an emptied permissions block must be dropped: %v", perms)
	}
}

func TestLoadNeither(t *testing.T) {
	xdgHome(t)
	got := LoadCode()
	if got.Model != "" || got.Allocation != "" || got.PermissionMode != "" || len(got.AllowRules()) != 0 {
		t.Fatalf("expected empty settings, got %+v", got)
	}
}

// pw code settings live under pw's own namespace: they hold Parallel Works
// preferences (allocation, pw-addressed model), not anything cross-tool.
func TestFilePathIsPWNamespaced(t *testing.T) {
	home := xdgHome(t)
	path, err := FilePath()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".config", "pw", "code.json")
	if path != want {
		t.Fatalf("settings path = %q, want %q", path, want)
	}
}

// Settings written to the vendor-neutral agents dir migrate into pw's
// namespace, and the portable definitions beside them are left alone.
func TestMigrateFromAgentsDir(t *testing.T) {
	home := xdgHome(t)
	agentsSettings := filepath.Join(home, ".config", "agents", "settings.json")
	writeJSON(t, agentsSettings, map[string]any{"allocation": "team-alloc", "model": "me:codex/x"})
	// Portable definitions that must survive the move.
	defPath := filepath.Join(home, ".config", "agents", "agents", "scout.md")
	if err := os.MkdirAll(filepath.Dir(defPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(defPath, []byte("---\nname: scout\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := LoadCode()
	if got.Allocation != "team-alloc" || got.Model != "me:codex/x" {
		t.Fatalf("settings not migrated: %+v", got)
	}
	// The neutral dir is a shared convention: another tool may own this file
	// on a machine where pw never wrote it, so migration copies, never deletes.
	if _, err := os.Stat(agentsSettings); err != nil {
		t.Errorf("old neutral settings.json must be left in place: %v", err)
	}
	if _, err := os.Stat(defPath); err != nil {
		t.Errorf("portable agent definitions must stay in the neutral dir: %v", err)
	}
}

// The neutral dir is shared, so the file there may be empty, corrupt, or owned
// by another tool. Adopting it anyway would report a successful migration and
// strand the user's real settings in the shared pw file forever.
func TestMigrateFromAgentsDirIgnoresUnusableFile(t *testing.T) {
	cases := []struct{ name, contents string }{
		{"corrupt", "{not json"},
		{"empty file", ""},
		{"empty object", "{}"},
		{"json null", "null"},
		{"foreign tool", `{"theme":"dark","editor":"vim"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := xdgHome(t)
			writeText(t, filepath.Join(home, ".config", "agents", settingsFileName), tc.contents)
			writeJSON(t, filepath.Join(home, ".config", "pw", settingsFileName),
				map[string]any{"code": map[string]any{"allocation": "real-alloc"}})

			if got := LoadCode(); got.Allocation != "real-alloc" {
				t.Fatalf("shared pw settings lost to an unusable neutral file: %+v", got)
			}
		})
	}
}

// With both sources present and the neutral one usable, it wins.
func TestMigrateFromAgentsDirWinsOverSharedSettings(t *testing.T) {
	home := xdgHome(t)
	writeJSON(t, filepath.Join(home, ".config", "agents", settingsFileName),
		map[string]any{"allocation": "neutral-alloc"})
	writeJSON(t, filepath.Join(home, ".config", "pw", settingsFileName),
		map[string]any{"code": map[string]any{"allocation": "shared-alloc"}})

	if got := LoadCode(); got.Allocation != "neutral-alloc" {
		t.Fatalf("neutral settings should take precedence: %+v", got)
	}
}

// The original layout — a `code` key inside the shared pw settings file — still
// migrates for users who never hit the neutral location.
func TestMigrateFromSharedPWSettings(t *testing.T) {
	home := xdgHome(t)
	shared := filepath.Join(home, ".config", "pw", "settings.json")
	writeJSON(t, shared, map[string]any{
		"code":    map[string]any{"allocation": "legacy-alloc"},
		"context": "keep-me",
	})

	if got := LoadCode(); got.Allocation != "legacy-alloc" {
		t.Fatalf("legacy code key not migrated: %+v", got)
	}
	data, err := os.ReadFile(shared)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, still := raw["code"]; still {
		t.Error("code key should be stripped from the shared pw settings file")
	}
	if raw["context"] != "keep-me" {
		t.Error("migration must not disturb other pw settings")
	}
}
