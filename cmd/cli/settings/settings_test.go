package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	t.Setenv("USERPROFILE", home)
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
	noSaveErr(t, SaveCodeModel("o:p/m"))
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

// The code key older pw versions kept in the shared settings file is never read: with no code.json, settings are the agents dir's or the defaults, and a save writes code.json and nothing else.
func TestTheSharedCodeKeyIsIgnored(t *testing.T) {
	for name, seed := range map[string]map[string]any{"no agents dir settings": nil, "agents dir settings": {"allocation": "agents-alloc"}} {
		t.Run(name, func(t *testing.T) {
			home := xdgHome(t)
			dir := filepath.Join(home, ".config", "pw")
			writeJSON(t, filepath.Join(dir, settingsFileName), map[string]any{
				"code": map[string]any{
					"model":         "shared-model",
					"permissions":   map[string]any{"allow": []string{"Bash(*)"}},
					"mcpServers":    map[string]any{"shared": map[string]any{"command": "x"}},
					"remoteControl": map[string]any{"start": true, "maxPermissionMode": "bypass-permissions"},
				},
				"other": true,
			})
			wantAllocation := ""
			if seed != nil {
				writeJSON(t, filepath.Join(home, ".config", agentsDirName, settingsFileName), seed)
				wantAllocation = "agents-alloc"
			}
			check := func(when string) {
				t.Helper()
				got := LoadCode()
				if got.Model != "" || got.Permissions != nil || got.MCPServers != nil || got.RemoteControl != nil || got.Allocation != wantAllocation {
					t.Errorf("settings %s = %+v, want none of the shared key's and allocation %q", when, got, wantAllocation)
				}
			}
			check("before a save")
			noSaveErr(t, SaveCodeEffort("high"))
			check("after a save")
			if _, err := os.Stat(filepath.Join(dir, codeSettingsFileName)); err != nil {
				t.Errorf("the save wrote no code.json: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dir, ".code-legacy-folded")); !os.IsNotExist(err) {
				t.Errorf("the save wrote .code-legacy-folded (stat: %v)", err)
			}
		})
	}
}

// Reading leaves the agents dir's settings where they are and creates nothing; only a save moves them.
func TestReadingLegacySettingsWritesNothing(t *testing.T) {
	home := xdgHome(t)
	legacy := filepath.Join(home, ".config", agentsDirName, settingsFileName)
	writeJSON(t, legacy, map[string]any{"allocation": "legacy-alloc"})
	before, err := os.ReadFile(legacy)
	if err != nil {
		t.Fatal(err)
	}

	if got := LoadCode().Allocation; got != "legacy-alloc" {
		t.Fatalf("allocation = %q, want the legacy one", got)
	}
	if _, err := ReadPath(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "pw")); !os.IsNotExist(err) {
		t.Errorf("reading legacy settings created ~/.config/pw (stat: %v)", err)
	}
	if after, _ := os.ReadFile(legacy); string(after) != string(before) {
		t.Errorf("reading rewrote the legacy file: %s", after)
	}

	noSaveErr(t, SaveCodeModel("o:p/m"))
	if got := LoadCode(); got.Allocation != "legacy-alloc" || got.Model != "o:p/m" {
		t.Errorf("settings after the first save = %+v, want the legacy allocation and the saved model", got)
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

	noSaveErr(t, SaveCodeModel("claude-sonnet-4-6"))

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

// The agents dir's sandbox setting survives the save that seeds code.json from it, and a mode save must not turn its default into a user preference.
func TestSandboxPreferenceSurvivesSeedAndSave(t *testing.T) {
	for _, tc := range []struct {
		name, seed string
		want       [2]bool // defaults off and on
	}{
		{"absent", `{}`, [2]bool{false, true}},
		{"localhost only", `{"sandbox":{"allowLocalhost":true}}`, [2]bool{false, true}},
		{"off", `{"sandbox":{"enabled":false,"allowLocalhost":true}}`, [2]bool{}},
		{"on", `{"sandbox":{"enabled":true}}`, [2]bool{true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := xdgHome(t)
			writeText(t, filepath.Join(home, ".config", "agents", "settings.json"), tc.seed)
			check := func() {
				t.Helper()
				cfg := LoadCode()
				if got := [2]bool{cfg.SandboxEnabled(false), cfg.SandboxEnabled(true)}; got != tc.want {
					t.Errorf("enabled for defaults [off on] = %v, want %v", got, tc.want)
				}
			}
			check()
			noSaveErr(t, SaveCodePermissionMode("auto"))
			check()
		})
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

	noSaveErr(t, SaveCodeModel("claude-sonnet-4-6"))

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

	noSaveErr(t, SaveCodeAllocation("alloc-1"))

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
			noSaveErr(t, SaveCodeModel(fmt.Sprintf("model-%d", i)))
			noSaveErr(t, SaveCodeSubagentDepth(i+1))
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
		// The lock file stays: removing it would let a waiter and a fresh acquirer each hold "the" lock.
		if e.Name() != "code.json" && e.Name() != "code.json.lock" {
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
			func(c *CodeSettings, v *bool) { c.MouseClicks = v }, true},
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

	noSaveErr(t, SaveCodeDisableSubagents(true))
	noSaveErr(t, SaveCodeSubagentModel("me:openai/gpt-5.2"))
	noSaveErr(t, SaveCodeSubagentConcurrency(4))
	noSaveErr(t, SaveCodeSubagentDepth(3))
	noSaveErr(t, SaveCodeSessionRetentionDays(7))
	noSaveErr(t, SaveCodeAutoCompactWindow(200_000))
	noSaveErr(t, SaveCodeMouseClicks(false))
	noSaveErr(t, SaveCodeReduceMotion(true))
	noSaveErr(t, SaveCodeRecap(false))
	noSaveErr(t, UpdateCodeRules("allow", func([]string) []string { return []string{"ReadFile", "GrepSearch"} }))
	noSaveErr(t, UpdateCodeDisabledSkills(func([]DisabledSkill) []DisabledSkill {
		return []DisabledSkill{{Name: "deploy", Source: "project", Directory: "/repo/.agents/skills/deploy"}}
	}))

	got := LoadCode()
	if !got.SubagentsDisabled() || got.MouseClicksEnabled() || !got.ReduceMotionEnabled() || got.RecapEnabled() {
		t.Errorf("toggles not persisted: %+v", got)
	}
	if got.SubagentModel != "me:openai/gpt-5.2" || got.SubagentConcurrency != 4 || got.SubagentDepth != 3 || got.SessionRetentionDays != 7 {
		t.Errorf("subagent/retention settings not persisted: %+v", got)
	}
	if got.AutoCompactWindow != 200_000 {
		t.Errorf("auto-compact window not persisted: %+v", got)
	}
	if len(got.Rules("allow")) != 2 {
		t.Errorf("allow rules not persisted: %+v", got.Rules("allow"))
	}
	if len(got.DisabledSkills) != 1 || got.DisabledSkills[0].Name != "deploy" {
		t.Errorf("disabled skills not persisted: %+v", got.DisabledSkills)
	}

	// Clearing the last rule must drop the key, not leave the old list behind.
	noSaveErr(t, UpdateCodeRules("allow", func([]string) []string { return nil }))
	if rules := LoadCode().Rules("allow"); len(rules) != 0 {
		t.Errorf("cleared allow list lingered: %v", rules)
	}

	noSaveErr(t, SaveCodeDisableSubagents(false))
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
	if got := LoadCode().Rules("allow"); !slices.Equal(got, []string{"Bash(ls:*)", "ReadFile"}) {
		t.Errorf("legacy rules must apply ahead of permissions.allow: %v", got)
	}

	deny := []string{"Bash(rm:*)"}
	noSaveErr(t, UpdateCodeRules("allow", func([]string) []string { return []string{"ReadFile"} }))
	if perms := permissionsBlock(); !slices.Equal(perms["allow"], []string{"ReadFile"}) || !slices.Equal(perms["deny"], deny) {
		t.Errorf("save must write allow and keep deny: %v", perms)
	}

	noSaveErr(t, UpdateCodeRules("allow", func([]string) []string { return nil }))
	if perms := permissionsBlock(); perms["allow"] != nil || !slices.Equal(perms["deny"], deny) {
		t.Errorf("clearing allow must leave deny alone: %v", perms)
	}

	noSaveErr(t, UpdateCodeRules("allow", func([]string) []string { return []string{"ReadFile"} }))
	noSaveErr(t, UpdateCodeRules("deny", func(rules []string) []string { return append(rules, "WebFetch") }))
	if perms := permissionsBlock(); !slices.Equal(perms["allow"], []string{"ReadFile"}) || !slices.Equal(perms["deny"], []string{"Bash(rm:*)", "WebFetch"}) {
		t.Errorf("a deny save must write deny and keep allow: %v", perms)
	}
	noSaveErr(t, UpdateCodeRules("deny", func([]string) []string { return nil }))
	noSaveErr(t, UpdateCodeRules("allow", func([]string) []string { return nil }))

	write(`{"permissions":{"allow":["ReadFile"]}}`)
	noSaveErr(t, UpdateCodeRules("allow", func([]string) []string { return nil }))
	if perms := permissionsBlock(); perms != nil {
		t.Errorf("an emptied permissions block must be dropped: %v", perms)
	}
}

// An ask rule is read from and saved to permissions.ask, never to the allow list beside it.
func TestAskRulesHaveTheirOwnList(t *testing.T) {
	xdgHome(t)
	path, err := FilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"permissions":{"allow":["ReadFile"],"ask":["WebFetch"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LoadCode().Rules("ask"); !slices.Equal(got, []string{"WebFetch"}) {
		t.Errorf(`Rules("ask") = %v`, got)
	}
	noSaveErr(t, UpdateCodeRules("ask", func(rules []string) []string { return append(rules, "Bash(git push:*)") }))
	c := LoadCode()
	if got := c.Rules("ask"); !slices.Equal(got, []string{"WebFetch", "Bash(git push:*)"}) {
		t.Errorf("after the save, ask = %v", got)
	}
	if got := c.Rules("allow"); !slices.Equal(got, []string{"ReadFile"}) {
		t.Errorf("an ask save changed allow: %v", got)
	}
}

func TestLoadNeither(t *testing.T) {
	xdgHome(t)
	got := LoadCode()
	if got.Model != "" || got.Allocation != "" || got.PermissionMode != "" || len(got.Rules("allow")) != 0 {
		t.Fatalf("expected empty settings, got %+v", got)
	}
}

// piko settings live under pw's own namespace: they hold Parallel Works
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
// by another tool; such a file neither stands in for code.json nor seeds it.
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
			codePath := filepath.Join(home, ".config", "pw", codeSettingsFileName)

			if source, _ := ReadSource(); source != codePath {
				t.Errorf("source = %q, want %s", source, codePath)
			}
			noSaveErr(t, SaveCodeModel("o:p/m"))
			if data, _ := os.ReadFile(codePath); strings.Contains(string(data), "theme") {
				t.Errorf("code.json was seeded from an unusable neutral file: %s", data)
			}
		})
	}
}

// A user coming from the agents dir keeps the same settings across the first save, which leaves the agents dir's file where it is.
func TestAgentsDirUserKeepsTheirSettingsAcrossTheFirstSave(t *testing.T) {
	home := xdgHome(t)
	agents := filepath.Join(home, ".config", agentsDirName, settingsFileName)
	writeJSON(t, agents, map[string]any{"model": "agents-model", "allocation": "agents-alloc", "effort": "low"})

	before := LoadCode()
	if before.Model != "agents-model" || before.Allocation != "agents-alloc" || before.Effort != "low" {
		t.Fatalf("settings before a save = %+v, want the agents dir's", before)
	}
	noSaveErr(t, SaveCodeReduceMotion(true))
	after := LoadCode()
	if after.Model != before.Model || after.Allocation != before.Allocation || after.Effort != before.Effort || !after.ReduceMotionEnabled() {
		t.Fatalf("settings after the first save = %+v, want %+v and the save", after, before)
	}
	if _, err := os.Stat(agents); err != nil {
		t.Errorf("the agents dir's file must stay for the other tools that share it: %v", err)
	}
}

// A code.json that does not parse is refused rather than saved over, and an empty one reads as no settings.
func TestSavesRefuseACodeFileThatDoesNotParse(t *testing.T) {
	home := xdgHome(t)
	codePath := filepath.Join(home, ".config", "pw", codeSettingsFileName)
	writeJSON(t, filepath.Join(home, ".config", agentsDirName, settingsFileName), map[string]any{"allocation": "legacy-alloc"})
	writeText(t, codePath, "{not json")

	err := SaveCodeModel("o:p/m")
	if err == nil || !strings.Contains(err.Error(), codePath) {
		t.Errorf("a save over a code.json that does not parse = %v, want an error naming it", err)
	}
	if data, _ := os.ReadFile(codePath); string(data) != "{not json" {
		t.Errorf("the refused save rewrote code.json: %s", data)
	}

	writeText(t, codePath, "")
	if err := SaveCodeModel("o:p/m"); err != nil {
		t.Fatalf("a save over an empty code.json = %v, want it treated as no settings", err)
	}
	if got := LoadCode(); got.Model != "o:p/m" || got.Allocation != "legacy-alloc" {
		t.Errorf("settings after a save over an empty code.json = %+v, want the save and the seeded allocation", got)
	}
}

// A code.json that is JSON but not an object is refused with an error saying it must be one.
func TestSavesRefuseACodeFileThatIsNotAnObject(t *testing.T) {
	home := xdgHome(t)
	codePath := filepath.Join(home, ".config", "pw", codeSettingsFileName)
	writeText(t, codePath, "[1]")

	if err := SaveCodeModel("o:p/m"); err == nil || !strings.Contains(err.Error(), "must hold a JSON object") {
		t.Errorf("a save over a code.json holding an array = %v, want an error saying it must hold a JSON object", err)
	}
	if data, _ := os.ReadFile(codePath); string(data) != "[1]" {
		t.Errorf("the refused save rewrote code.json: %s", data)
	}
}

// JSON that parses but holds a mistyped setting reads as no settings, so a save over it would erase every other one.
func TestSavesRefuseCodeSettingsOfTheWrongType(t *testing.T) {
	home := xdgHome(t)
	codePath := filepath.Join(home, ".config", "pw", codeSettingsFileName)
	const mistyped = `{"model":"keep-me","subagentDepth":"3","permissions":{"allow":["ReadFile"]}}`
	writeText(t, codePath, mistyped)

	err := SaveCodeEffort("high")
	if err == nil || !strings.Contains(err.Error(), codePath) {
		t.Errorf("a save over mistyped settings = %v, want an error naming %s", err, codePath)
	}
	if data, _ := os.ReadFile(codePath); string(data) != mistyped {
		t.Errorf("the refused save rewrote code.json: %s", data)
	}
}

// Every writer of code.json or the shared pw settings file waits for the settings lock, whichever process holds it.
func TestSettingsWritersWaitForTheSettingsLock(t *testing.T) {
	xdgHome(t)
	_, unlock, err := lockSettings()
	if err != nil {
		t.Fatal(err)
	}
	codePath, err := ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	saved := make(chan string, 3)
	go func() { noSaveErr(t, SaveCodeModel("o:p/m")); saved <- "code save" }()
	go func() {
		if err := UpsertMCPServerAt(t.Context(), codePath, "srv", MCPServerConfig{Command: "srv"}); err != nil {
			t.Error(err)
		}
		saved <- "MCP server add"
	}()
	go func() {
		if _, err := TrustRepo("o/r", []string{"V"}, nil); err != nil {
			t.Error(err)
		}
		saved <- "workflow trust"
	}()
	select {
	case who := <-saved:
		t.Fatalf("the %s finished while another holder had the settings lock", who)
	case <-time.After(300 * time.Millisecond):
	}
	unlock()
	for range 3 {
		select {
		case <-saved:
		case <-time.After(10 * time.Second):
			t.Fatal("a writer never got the lock")
		}
	}
	if got := LoadCode(); got.Model != "o:p/m" || got.MCPServers["srv"].Command != "srv" {
		t.Errorf("the code save and the MCP server add did not both land: %+v", got)
	}
	if _, ok := TrustedRepo("o/r"); !ok {
		t.Error("the workflow trust did not land")
	}
}

// The save that creates code.json from the agents dir's settings keeps their MCP servers.
func TestTheSeedKeepsTheAgentsDirsServers(t *testing.T) {
	home := xdgHome(t)
	writeJSON(t, filepath.Join(home, ".config", agentsDirName, settingsFileName), map[string]any{"mcpServers": map[string]any{"agents": map[string]any{"command": "a"}}})

	noSaveErr(t, SaveCodeEffort("high"))
	if got := LoadCode().MCPServers; got["agents"].Command != "a" {
		t.Errorf("servers after the seed = %+v, want the agents dir's", got)
	}
}

// An older pw's code key in the shared file survives a save byte for byte, whether the save creates code.json or one exists.
func TestAnOlderPWsSharedKeySurvivesASave(t *testing.T) {
	for name, existing := range map[string]bool{"no code.json": false, "existing code.json": true} {
		t.Run(name, func(t *testing.T) {
			home := xdgHome(t)
			shared := filepath.Join(home, ".config", "pw", settingsFileName)
			writeText(t, shared, "{\n    \"code\": {\"model\": \"old-pw\",\"allocation\":\"a\"},\n  \"other\": [1, 2]\n}\n")
			if existing {
				writeJSON(t, filepath.Join(home, ".config", "pw", codeSettingsFileName), map[string]any{"model": "new-pw"})
			}
			before, _ := os.ReadFile(shared)
			noSaveErr(t, SaveCodeEffort("high"))
			noSaveErr(t, UpsertMCPServerAt(t.Context(), filepath.Join(home, ".config", "pw", codeSettingsFileName), "srv", MCPServerConfig{Command: "srv"}))
			if after, _ := os.ReadFile(shared); string(after) != string(before) {
				t.Errorf("the shared file after new-pw saves = %q, want %q", after, before)
			}
		})
	}
}

// The fold writes nothing itself, so a save creating code.json writes it once.
func TestTheFoldLeavesTheWriteToTheSave(t *testing.T) {
	home := xdgHome(t)
	writeJSON(t, filepath.Join(home, ".config", agentsDirName, settingsFileName), map[string]any{"allocation": "legacy-alloc"})
	codePath, unlock, err := lockCode()
	if err != nil {
		t.Fatal(err)
	}
	data, err := foldLegacyCode(codePath)
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil || raw["allocation"] == nil {
		t.Errorf("the fold = %s, want the agents dir's settings", data)
	}
	if _, err := os.Stat(codePath); !os.IsNotExist(err) {
		t.Errorf("the fold wrote code.json itself (stat: %v)", err)
	}
}

// An empty code.json takes a raw write like a missing one.
func TestARawWriteOverAnEmptyCodeJSON(t *testing.T) {
	home := xdgHome(t)
	codePath := filepath.Join(home, ".config", "pw", codeSettingsFileName)
	if err := os.MkdirAll(filepath.Dir(codePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codePath, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	noSaveErr(t, UpsertMCPServerAt(t.Context(), codePath, "srv", MCPServerConfig{Command: "srv"}))
	if got := LoadCode().MCPServers["srv"].Command; got != "srv" {
		t.Errorf("server after a raw write over an empty code.json = %q, want srv", got)
	}
}

// Before code.json exists, the settings are named by the agents dir's file standing in for it, and by code.json once a save creates it.
func TestReadSourceNamesTheFileTheSettingsComeFrom(t *testing.T) {
	home := xdgHome(t)
	agents := filepath.Join(home, ".config", agentsDirName, settingsFileName)
	writeJSON(t, agents, map[string]any{"model": "agents-model", "mcpServers": map[string]any{"a": map[string]any{"command": "a"}}})

	if source, err := ReadSource(); err != nil || source != agents {
		t.Errorf("source before code.json exists = %q, %v; want %s", source, err, agents)
	}
	noSaveErr(t, SaveCodeEffort("high"))
	codePath := filepath.Join(home, ".config", "pw", codeSettingsFileName)
	if source, err := ReadSource(); err != nil || source != codePath {
		t.Errorf("source once code.json exists = %q, %v; want %s", source, err, codePath)
	}
}

func noSaveErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Error(err)
	}
}

// One malformed server in the agents dir's file hides no other: the seed and a remove both go ahead.
func TestAMalformedServerInTheSeedBlocksNothing(t *testing.T) {
	home := xdgHome(t)
	writeText(t, filepath.Join(home, ".config", agentsDirName, settingsFileName), `{"model":"agents-model","mcpServers":{"agents":{"command":"a"},"other":{"command":"o"},"agentsBad":{"args":"x"}}}`)
	codePath := filepath.Join(home, ".config", "pw", codeSettingsFileName)

	if got := LoadCode(); got.Model != "agents-model" || got.MCPServers["agents"].Command != "a" || got.MCPServers["other"].Command != "o" {
		t.Fatalf("settings before the seed = %+v, want the agents dir's settings and good servers", got)
	}
	servers, _, err := LoadCodeMCPServers()
	if bad, ok := errors.AsType[MCPServerErrors](err); !ok || bad["agentsBad"] == nil || len(servers) != 2 {
		t.Errorf("LoadCodeMCPServers = %+v, %v; want both good servers and the bad one named", servers, err)
	}
	removed, err := RemoveMCPServerAt(t.Context(), codePath, "other")
	if err != nil || !removed {
		t.Fatalf("remove across the seed = %v, %v", removed, err)
	}
	if got := LoadCode(); got.Model != "agents-model" || got.MCPServers["agents"].Command != "a" || len(got.MCPServers) != 1 {
		t.Errorf("settings after the seeding remove = %+v, want the rest kept", got)
	}
	if data, _ := os.ReadFile(codePath); !strings.Contains(string(data), "agentsBad") {
		t.Errorf("code.json after the seed = %s, want the malformed server kept as written", data)
	}
}

func TestAutoUpdateDefaultsOnOnlyWhereLaptopsRun(t *testing.T) {
	for goos, want := range map[string]bool{"darwin": true, "windows": true, "linux": false, "freebsd": false} {
		if got := autoUpdateDefaultFor(goos); got != want {
			t.Errorf("autoUpdateDefaultFor(%q) = %v, want %v", goos, got, want)
		}
	}
	on, off := true, false
	if !(CodeSettings{AutoUpdate: &on}).AutoUpdateEnabled() || (CodeSettings{AutoUpdate: &off}).AutoUpdateEnabled() {
		t.Error("a saved autoUpdate should win over the platform's default")
	}
}
