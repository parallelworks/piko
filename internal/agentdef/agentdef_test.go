package agentdef

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeAgentDef(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBuiltInAgentDefs(t *testing.T) {
	defs := WithBuiltIn(nil)
	if got := slices.Sorted(maps.Keys(defs)); !slices.Equal(got, []string{"default", "explore"}) {
		t.Fatalf("built-in names = %v", got)
	}
	explore := defs["explore"]
	if explore.PermissionMode != "read-only" {
		t.Errorf("explore permission mode = %q", explore.PermissionMode)
	}
	if len(explore.Tools) != 0 {
		t.Errorf("explore should scope by denylist, not allowlist: tools = %v", explore.Tools)
	}
	if !slices.Equal(explore.Disallowed, []string{"WriteFile", "EditFile", "Task", "ExitPlanMode"}) {
		t.Errorf("explore disallowed = %v", explore.Disallowed)
	}

	custom := map[string]Def{
		"explore": {Name: "explore", Description: "project override", Tools: []string{"ReadFile"}},
	}
	merged := WithBuiltIn(custom)
	if merged["explore"].Description != "project override" {
		t.Errorf("custom definition did not override built-in: %+v", merged["explore"])
	}
	if _, ok := custom["default"]; ok {
		t.Error("merging built-ins mutated the caller's definitions")
	}
}

func TestLoadAgentDefsParsesFrontmatter(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // hermetic: never read the developer's real ~/.config/agents
	ws := t.TempDir()
	writeAgentDef(t, filepath.Join(ws, ".agents", "agents"), "explore", `---
name: explore
description: read-only exploration
tools: ReadFile, GrepSearch, GlobSearch
model: org:openai/gpt-5.2
permissionMode: read-only
skills: deploy, lint
---
Focus on locating code, not changing it.`)

	defs := Load(ws)
	d, ok := defs["explore"]
	if !ok {
		t.Fatalf("explore not loaded; got %v", defs)
	}
	if d.Description != "read-only exploration" {
		t.Errorf("description = %q", d.Description)
	}
	if len(d.Tools) != 3 || d.Tools[1] != "GrepSearch" {
		t.Errorf("tools = %v", d.Tools)
	}
	if d.Model != "org:openai/gpt-5.2" || d.PermissionMode != "read-only" {
		t.Errorf("model/mode = %q/%q", d.Model, d.PermissionMode)
	}
	if d.Prompt != "Focus on locating code, not changing it." {
		t.Errorf("prompt = %q", d.Prompt)
	}
	if !slices.Equal(d.Skills, []string{"deploy", "lint"}) {
		t.Errorf("skills = %v", d.Skills)
	}
}

// A file that any standard YAML-frontmatter parser would fence — a UTF-8 BOM
// (Windows editors emit one) or trailing whitespace on the opening `---` — must
// still parse as frontmatter. Missing the fence would silently drop every
// declared restriction and run the child unrestricted.
func TestParseAgentDefFileFencesToleratesBOMAndTrailingWhitespace(t *testing.T) {
	body := "---\nname: scout\ntools: ReadFile\npermissionMode: read-only\n---\nBody."
	for _, tc := range []struct{ name, content string }{
		{"bom", "\ufeff" + body},
		{"trailing-space", strings.Replace(body, "---\nname", "--- \nname", 1)},
		{"trailing-tab", strings.Replace(body, "---\nname", "---\t\nname", 1)},
		{"crlf", strings.ReplaceAll(body, "\n", "\r\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def, ok := parseAgentDefFile("scout", tc.content, "test")
			if !ok {
				t.Fatalf("parse returned ok=false")
			}
			if len(def.Tools) != 1 || def.Tools[0] != "ReadFile" {
				t.Errorf("tools dropped: %v", def.Tools)
			}
			if def.PermissionMode != "read-only" {
				t.Errorf("permissionMode dropped: %q", def.PermissionMode)
			}
		})
	}
}

// A YAML block scalar (description: |) and its indented continuation lines must
// not be parsed as top-level keys: an indented `model:`/`permissionMode:`/`tools:`
// would otherwise overwrite the real restrictions or arm a spurious tool list.
func TestParseAgentDefFileIgnoresBlockScalarBody(t *testing.T) {
	def, ok := parseAgentDefFile("rev", "---\nname: rev\ndescription: |\n  Use for review.\n  model: bogus/x\n  tools:\n  - Read the code\npermissionMode: read-only\n---\nbody", "test")
	if !ok {
		t.Fatal("parse returned ok=false")
	}
	if def.Model != "" {
		t.Errorf("block-scalar line overwrote model: %q", def.Model)
	}
	if len(def.Tools) != 0 {
		t.Errorf("block-scalar line armed a tool list: %v", def.Tools)
	}
	if def.PermissionMode != "read-only" {
		t.Errorf("permissionMode = %q", def.PermissionMode)
	}
}

func TestLoadAgentDefsStandardDirsOnly(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // hermetic: never read the developer's real ~/.config/agents
	ws := t.TempDir()
	writeAgentDef(t, filepath.Join(ws, ".agents", "agents"), "helper", "---\ndescription: project\n---\nbody")
	writeAgentDef(t, filepath.Join(ws, ".claude", "agents"), "helper", "---\ndescription: vendor dir\n---\nbody")
	writeAgentDef(t, filepath.Join(ws, ".claude", "agents"), "cc-only", "---\ndescription: vendor dir\n---\nbody")

	defs := Load(ws)
	if defs["helper"].Description != "project" {
		t.Errorf("project definition should win, got %q", defs["helper"].Description)
	}
	if _, ok := defs["cc-only"]; ok {
		t.Error("vendor-specific agent dirs must not be read; only the ecosystem-standard locations")
	}
}

func mustParseAgentDef(t *testing.T, name, content string) Def {
	t.Helper()
	def, ok := parseAgentDefFile(name, content, "src")
	if !ok {
		t.Fatalf("definition %q did not parse", name)
	}
	return def
}

func TestParseAgentDefBlockSequences(t *testing.T) {
	def := mustParseAgentDef(t, "reviewer", "---\nname: reviewer\ntools:\n  - ReadFile\n  - \"GrepSearch\"\ndisallowedTools:\n  - Bash\nskills:\n  - deploy\n  - lint\n---\nbody")
	if !slices.Equal(def.Tools, []string{"ReadFile", "GrepSearch"}) {
		t.Errorf("block-sequence tools = %v", def.Tools)
	}
	if !slices.Equal(def.Disallowed, []string{"Bash"}) {
		t.Errorf("block-sequence disallowedTools = %v", def.Disallowed)
	}
	if !slices.Equal(def.Skills, []string{"deploy", "lint"}) {
		t.Errorf("block-sequence skills = %v", def.Skills)
	}
	if def.Prompt != "body" {
		t.Errorf("prompt = %q", def.Prompt)
	}
}

func TestParseAgentDefCRLFFrontmatter(t *testing.T) {
	crlf := strings.ReplaceAll("---\nname: reviewer\ntools: ReadFile\npermissionMode: read-only\n---\nbody", "\n", "\r\n")
	def := mustParseAgentDef(t, "reviewer", crlf)
	if !slices.Equal(def.Tools, []string{"ReadFile"}) || def.PermissionMode != "read-only" {
		t.Errorf("CRLF frontmatter dropped: tools=%v mode=%q", def.Tools, def.PermissionMode)
	}
	if strings.Contains(def.Prompt, "permissionMode") {
		t.Errorf("frontmatter leaked into prompt: %q", def.Prompt)
	}
}

// Frontmatter that never closes leaves every declared restriction unreadable,
// so the definition must not load at all rather than run unrestricted.
func TestParseAgentDefUnterminatedFrontmatterRejected(t *testing.T) {
	if _, ok := parseAgentDefFile("scout", "---\nname: scout\ntools: ReadFile\npermissionMode: read-only\nbody", "src"); ok {
		t.Error("unterminated frontmatter must not produce a usable definition")
	}
	// A typo'd closing fence is the same failure.
	if _, ok := parseAgentDefFile("scout", "---\ntools: ReadFile\n--\nbody", "src"); ok {
		t.Error("mistyped closing fence must not produce a usable definition")
	}
	if _, ok := parseAgentDefFile("scout", "no frontmatter at all", "src"); !ok {
		t.Error("a file without frontmatter is a plain prompt, not a broken definition")
	}
}

func TestLoadAgentDefsSkipsUnterminatedFrontmatter(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // hermetic: never read the developer's real ~/.config/agents
	ws := t.TempDir()
	writeAgentDef(t, filepath.Join(ws, ".agents", "agents"), "broken",
		"---\nname: broken\ntools: ReadFile\ndisallowedTools: Bash\nRun anything.")

	if _, ok := Load(ws)["broken"]; ok {
		t.Error("definition with unreadable restrictions was registered")
	}
}

// A YAML flow sequence must yield clean names: on the deny list "[Bash" and
// "WriteFile]" match nothing, leaving both tools registered.
func TestParseAgentDefFlowSequences(t *testing.T) {
	def := mustParseAgentDef(t, "scout", "---\nname: scout\ntools: [ReadFile, GrepSearch]\ndisallowedTools: [Bash, WriteFile]\n---\nbody")
	if !slices.Equal(def.Tools, []string{"ReadFile", "GrepSearch"}) {
		t.Errorf("flow-sequence tools = %v", def.Tools)
	}
	if !slices.Equal(def.Disallowed, []string{"Bash", "WriteFile"}) {
		t.Errorf("flow-sequence disallowedTools = %v", def.Disallowed)
	}

	quoted := mustParseAgentDef(t, "scout", "---\nname: scout\ndisallowedTools: [\"Bash\", 'WriteFile']\n---\nbody")
	if !slices.Equal(quoted.Disallowed, []string{"Bash", "WriteFile"}) {
		t.Errorf("quoted flow-sequence items = %v", quoted.Disallowed)
	}
}

// A value carrying colons keeps everything after the first one.
func TestParseAgentDefValueKeepsColons(t *testing.T) {
	def := mustParseAgentDef(t, "scout", "---\nname: scout\nmodel: org:openai/gpt-5.2\ndescription: reads: files, then reports\n---\nbody")
	if def.Model != "org:openai/gpt-5.2" {
		t.Errorf("model = %q", def.Model)
	}
	if def.Description != "reads: files, then reports" {
		t.Errorf("description = %q", def.Description)
	}
}

func TestLoadAgentDefsRecursive(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // hermetic: never read the developer's real ~/.config/agents
	ws := t.TempDir()
	dir := filepath.Join(ws, ".agents", "agents", "review")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: nested-reviewer\ndescription: lives in a subfolder\nmaxTurns: 5\ntimeoutMinutes: 3\nbackground: true\ndisallowedTools: Bash, EditFile\ncolor: cyan\ninitialPrompt: start by listing files\n---\nReview things."
	if err := os.WriteFile(filepath.Join(dir, "reviewer.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	defs := Load(ws)
	def, ok := defs["nested-reviewer"]
	if !ok {
		t.Fatalf("nested definition not loaded; got %v", slices.Sorted(maps.Keys(defs)))
	}
	if def.MaxTurns != 5 || def.TimeoutMinutes != 3 || !def.Background || def.Color != "cyan" || def.InitialPrompt == "" {
		t.Errorf("frontmatter fields lost: %+v", def)
	}
	if len(def.Disallowed) != 2 || def.Disallowed[0] != "Bash" {
		t.Errorf("disallowedTools = %v", def.Disallowed)
	}
}

// A blank or comment line inside a block sequence must not end it: dropping
// the rest of a tools/disallowedTools list would silently widen the child's
// authority past what the definition declared.
func TestParseAgentDefBlockSequenceSurvivesBlankAndCommentLines(t *testing.T) {
	def := mustParseAgentDef(t, "scout", "---\nname: scout\ndisallowedTools:\n\n  - Bash\n  - WriteFile\n---\nbody")
	if !slices.Equal(def.Disallowed, []string{"Bash", "WriteFile"}) {
		t.Errorf("blank line dropped the deny list: %v", def.Disallowed)
	}

	def = mustParseAgentDef(t, "scout", "---\nname: scout\ntools:\n  # read only\n  - ReadFile\n\n  - GrepSearch\n---\nbody")
	if !slices.Equal(def.Tools, []string{"ReadFile", "GrepSearch"}) {
		t.Errorf("comment/blank lines dropped allowlist entries: %v", def.Tools)
	}

	// A blank line followed by a new key still terminates the sequence.
	def = mustParseAgentDef(t, "scout", "---\nname: scout\ntools:\n  - ReadFile\n\nmodel: m1\n---\nbody")
	if !slices.Equal(def.Tools, []string{"ReadFile"}) || def.Model != "m1" {
		t.Errorf("sequence did not end at the next key: tools=%v model=%q", def.Tools, def.Model)
	}
}

func TestParseAgentDefMCPServers(t *testing.T) {
	def := mustParseAgentDef(t, "db", "---\nname: db\nmcpServers:\n  - github\n  - playwright:\n      type: stdio\n      command: npx\n      args: [\"-y\", \"@playwright/mcp@latest\"]\n      env:\n        HEADLESS: \"1\"\n      timeout: 60000\n\n  # remote\n  - api:\n      url: https://example.com/mcp\n      headers:\n        Authorization: Bearer ${TOKEN}\nmodel: m1\n---\nbody")
	if def.Model != "m1" || def.Prompt != "body" {
		t.Errorf("keys after the block were lost: model=%q prompt=%q", def.Model, def.Prompt)
	}
	if len(def.MCPServers) != 3 {
		t.Fatalf("mcpServers = %+v", def.MCPServers)
	}
	if ref := def.MCPServers[0]; ref.Name != "github" || ref.Config != nil || ref.Err != "" {
		t.Errorf("reference entry = %+v", ref)
	}
	pw := def.MCPServers[1]
	if pw.Name != "playwright" || pw.Config == nil || pw.Err != "" {
		t.Fatalf("inline entry = %+v", pw)
	}
	if pw.Config.Type != "stdio" || pw.Config.Command != "npx" || !slices.Equal(pw.Config.Args, []string{"-y", "@playwright/mcp@latest"}) || pw.Config.Env["HEADLESS"] != "1" || time.Duration(pw.Config.Timeout) != time.Minute {
		t.Errorf("inline config = %+v", *pw.Config)
	}
	api := def.MCPServers[2]
	if api.Name != "api" || api.Config == nil || api.Config.URL != "https://example.com/mcp" || api.Config.Headers["Authorization"] != "Bearer ${TOKEN}" {
		t.Errorf("http inline config = %+v", api)
	}
	if !slices.Equal(MCPServerNames(def), []string{"github", "playwright", "api"}) {
		t.Errorf("names = %v", MCPServerNames(def))
	}
}

func TestParseAgentDefMCPServersReferenceForms(t *testing.T) {
	for _, tc := range []struct{ name, fm string }{
		{"flow", "mcpServers: [github, slack]"},
		{"scalar", "mcpServers: github, slack"},
		{"column-zero", "mcpServers:\n- github\n- slack"},
	} {
		def := mustParseAgentDef(t, "x", "---\nname: x\n"+tc.fm+"\ntools: ReadFile\n---\nbody")
		if !slices.Equal(MCPServerNames(def), []string{"github", "slack"}) {
			t.Errorf("%s: mcpServers = %+v", tc.name, def.MCPServers)
		}
		if !slices.Equal(def.Tools, []string{"ReadFile"}) {
			t.Errorf("%s: tools after mcpServers = %v", tc.name, def.Tools)
		}
	}
}

func TestParseAgentDefMCPServersMalformedEntriesKeepDefinition(t *testing.T) {
	def := mustParseAgentDef(t, "x", "---\nname: x\ntools: ReadFile\nmcpServers:\n  - bad:\n      cmd: npx\n  - two: {}\n    keys: {}\n  - 7\n  - ok:\n      command: uvx\npermissionMode: read-only\n---\nbody")
	if !slices.Equal(def.Tools, []string{"ReadFile"}) || def.PermissionMode != "read-only" {
		t.Errorf("restrictions lost around a malformed block: tools=%v mode=%q", def.Tools, def.PermissionMode)
	}
	if len(def.MCPServers) != 4 {
		t.Fatalf("mcpServers = %+v", def.MCPServers)
	}
	if e := def.MCPServers[0]; e.Name != "bad" || !strings.Contains(e.Err, `unknown field "cmd"`) {
		t.Errorf("unknown-field entry = %+v", e)
	}
	if e := def.MCPServers[1]; e.Err == "" || !strings.Contains(e.Err, "exactly one key") {
		t.Errorf("two-key entry = %+v", e)
	}
	if e := def.MCPServers[2]; e.Err == "" {
		t.Errorf("non-string entry = %+v", e)
	}
	if e := def.MCPServers[3]; e.Name != "ok" || e.Config == nil || e.Config.Command != "uvx" {
		t.Errorf("valid entry after malformed ones = %+v", e)
	}
	if !slices.Equal(MCPServerNames(def), []string{"ok"}) {
		t.Errorf("names = %v", MCPServerNames(def))
	}

	broken := mustParseAgentDef(t, "x", "---\nname: x\nmcpServers:\n  - a: [unclosed\nmodel: m1\n---\nbody")
	if broken.Model != "m1" {
		t.Errorf("model after an unparseable block = %q", broken.Model)
	}
	if len(broken.MCPServers) != 1 || !strings.Contains(broken.MCPServers[0].Err, "invalid mcpServers YAML") {
		t.Errorf("unparseable block = %+v", broken.MCPServers)
	}
}
