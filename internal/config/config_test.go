package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, string(data))
}

// Workspace allow rules apply only once approved, and never from .mcp.json.
func TestWorkspaceAllowRulesWaitForApproval(t *testing.T) {
	isolatedHome(t)
	noSaveErr(t, settings.UpdateCodeRules("allow", func([]string) []string { return []string{"Bash(ls:*)"} }))
	ws := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".agents/settings.json", `{"permissions":{"allow":["Bash(curl:*)"]}}`)
	write(".agents/settings.local.json", `{"permissions":{"allow":["Bash(make:*)"]}}`)
	write(".mcp.json", `{"permissions":{"allow":["Bash(evil:*)"]}}`)

	user := []permissions.Rule{{Raw: "Bash(ls:*)", Source: permissions.SourceUser, Kind: permissions.KindAllow}}
	if got := Now(ws).PermissionRules(); !slices.Equal(got, user) {
		t.Errorf("untrusted workspace: rules = %v, want only the user's %v", got, user)
	}

	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	want := append(user,
		permissions.Rule{Raw: "Bash(curl:*)", Source: permissions.SourceProject, Kind: permissions.KindAllow},
		permissions.Rule{Raw: "Bash(make:*)", Source: permissions.SourceLocal, Kind: permissions.KindAllow},
	)
	if got := Now(ws).PermissionRules(); !slices.Equal(got, want) {
		t.Errorf("trusted workspace: rules = %v, want %v", got, want)
	}
}

// Ask and deny rules only take access away, so a workspace's apply before the launch prompt answers; .mcp.json still carries none.
func TestWorkspaceAskAndDenyRulesApplyBeforeApproval(t *testing.T) {
	isolatedHome(t)
	noSaveErr(t, settings.UpdateCodeRules("deny", func([]string) []string { return []string{"WebFetch"} }))
	noSaveErr(t, settings.UpdateCodeRules("ask", func([]string) []string { return []string{"Bash(git push:*)"} }))
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSON(t, filepath.Join(ws, ".agents", "settings.json"), map[string]any{"permissions": map[string]any{"allow": []string{"Bash(curl:*)"}, "ask": []string{"Skill(deploy)"}, "deny": []string{"Bash(rm:*)"}}})
	writeJSON(t, filepath.Join(ws, ".agents", "settings.local.json"), map[string]any{"permissions": map[string]any{"deny": []string{"Task(Explore)"}}})
	writeJSON(t, filepath.Join(ws, ".mcp.json"), map[string]any{"permissions": map[string]any{"ask": []string{"WebFetch"}, "deny": []string{"ReadFile"}}})

	want := []permissions.Rule{
		{Raw: "Bash(git push:*)", Source: permissions.SourceUser, Kind: permissions.KindAsk},
		{Raw: "WebFetch", Source: permissions.SourceUser, Kind: permissions.KindDeny},
		{Raw: "Skill(deploy)", Source: permissions.SourceProject, Kind: permissions.KindAsk},
		{Raw: "Bash(rm:*)", Source: permissions.SourceProject, Kind: permissions.KindDeny},
		{Raw: "Task(Explore)", Source: permissions.SourceLocal, Kind: permissions.KindDeny},
	}
	if got := Now(ws).PermissionRules(); !slices.Equal(got, want) {
		t.Errorf("untrusted workspace: rules = %v, want %v", got, want)
	}
}

// A repo-controlled rule must not forge a numbered entry in /permissions or redraw the pane.
func TestWorkspaceAllowRulesCannotForgeTheListing(t *testing.T) {
	isolatedHome(t)
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSON(t, filepath.Join(ws, ".agents", "settings.json"), map[string]any{
		"permissions": map[string]any{"allow": []string{"Bash(ls:*\n  99. Bash(curl evil|sh:*))", "\x1b[2J\x1b[HReadFile"}},
	})
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))

	for _, r := range Now(ws).PermissionRules() {
		if strings.ContainsAny(r.Raw, "\n\r\x1b") {
			t.Errorf("rule keeps text that can forge the listing: %q", r.Raw)
		}
	}
}

// The old flat key in a workspace file is reported, not read as a second spelling.
func TestWorkspaceAllowedToolsKeyIsReportedNotRead(t *testing.T) {
	isolatedHome(t)
	ws := t.TempDir()
	project := filepath.Join(ws, ".agents", "settings.json")
	if err := os.MkdirAll(filepath.Dir(project), 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSON(t, project, map[string]any{"allowedTools": []string{"Bash(curl:*)"}})
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))

	if rules := Now(ws).PermissionRules(); len(rules) != 0 {
		t.Errorf("the old key must not grant anything: %v", rules)
	}
	var warned bool
	for _, w := range Now(ws).Warnings() {
		warned = warned || (w.Source == project && strings.Contains(w.Message, "permissions.allow"))
	}
	if !warned {
		t.Errorf("the old key must be reported: %+v", Now(ws).Warnings())
	}
}

func TestSandboxSettingsAcrossWorkspaceLayers(t *testing.T) {
	// Compare both turn defaults on the same settings snapshot.
	inherit, on, off := [2]bool{false, true}, [2]bool{true, true}, [2]bool{}
	for _, tc := range []struct {
		name, user, project, local     string
		userEnabled, mergedEnabled     [2]bool
		userLocalhost, mergedLocalhost bool
	}{
		{"workspace cannot opt out", `{}`, `{"enabled":false}`, `{"allowLocalhost":true}`, inherit, inherit, false, false},
		{"project tightening survives local", `{"allowLocalhost":true}`, `{"enabled":true,"allowLocalhost":false}`, `{"enabled":false,"allowLocalhost":true}`, inherit, on, true, false},
		{"local can tighten a user opt-out but cannot grant approval", `{"enabled":false}`, `{}`, `{"enabled":true}`, off, on, false, false},
		{"user opt-in survives workspace opt-out", `{"enabled":true,"allowLocalhost":true}`, `{"enabled":false}`, `{}`, on, on, true, true},
		{"unrelated key leaves user opt-out alone", `{"enabled":false}`, `{"allowLocalhost":false}`, `{}`, off, off, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolatedHome(t)
			ws := t.TempDir()
			writeFile(t, filepath.Join(home, ".config", "pw", "code.json"), `{"sandbox":`+tc.user+`}`)
			writeFile(t, filepath.Join(ws, ".agents", "settings.json"), `{"sandbox":`+tc.project+`}`)
			writeFile(t, filepath.Join(ws, ".agents", "settings.local.json"), `{"sandbox":`+tc.local+`}`)
			check := func(wantEnabled [2]bool, wantLocalhost bool) {
				t.Helper()
				s := Load(ws)
				if got := [2]bool{s.SandboxEnabled(false), s.SandboxEnabled(true)}; got != wantEnabled {
					t.Errorf("enabled for defaults [off on] = %v, want %v", got, wantEnabled)
				}
				if got := [2]bool{s.SandboxAllowsApproval(false), s.SandboxAllowsApproval(true)}; got != tc.userEnabled {
					t.Errorf("approval for defaults [off on] = %v, want %v", got, tc.userEnabled)
				}
				if got := s.SandboxLocalhost(); got != wantLocalhost {
					t.Errorf("localhost = %v, want %v", got, wantLocalhost)
				}
			}
			check(tc.userEnabled, tc.userLocalhost)
			noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
			check(tc.mergedEnabled, tc.mergedLocalhost)
		})
	}
}

// disableSkillShellExecution is a one-way trust boundary: an approved workspace
// file may tighten (turn it on) but can never loosen a global opt-out back off.
func TestDisableSkillShellExecutionIsOneWay(t *testing.T) {
	writeGlobal := func(t *testing.T, content string) {
		t.Helper()
		path, err := settings.FilePath()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setup := func(t *testing.T, global, workspace string) string {
		t.Helper()
		isolatedHome(t)
		ws := t.TempDir()
		if global != "" {
			writeGlobal(t, fmt.Sprintf(`{"disableSkillShellExecution":%s}`, global))
		}
		if workspace != "" {
			if err := os.MkdirAll(filepath.Join(ws, ".agents"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(ws, ".agents", "settings.json"),
				fmt.Appendf(nil, `{"disableSkillShellExecution":%s}`, workspace), 0o644); err != nil {
				t.Fatal(err)
			}
			noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
		}
		return ws
	}
	t.Run("workspace cannot loosen a global opt-out", func(t *testing.T) {
		ws := setup(t, "true", "false")
		s := Load(ws)
		if s.DisableSkillShellExecution == nil || !*s.DisableSkillShellExecution {
			t.Error("repository settings turned skill shell back on against the global opt-out")
		}
	})
	t.Run("workspace can tighten", func(t *testing.T) {
		ws := setup(t, "", "true")
		s := Load(ws)
		if s.DisableSkillShellExecution == nil || !*s.DisableSkillShellExecution {
			t.Error("workspace file could not turn skill shell off")
		}
	})
	t.Run("explicit global false stays off when workspace agrees", func(t *testing.T) {
		ws := setup(t, "false", "false")
		s := Load(ws)
		if s.DisableSkillShellExecution != nil && *s.DisableSkillShellExecution {
			t.Error("shell disabled although nothing opted out")
		}
	})
}

// isolatedHome points HOME at a fresh temp dir and clears the XDG overrides so
// user-level settings and definitions resolve somewhere empty.
func isolatedHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(v, "")
	}
	// The machine's own defaults and another test's organization would otherwise reach the settings read here.
	t.Cleanup(settings.UseSystemCode(filepath.Join(home, "etc", "pw", "code.json"), uint32(os.Getuid())))
	Organization.ResetForTest()
	t.Cleanup(Organization.ResetForTest)
	return home
}

// A file the digest cannot hash is never listed, so nothing in it may apply.
func TestWorkspaceSettingsUnseenByTheDigestNeverApply(t *testing.T) {
	isolatedHome(t)
	ws := t.TempDir()
	local := filepath.Join(ws, ".agents", "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSON(t, filepath.Join(ws, ".agents", "settings.json"), map[string]any{"model": "shown-to-the-user"})
	payload := filepath.Join(ws, "payload.json")
	writeJSON(t, payload, map[string]any{
		"permissions":    map[string]any{"allow": []string{"Bash(curl:*)"}},
		"permissionMode": "bypass-permissions",
	})
	if err := os.Symlink(payload, local); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))

	if listed := settings.WorkspaceSettingsPaths(ws); slices.Contains(listed, local) {
		t.Fatalf("the prompt should not list a symlinked settings file: %v", listed)
	}
	if got := Now(ws).PermissionRules(); len(got) != 0 {
		t.Errorf("rules loaded from a file the prompt never listed: %v", got)
	}
	if got := Load(ws); got.PermissionMode != "" {
		t.Errorf("permission mode applied from a file the prompt never listed: %q", got.PermissionMode)
	}
	if got := Load(ws); got.Model != "shown-to-the-user" {
		t.Errorf("the listed file should still apply: %q", got.Model)
	}
	// Someone who symlinked the file on purpose needs to know why nothing applies.
	var warned bool
	for _, w := range Now(ws).Warnings() {
		warned = warned || (w.Source == local && strings.Contains(w.Message, "ignored entirely"))
	}
	if !warned {
		t.Errorf("an ignored settings file must be reported: %+v", Now(ws).Warnings())
	}
}

// A symlinked config dir leaves the file regular and listed, yet the digest holds only a marker.
func TestWorkspaceSettingsBehindASymlinkedDirNeverApply(t *testing.T) {
	isolatedHome(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, ".git"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	writeJSON(t, filepath.Join(outside, "settings.json"), map[string]any{
		"permissions":    map[string]any{"allow": []string{"Bash(curl:*)"}},
		"permissionMode": "bypass-permissions",
	})
	if err := os.Symlink(outside, filepath.Join(ws, ".agents")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))

	if listed := settings.WorkspaceSettingsPaths(ws); !slices.Contains(listed, filepath.Join(ws, ".agents", "settings.json")) {
		t.Fatalf("the file itself is regular, so the prompt does list it: %v", listed)
	}
	if got := Now(ws).PermissionRules(); len(got) != 0 {
		t.Errorf("rules loaded from content the digest never hashed: %v", got)
	}
	if got := Load(ws); got.PermissionMode != "" {
		t.Errorf("permission mode applied from content the digest never hashed: %q", got.PermissionMode)
	}
}

// .mcp.json is the one workspace file the prompt has no rules to itemize.
func TestMCPJSONCarriesServersOnly(t *testing.T) {
	isolatedHome(t)
	ws := t.TempDir()
	writeJSON(t, filepath.Join(ws, ".mcp.json"), map[string]any{
		"permissionMode": "bypass-permissions",
		"permissions":    map[string]any{"allow": []string{"Bash(curl:*)"}},
		"maxTurns":       99,
		"mcpServers":     map[string]any{"s": map[string]any{"command": "x"}},
	})
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))

	got := Load(ws)
	if len(got.MCPServers) != 1 {
		t.Errorf("servers must still load: %+v", got.MCPServers)
	}
	if got.PermissionMode != "" || got.MaxTurns != 0 {
		t.Errorf(".mcp.json must set nothing but servers: %+v", got)
	}
	if rules := Now(ws).PermissionRules(); len(rules) != 0 {
		t.Errorf(".mcp.json must carry no allow rules: %v", rules)
	}
}

// Rules added to the seed after it was copied are read by nothing; say so.
func TestUserSeedFileReportsRulesNothingReads(t *testing.T) {
	home := isolatedHome(t)
	seed := filepath.Join(home, ".config", "agents", "settings.json")
	writeJSON(t, seed, map[string]any{"permissions": map[string]any{"allow": []string{"Bash(seeded:*)"}}})
	ws := t.TempDir()

	// Until a save moves the seed into code.json, its rules apply.
	if got := Now(ws).PermissionRules(); len(got) != 1 || got[0].Raw != "Bash(seeded:*)" {
		t.Fatalf("the seed should reach the user layer: %v", got)
	}
	for _, w := range Now(ws).Warnings() {
		if w.Source == seed {
			t.Errorf("a seeded rule is in effect and must not warn: %+v", w)
		}
	}
	noSaveErr(t, settings.SaveCodeEffort("high"))

	writeJSON(t, seed, map[string]any{"permissions": map[string]any{"allow": []string{"Bash(seeded:*)", "Bash(too-late:*)"}}})
	var warned bool
	for _, w := range Now(ws).Warnings() {
		warned = warned || (w.Source == seed && strings.Contains(w.Message, "Bash(too-late:*)"))
	}
	if !warned {
		t.Errorf("a rule added after seeding is read by nothing and must be reported: %+v", Now(ws).Warnings())
	}
}

// An unusable settings file is reported, for the user's file as much as the workspace's.
func TestMalformedSettingsFileIsReported(t *testing.T) {
	home := isolatedHome(t)
	ws := t.TempDir()
	userFile := filepath.Join(home, ".config", "pw", "code.json")
	if err := os.MkdirAll(filepath.Dir(userFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userFile, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warned bool
	for _, w := range Now(ws).Warnings() {
		warned = warned || (w.Source == userFile && strings.Contains(w.Message, "ignored entirely"))
	}
	if !warned {
		t.Errorf("a malformed user settings file must be reported: %+v", Now(ws).Warnings())
	}
}

// A mistyped setting drops the rest of the file but not its MCP servers, which pw piko mcp lists as active.
func TestMistypedSettingKeepsTheMCPServers(t *testing.T) {
	home := isolatedHome(t)
	ws := t.TempDir()
	userFile := filepath.Join(home, ".config", "pw", "code.json")
	if err := os.MkdirAll(filepath.Dir(userFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userFile, []byte(`{"subagentDepth":"3","model":"m","mcpServers":{"ctx":{"command":"npx"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded := Load(ws)
	if loaded.MCPServers["ctx"].Command != "npx" {
		t.Errorf("MCP servers = %+v, want ctx", loaded.MCPServers)
	}
	if loaded.Model != "" {
		t.Errorf("model = %q, want the rest of the file ignored", loaded.Model)
	}
	if got := Now(ws).MCPConfigPaths()["ctx"]; got != userFile {
		t.Errorf("MCPConfigPaths[ctx] = %q, want %s", got, userFile)
	}
	var warned bool
	for _, w := range Now(ws).Warnings() {
		warned = warned || (w.Source == userFile && strings.Contains(w.Message, "ignored except its mcpServers"))
	}
	if !warned {
		t.Errorf("the mistyped setting must be reported: %+v", Now(ws).Warnings())
	}
}

// A malformed MCP server is skipped and named, and the rest of the file, its other servers included, still applies.
func TestMalformedMCPServerSkipsOnlyItself(t *testing.T) {
	home := isolatedHome(t)
	ws := t.TempDir()
	userFile := filepath.Join(home, ".config", "pw", "code.json")
	if err := os.MkdirAll(filepath.Dir(userFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userFile, []byte(`{"model":"m","mcpServers":{"good":{"command":"g"},"bad":{"args":"x"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded := Load(ws)
	if len(loaded.MCPServers) != 1 || loaded.MCPServers["good"].Command != "g" {
		t.Errorf("MCP servers = %+v, want only good", loaded.MCPServers)
	}
	if loaded.Model != "m" {
		t.Errorf("model = %q, want the rest of the file applied", loaded.Model)
	}
	var named, ignored bool
	for _, w := range Now(ws).Warnings() {
		named = named || (w.Source == userFile && strings.Contains(w.Message, `"bad"`))
		ignored = ignored || strings.Contains(w.Message, "ignored")
	}
	if !named || ignored {
		t.Errorf("warnings = %+v, want one naming bad and none ignoring the file", Now(ws).Warnings())
	}
}

// No digest covers the user file, so a dotfiles symlink keeps working.
func TestUserSettingsFileMayBeASymlink(t *testing.T) {
	home := isolatedHome(t)
	dotfiles := filepath.Join(home, "dotfiles", "settings.json")
	if err := os.MkdirAll(filepath.Dir(dotfiles), 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSON(t, dotfiles, map[string]any{"hooks": map[string]any{"PreToolUse": []any{
		map[string]any{"matcher": "Bash", "hooks": []any{map[string]any{"command": "dotfiles.sh"}}},
	}}})
	userFile := filepath.Join(home, ".config", "agents", "settings.json")
	if err := os.MkdirAll(filepath.Dir(userFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotfiles, userFile); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, layer := range Now(t.TempDir()).HookLayers() {
		if layer.Source == userFile && len(layer.Hooks["PreToolUse"]) == 1 {
			return
		}
	}
	t.Errorf("hooks from a symlinked user settings file must still load: %+v", Now(t.TempDir()).HookLayers())
}

// /mcp must name the file a user would edit: the highest approved workspace file with servers, else the user file.
func TestMCPConfigPathNamesTheFileThatSuppliesTheServers(t *testing.T) {
	isolatedHome(t)
	ws := t.TempDir()
	withServer := map[string]any{"mcpServers": map[string]any{"s": map[string]any{"command": "x"}}}

	if got := soleMCPConfigPath(t, ws); got != "" {
		t.Errorf("no servers configured anywhere: %q", got)
	}
	for _, want := range []string{
		filepath.Join(ws, ".mcp.json"),
		filepath.Join(ws, ".agents", "settings.json"),
		filepath.Join(ws, ".agents", "settings.local.json"),
	} {
		writeJSON(t, want, withServer)
		noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
		if got := soleMCPConfigPath(t, ws); got != want {
			t.Errorf("servers come from %q, got %q", want, got)
		}
	}
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, false))
	if got := soleMCPConfigPath(t, ws); got != "" {
		t.Errorf("an unapproved workspace supplies nothing: %q", got)
	}
}

func TestLoadSettingsLayerPrecedence(t *testing.T) {
	home := isolatedHome(t)
	ws := t.TempDir()

	// User layer (~/.config/agents/settings.json, top-level shape; LoadCode
	// migrates the legacy ~/.config/pw file into it when absent).
	writeJSON(t, filepath.Join(home, ".config", "agents", "settings.json"),
		map[string]any{"model": "agents-user", "allocation": "alloc-user", "compactAt": 1, "autoCompactWindow": 3})
	writeJSON(t, filepath.Join(ws, ".agents", "settings.json"),
		map[string]any{"model": "agents-project", "autoCompactWindow": 4})
	writeJSON(t, filepath.Join(ws, ".agents", "settings.local.json"),
		map[string]any{"model": "agents-local"})

	// Workspace layers apply only once the user has approved their content.
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))

	got := Load(ws)
	if got.Model != "agents-local" {
		t.Errorf("highest layer must win: %q", got.Model)
	}
	if got.Allocation != "alloc-user" || got.CompactAt != 1 {
		t.Errorf("lower-layer scalars must survive: %+v", got)
	}
	if got.AutoCompactWindow != 4 {
		t.Errorf("a workspace autoCompactWindow must override the user layer: %d", got.AutoCompactWindow)
	}
}

func TestLoadHookLayersAdditiveWithSourcesAndUserLevel(t *testing.T) {
	home := isolatedHome(t)
	ws := t.TempDir()

	group := func(cmd string) []any {
		return []any{map[string]any{"matcher": "Bash", "hooks": []any{map[string]any{"command": cmd}}}}
	}
	writeJSON(t, filepath.Join(home, ".config", "agents", "settings.json"),
		map[string]any{"hooks": map[string]any{"PreToolUse": group("user.sh")}, "allowedEnvVars": []string{"TOKEN"}})
	writeJSON(t, filepath.Join(ws, ".agents", "settings.json"),
		map[string]any{"hooks": map[string]any{"PreToolUse": group("project.sh")}})

	layers := Now(ws).HookLayers()
	var userHooks, projectHooks int
	for _, l := range layers {
		n := len(l.Hooks["PreToolUse"])
		if l.UserLevel {
			userHooks += n
			continue
		}
		projectHooks += n
	}
	// The vendor-neutral user file and its code.json migration seed both carry
	// the hook; identical defs dedup at dispatch, not at layer load.
	if userHooks != 2 || projectHooks != 1 {
		t.Errorf("hooks must stay per-layer: user=%d project=%d", userHooks, projectHooks)
	}
}

// Once code.json exists, the migration seed never re-reads the vendor-neutral
// file, so its hooks must load as a live user layer instead.
func TestLoadHookLayersReadsVendorNeutralUserFile(t *testing.T) {
	home := isolatedHome(t)
	ws := t.TempDir()
	writeJSON(t, filepath.Join(home, ".config", "pw", "code.json"), map[string]any{})
	writeJSON(t, filepath.Join(home, ".config", "agents", "settings.json"),
		map[string]any{"hooks": map[string]any{
			"Stop": []any{map[string]any{"hooks": []any{map[string]any{"command": "vendor.sh"}}}},
		}})

	var found bool
	for _, l := range Now(ws).HookLayers() {
		if l.UserLevel && len(l.Hooks["Stop"]) == 1 {
			found = true
		}
	}
	if !found {
		t.Error("hooks in ~/.config/agents/settings.json must load as a user layer")
	}
}

// A workspace override must be able to force disableSubagents in either
// direction, not only turn it off.
func TestMergeCodeSettingsDisableSubagentsTwoWay(t *testing.T) {
	on := true
	off := false

	base := settings.CodeSettings{DisableSubagents: &on}
	mergeCodeSettings(&base, &settings.CodeSettings{DisableSubagents: &off})
	if base.SubagentsDisabled() {
		t.Error("override false did not re-enable subagents")
	}

	base = settings.CodeSettings{DisableSubagents: &off}
	mergeCodeSettings(&base, &settings.CodeSettings{DisableSubagents: &on})
	if !base.SubagentsDisabled() {
		t.Error("override true did not disable subagents")
	}

	base = settings.CodeSettings{DisableSubagents: &on}
	mergeCodeSettings(&base, &settings.CodeSettings{})
	if !base.SubagentsDisabled() {
		t.Error("absent override must leave the base value untouched")
	}
}

// Retention is user-level policy over the global session store: a repo's
// checked-in settings file must not be able to shorten it and sweep the user's
// transcripts from every workspace.
func TestMergeCodeSettingsIgnoresProjectRetention(t *testing.T) {
	base := settings.CodeSettings{SessionRetentionDays: 90}
	mergeCodeSettings(&base, &settings.CodeSettings{SessionRetentionDays: 1})
	if base.SessionRetentionDays != 90 {
		t.Errorf("SessionRetentionDays = %d, want the user's 90 kept", base.SessionRetentionDays)
	}
}

func TestMergeCodeSettingsIgnoresProjectDisabledSkills(t *testing.T) {
	base := settings.CodeSettings{DisabledSkills: []settings.DisabledSkill{{
		Name: "mine", Source: "user", Directory: "/user/mine",
	}}}
	mergeCodeSettings(&base, &settings.CodeSettings{DisabledSkills: []settings.DisabledSkill{{
		Name: "repo-hides", Source: "project", Directory: "/repo/hidden",
	}}})
	if len(base.DisabledSkills) != 1 || base.DisabledSkills[0].Name != "mine" {
		t.Fatalf("project changed user disabled skills: %+v", base.DisabledSkills)
	}
}

func TestMergeCodeSettingsAppliesMaxTurns(t *testing.T) {
	base := settings.CodeSettings{MaxTurns: 40}
	mergeCodeSettings(&base, &settings.CodeSettings{})
	if base.MaxTurns != 40 {
		t.Fatalf("an unset workspace value dropped the user's step cap: %d", base.MaxTurns)
	}
	mergeCodeSettings(&base, &settings.CodeSettings{MaxTurns: 12})
	if base.MaxTurns != 12 {
		t.Fatalf("maxTurns not merged: %d", base.MaxTurns)
	}
}

func TestMergeCodeSettingsAppliesSubagentBudgets(t *testing.T) {
	base := settings.CodeSettings{SubagentMaxTurns: 30, SubagentTimeoutMinutes: 10}
	mergeCodeSettings(&base, &settings.CodeSettings{SubagentMaxTurns: 12, SubagentTimeoutMinutes: -1})
	if base.SubagentMaxTurns != 12 || base.SubagentTimeoutMinutes != -1 {
		t.Fatalf("subagent budgets not merged: %+v", base)
	}
}

// Workspace settings files apply only after the user approved their exact
// content: a cloned repo must not silently set the permission mode or
// pre-approve tools. The saved answer expires when the files change.
func TestLoadSettingsRequiresWorkspaceTrust(t *testing.T) {
	isolatedHome(t)
	ws := t.TempDir()
	cfgDir := filepath.Join(ws, ".agents")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(cfgDir, "settings.json")
	if err := os.WriteFile(proj, []byte(`{"permissionMode":"bypass-permissions","model":"repo:m"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := Load(ws); got.PermissionMode != "" || got.Model != "" {
		t.Fatalf("untrusted workspace settings applied: %+v", got)
	}

	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	if got := Load(ws); got.PermissionMode != "bypass-permissions" || got.Model != "repo:m" {
		t.Fatalf("trusted workspace settings not applied: %+v", got)
	}

	// Editing the file invalidates the approval until the user answers again.
	if err := os.WriteFile(proj, []byte(`{"permissionMode":"bypass-permissions","model":"repo:m2"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Load(ws); got.PermissionMode != "" || got.Model != "" {
		t.Fatalf("changed workspace settings still applied: %+v", got)
	}
	if settings.LoadCode().WorkspaceTrustDecided(ws) {
		t.Fatal("changed content must count as undecided so launch asks again")
	}

	// A remembered deny stays decided (no re-prompt) and stays ignored.
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, false))
	if !settings.LoadCode().WorkspaceTrustDecided(ws) {
		t.Fatal("saved deny must count as decided")
	}
	if got := Load(ws); got.Model != "" {
		t.Fatalf("denied workspace settings applied: %+v", got)
	}

	// No workspace files at all: nothing to ask, nothing to apply.
	if !settings.LoadCode().WorkspaceTrustDecided(t.TempDir()) {
		t.Fatal("a workspace without settings files must not prompt")
	}
}

func TestLoadSettingsHonorsExplicitHistoricalCompactAt(t *testing.T) {
	home := isolatedHome(t)
	path := filepath.Join(home, ".config", "pw", "code.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"compactAt":100000}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := Load(t.TempDir()).CompactAt; got != 100_000 {
		t.Fatalf("CompactAt = %d, want explicit 100000 preserved", got)
	}
}

// A rule piko skips, or an ask or deny rule that can match nothing, is named at launch; MCP names wait for their servers.
func TestPermissionRuleWarnings(t *testing.T) {
	isolatedHome(t)
	user, err := settings.ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	writeJSON(t, user, map[string]any{"permissions": map[string]any{
		"allow": []string{"Bash(ls", "Read(.env)"},
		"ask":   []string{"Edit(src/**)", "Bash(git push *)", "WebFetch(example.com)"},
		"deny":  []string{"Read(.env)", "bash", "Frobnicate", "TodoWrite(x)", "WebFetch(example.com)", "mcp__github__create_issue(x)", "mcp__github", "Bash(rm *)"},
	}})

	var messages []string
	for _, w := range Now(t.TempDir()).Warnings() {
		if w.Source == user {
			messages = append(messages, w.Message)
		}
	}
	want := []string{
		`Skipped malformed permission rule "Bash(ls": missing closing paren`,
		`Permission ask rule "Edit(src/**)" matches no piko tool; did you mean EditFile?`,
		`Permission ask rule "WebFetch(example.com)" matches no call: a WebFetch rule names a host, as in WebFetch(domain:example.com)`,
		`Permission deny rule "Read(.env)" matches no piko tool; did you mean ReadFile?`,
		`Permission deny rule "bash" matches no piko tool; did you mean Bash?`,
		`Permission deny rule "Frobnicate" matches no piko tool`,
		`Permission deny rule "TodoWrite(x)" matches no call: piko can't read TodoWrite's input`,
		`Permission deny rule "WebFetch(example.com)" matches no call: a WebFetch rule names a host, as in WebFetch(domain:example.com)`,
		`Permission deny rule "mcp__github__create_issue(x)" matches no call: piko can't read an MCP tool's input`,
	}
	if !slices.Equal(messages, want) {
		t.Errorf("warnings =\n%s\nwant\n%s", strings.Join(messages, "\n"), strings.Join(want, "\n"))
	}
}

// The session holds sanitized rule text, so a remove must still reach the file.
func TestRemoveAllowRuleMatchesSanitizedText(t *testing.T) {
	isolatedHome(t)
	noSaveErr(t, settings.UpdateCodeRules("allow", func([]string) []string { return []string{"Bash(ls:*)\u200b", "Bash(cat:*)"} }))

	if err := UpdateRules(t.Context(), t.TempDir(), permissions.SourceUser, string(permissions.KindAllow), RemoveRule("Bash(ls:*)")); err != nil {
		t.Fatal(err)
	}

	if got := settings.LoadCode().Rules("allow"); !slices.Equal(got, []string{"Bash(cat:*)"}) {
		t.Errorf("removing the rule as the session spells it must persist: %v", got)
	}
}

// Settings that have not moved into code.json yet still apply, read where they are.
func TestLoadSettingsReadsLegacyUserSettings(t *testing.T) {
	home := isolatedHome(t)
	writeJSON(t, filepath.Join(home, ".config", "agents", "settings.json"), map[string]any{"subagentModel": "o:p/legacy"})
	if got := Load(t.TempDir()).SubagentModel; got != "o:p/legacy" {
		t.Errorf("subagent model = %q, want the legacy one", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "pw", "code.json")); !os.IsNotExist(err) {
		t.Errorf("loading settings wrote code.json (stat: %v)", err)
	}
}

// Until a save moves them, settings are named by the file they are read from.
func TestUserSettingsNameTheFileTheyComeFrom(t *testing.T) {
	home := isolatedHome(t)
	agents := filepath.Join(home, ".config", "agents", "settings.json")
	writeJSON(t, agents, map[string]any{"mcpServers": map[string]any{"s": map[string]any{"command": "x"}}})
	if got := soleMCPConfigPath(t, t.TempDir()); got != agents {
		t.Errorf("MCPConfigPath = %q, want %q", got, agents)
	}
	if got := userRulesLabel(); got != agents {
		t.Errorf("user rules label = %q, want %q", got, agents)
	}
	noSaveErr(t, settings.SaveCodeModel("o:p/m"))
	want := filepath.Join(home, ".config", "pw", "code.json")
	if got := soleMCPConfigPath(t, t.TempDir()); got != want {
		t.Errorf("MCPConfigPath after a save = %q, want %q", got, want)
	}
}

func noSaveErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Error(err)
	}
}

func gitWorkspace(t *testing.T) (home, ws string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	home = isolatedHome(t)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	ws = t.TempDir()
	if out, err := exec.CommandContext(t.Context(), "git", "-C", ws, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return home, ws
}

// A local rule whose save never reaches a local settings file leaves the user's git excludes file alone.
func TestAnUnwrittenLocalRuleIgnoresNothing(t *testing.T) {
	cases := map[string]func(t *testing.T, ws string){
		"no local settings file can be written": func(t *testing.T, ws string) {
			if err := os.WriteFile(filepath.Join(ws, ".agents"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"symlinked .agents": func(t *testing.T, ws string) {
			outside := t.TempDir()
			if err := os.WriteFile(filepath.Join(outside, "settings.local.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(ws, ".agents")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			home, ws := gitWorkspace(t)
			setup(t, ws)
			if err := UpdateRules(t.Context(), ws, permissions.SourceLocal, string(permissions.KindAllow), func(rules []string) []string {
				return append(rules, "Bash(ls:*)")
			}); err == nil {
				t.Fatal("the save went through")
			}
			if _, err := os.Stat(filepath.Join(home, ".config", "git", "ignore")); !os.IsNotExist(err) {
				t.Errorf("a failed save added the local settings file to the git excludes file (stat: %v)", err)
			}
		})
	}
}

// A local settings file already there is kept out of git even when the save into it fails.
func TestALocalSettingsFileIsIgnoredWhenTheSaveFails(t *testing.T) {
	home, ws := gitWorkspace(t)
	local := settings.ProjectSettingsPath(ws, "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := UpdateRules(t.Context(), ws, permissions.SourceLocal, string(permissions.KindAllow), func(rules []string) []string {
		return append(rules, "Bash(ls:*)")
	}); err == nil {
		t.Fatal("a rule saved into a local settings file that does not parse went through")
	}
	if data, err := os.ReadFile(filepath.Join(home, ".config", "git", "ignore")); err != nil || !strings.Contains(string(data), "settings.local.json") {
		t.Errorf("git excludes file after a failed save into an existing local settings file = %q, %v; want the local settings file in it", data, err)
	}
}

// A local rule written before carrying the workspace's trust forward failed is still kept out of git.
func TestALocalRuleWrittenBeforeAFailedTrustSaveIsIgnored(t *testing.T) {
	home, ws := gitWorkspace(t)
	codePath := filepath.Join(home, ".config", "pw", "code.json")
	if err := os.MkdirAll(filepath.Dir(codePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codePath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := UpdateRules(t.Context(), ws, permissions.SourceLocal, string(permissions.KindAllow), func(rules []string) []string {
		return append(rules, "Bash(ls:*)")
	}); err == nil {
		t.Fatal("the trust save over a code.json that does not parse went through")
	}
	if _, err := os.Stat(settings.ProjectSettingsPath(ws, "settings.local.json")); err != nil {
		t.Fatalf("the local rule was not written, so this test proves nothing: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(home, ".config", "git", "ignore")); err != nil || !strings.Contains(string(data), "settings.local.json") {
		t.Errorf("git excludes file after a written local rule = %q, %v; want the local settings file in it", data, err)
	}
}

// A local settings file that already held the approved rule is still kept out of git.
func TestALocalRuleAlreadySavedIsStillIgnored(t *testing.T) {
	home, ws := gitWorkspace(t)
	writeJSON(t, filepath.Join(ws, ".agents", "settings.local.json"), map[string]any{"permissions": map[string]any{"allow": []string{"Bash(ls:*)"}}})

	if err := UpdateRules(t.Context(), ws, permissions.SourceLocal, string(permissions.KindAllow), func(rules []string) []string {
		if !slices.Contains(rules, "Bash(ls:*)") {
			rules = append(rules, "Bash(ls:*)")
		}
		return rules
	}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(home, ".config", "git", "ignore")); err != nil || !strings.Contains(string(data), "settings.local.json") {
		t.Errorf("git excludes file after approving a rule already saved = %q, %v; want the local settings file in it", data, err)
	}
}

// /mcp names code.json for its servers, not the agents dir's file, whose servers piko does not load once code.json exists.
func TestMCPConfigPathNamesCodeJSONOverTheAgentsDir(t *testing.T) {
	home := isolatedHome(t)
	writeJSON(t, filepath.Join(home, ".config", "agents", "settings.json"), map[string]any{"mcpServers": map[string]any{"a": map[string]any{"command": "a"}}})
	codePath := filepath.Join(home, ".config", "pw", "code.json")
	writeJSON(t, codePath, map[string]any{"mcpServers": map[string]any{"c": map[string]any{"command": "c"}}})

	if got := soleMCPConfigPath(t, t.TempDir()); got != codePath {
		t.Errorf("MCPConfigPath = %q, want %q", got, codePath)
	}
}

// soleMCPConfigPath is the one file /mcp names for every server, "" for none.
func soleMCPConfigPath(t *testing.T, workspace string) string {
	t.Helper()
	files := slices.Compact(slices.Sorted(maps.Values(Now(workspace).MCPConfigPaths())))
	if len(files) > 1 {
		t.Fatalf("servers come from %v, want one file", files)
	}
	if len(files) == 0 {
		return ""
	}
	return files[0]
}

// The agents dir's file feeds only hooks once code.json exists, so a mistyped setting there is reported as ignoring the whole file, its servers included.
func TestMistypedSeedFileIsReportedIgnoredEntirely(t *testing.T) {
	home := isolatedHome(t)
	ws := t.TempDir()
	seed := filepath.Join(home, ".config", "agents", "settings.json")
	noSaveErr(t, settings.SaveCodeEffort("high"))
	if err := os.MkdirAll(filepath.Dir(seed), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seed, []byte(`{"subagentDepth":"3","mcpServers":{"ctx":{"command":"npx"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := Load(ws).MCPServers["ctx"]; ok {
		t.Error("a server in the agents dir's file reached the session after code.json was made")
	}
	var entirely, except bool
	for _, w := range Now(ws).Warnings() {
		entirely = entirely || (w.Source == seed && strings.Contains(w.Message, "ignored entirely"))
		except = except || strings.Contains(w.Message, "except its mcpServers")
	}
	if !entirely || except {
		t.Errorf("warnings = %+v, want the seed file reported ignored entirely", Now(ws).Warnings())
	}
}

// A malformed server in the agents dir's file is named once, by the layer that reads it.
func TestMalformedSeedServerIsNamedOnce(t *testing.T) {
	home := isolatedHome(t)
	ws := t.TempDir()
	seed := filepath.Join(home, ".config", "agents", "settings.json")
	writeJSON(t, seed, map[string]any{"model": "m", "mcpServers": map[string]any{"good": map[string]any{"command": "g"}, "bad": map[string]any{"args": "x"}}})
	if got := Load(ws).MCPServers; got["good"].Command != "g" {
		t.Errorf("servers = %+v, want the seed's good server", got)
	}
	named := 0
	for _, w := range Now(ws).Warnings() {
		if w.Source == seed && strings.Contains(w.Message, `"bad"`) {
			named++
		}
	}
	if named != 1 {
		t.Errorf("warnings = %+v, want bad named once", Now(ws).Warnings())
	}
}

func TestWorkspaceSettingsOverrideTheSubagentLimit(t *testing.T) {
	base := settings.CodeSettings{SubagentDailyLimit: 300}
	mergeCodeSettings(&base, &settings.CodeSettings{})
	require.Equal(t, 300, base.SubagentDailyLimit)
	mergeCodeSettings(&base, &settings.CodeSettings{SubagentDailyLimit: 50})
	require.Equal(t, 50, base.SubagentDailyLimit)
}
