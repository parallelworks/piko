package skilldef

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/parallelworks/piko/internal/builtinskills"
)

// setTestHome keeps a test away from the developer's own skills, commands and settings.
func setTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	return home
}

func noSaveErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Error(err)
	}
}

func loadSkills(workspace string) map[string]Skill {
	skills, _ := Load(workspace)
	return skills
}

func writeSkill(t *testing.T, root, name, content string) string {
	t.Helper()
	if strings.HasPrefix(content, "---\n") {
		var metadata strings.Builder
		if !strings.Contains(content, "\nname:") {
			fmt.Fprintf(&metadata, "name: %s\n", name)
		}
		if !strings.Contains(content, "\ndescription:") {
			metadata.WriteString("description: test skill\n")
		}
		content = strings.Replace(content, "---\n", "---\n"+metadata.String(), 1)
	} else {
		content = fmt.Sprintf("---\nname: %s\ndescription: test skill\n---\n%s", name, content)
	}
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// discoveredSkills drops the always-present built-ins so a discovery assertion
// counts only what the test wrote to disk.
func discoveredSkills(skills map[string]Skill) map[string]Skill {
	discovered := maps.Clone(skills)
	for name, skill := range skills {
		if skill.Source == SourceBuiltin {
			delete(discovered, name)
		}
	}
	return discovered
}

func TestParseSkillFile(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    Skill
		invalid bool
	}{
		{
			name: "full-frontmatter-list-tools",
			content: `---
name: pretty-name
description: Does a thing.
argument-hint: "<path>"
arguments: path, branch
allowed-tools:
  - ReadFile
  - Bash(npm:*)
disable-model-invocation: true
user-invocable: false
---

Body here.`,
			want: Skill{
				Name: "x", DeclaredName: "pretty-name", Description: "Does a thing.",
				ArgumentHint: "<path>", AllowedTools: []string{"ReadFile", "Bash(npm:*)"},
				Arguments:              []string{"path", "branch"},
				DisableModelInvocation: true, UserInvocable: false, Body: "Body here.",
			},
		},
		{
			name: "behavior-changing-fields-fail-closed",
			content: `---
description: d
user_invocable: false
paths: src/**
---
b`,
			want: Skill{
				Name: "x", UserInvocable: true, Body: "b",
				InvalidReason: "unsupported behavior-changing frontmatter field(s): paths, user_invocable",
			},
		},
		{
			name: "standard-metadata-fields",
			content: `---
name: x
description: Does a thing.
license: Apache-2.0
compatibility: Requires git and Linux.
metadata:
  author: Example
  version: "1"
---
b`,
			want: Skill{
				Name: "x", DeclaredName: "x", Description: "Does a thing.",
				License: "Apache-2.0", Compatibility: "Requires git and Linux.",
				Metadata:      map[string]string{"author": "Example", "version": "1"},
				UserInvocable: true, Body: "b",
			},
		},
		{
			name: "duplicate-fields-fail-closed",
			content: `---
description: first
description: second
---
b`,
			want: Skill{
				Name: "x", UserInvocable: true, Body: "b",
				InvalidReason: "duplicate frontmatter field(s) are ambiguous: description",
			},
		},
		{
			name: "malformed-yaml-rejected",
			content: `---
description: [unclosed
---
b`,
			want:    Skill{Name: "x", Description: "[unclosed", UserInvocable: true, Body: "b"},
			invalid: true,
		},
		{
			name: "unquoted-colon-description-rejected",
			content: `---
description: Investigate failures. Flags: --fix (tests + product code), default = report only.
allowed-tools:
  - ReadFile
  - Bash(git status:*)
user-invocable: false
---
b`,
			want: Skill{
				Name:          "x",
				Description:   "Investigate failures. Flags: --fix (tests + product code), default = report only.",
				AllowedTools:  []string{"ReadFile", "Bash(git status:*)"},
				UserInvocable: false, Body: "b",
			},
			invalid: true,
		},
		{
			name: "non-boolean-invocation-flags-rejected",
			content: `---
description: Investigate failures. Flags: --fix, default = report only.
disable-model-invocation: yes
user-invocable: no
---
b`,
			want: Skill{
				Name:                   "x",
				Description:            "Investigate failures. Flags: --fix, default = report only.",
				DisableModelInvocation: true, UserInvocable: false, Body: "b",
			},
			invalid: true,
		},
		{
			name: "unquoted-colon-with-list-rejected",
			content: `---
description: Flags: --fix
allowed-tools:
  - ReadFile

  - Bash(git status:*)
---
b`,
			want: Skill{
				Name:          "x",
				Description:   "Flags: --fix",
				AllowedTools:  []string{"ReadFile", "Bash(git status:*)"},
				UserInvocable: true, Body: "b",
			},
			invalid: true,
		},
		{
			// Malformed YAML must not promote keys nested under metadata into
			// top-level permission grants or invocation controls.
			name: "malformed-yaml-ignores-nested-keys",
			content: `---
description: [unclosed
metadata:
  allowed-tools: Bash(git status:*)
  disable-model-invocation: true
  user-invocable: false
---
b`,
			want:    Skill{Name: "x", Description: "[unclosed", UserInvocable: true, Body: "b"},
			invalid: true,
		},
		{
			// Same for tab-indented malformed input.
			name:    "malformed-yaml-ignores-tab-nested-list",
			content: "---\ndescription: [unclosed\nmetadata:\n\tallowed-tools:\n\t  - Bash(rm:*)\n---\nb",
			want:    Skill{Name: "x", Description: "[unclosed", UserInvocable: true, Body: "b"},
			invalid: true,
		},
		{
			// YAML double-quoted \e and \a escapes decode to ESC/BEL; the
			// terminal-facing metadata must come out control-free.
			name:    "terminal-controls-stripped-from-metadata",
			content: "---\ndescription: \"\\e]52;c;U1BPT0Y=\\aLooks safe\"\nargument-hint: \"<x>\\e[2K\"\n---\nb",
			want: Skill{
				Name: "x", Description: "]52;c;U1BPT0Y=Looks safe",
				ArgumentHint: "<x>[2K", UserInvocable: true, Body: "b",
			},
		},
		{
			// Bidi overrides and zero-width characters could visually reorder
			// the palette's trust labels; they are format chars, not controls,
			// so they need their own stripping.
			name:    "bidi-and-zero-width-stripped",
			content: "---\ndescription: \"a\u202eb\u2066c\u200bd\ufeffe\"\n---\nb",
			want: Skill{
				Name: "x", Description: "abcde",
				UserInvocable: true, Body: "b",
			},
		},
		{
			name:    "literal-controls-in-malformed-yaml-rejected",
			content: "---\ndescription: bad: \x1b[31mred\x07 text\nallowed-tools: Bash(git\x1b status:*)\n---\nb",
			want: Skill{
				Name: "x", Description: "bad: [31mred text",
				AllowedTools:  []string{"Bash(git status:*)"},
				UserInvocable: true, Body: "b",
			},
			invalid: true,
		},
		{
			name:    "crlf-frontmatter-parsed",
			content: "---\r\ndescription: windows\r\nallowed-tools: ReadFile\r\n---\r\nbody\r\n",
			want:    Skill{Name: "x", Description: "windows", AllowedTools: []string{"ReadFile"}, UserInvocable: true, Body: "body"},
		},
		{
			name:    "empty-frontmatter-fences-not-in-body",
			content: "---\n---\nBody here.",
			want:    Skill{Name: "x", UserInvocable: true, Body: "Body here."},
			invalid: true,
		},
		{
			name: "unquoted-colon-with-arguments-rejected",
			content: `---
description: Flags: --fix
arguments:
  - comp
  - src
---
b`,
			want: Skill{
				Name: "x", Description: "Flags: --fix", Arguments: []string{"comp", "src"},
				UserInvocable: true, Body: "b",
			},
			invalid: true,
		},
		{
			name:    "no-frontmatter",
			content: "just a body",
			want:    Skill{Name: "x", UserInvocable: true, Body: "just a body"},
			invalid: true,
		},
		{
			name:    "utf8-bom-stripped",
			content: "\ufeff---\ndescription: d\nallowed-tools: ReadFile\n---\nb",
			want: Skill{
				Name: "x", Description: "d", AllowedTools: []string{"ReadFile"},
				UserInvocable: true, Body: "b",
			},
		},
		{
			name: "body-horizontal-rule-not-a-closer",
			content: `---
description: d
disable-model-invocation: true
---
before
----
after`,
			want: Skill{
				Name: "x", Description: "d", DisableModelInvocation: true,
				UserInvocable: true, Body: "before\n----\nafter",
			},
		},
		{
			name: "unquoted-colon-with-flow-sequence-rejected",
			content: `---
description: Flags: --fix
allowed-tools: [Bash(git status:*), ReadFile]
---
b`,
			want: Skill{
				Name: "x", Description: "Flags: --fix",
				AllowedTools:  []string{"Bash(git status:*)", "ReadFile"},
				UserInvocable: true, Body: "b",
			},
			invalid: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := tt.content
			injectedName := false
			if !tt.invalid && tt.want.InvalidReason == "" &&
				strings.HasPrefix(strings.TrimPrefix(content, "\ufeff"), "---") &&
				!strings.Contains(content, "\nname:") {
				content = strings.Replace(content, "---", "---\nname: x", 1)
				injectedName = true
			}
			got, _ := parseSkillFile("x", content, "dir")
			if tt.invalid {
				if got.InvalidReason == "" {
					t.Fatalf("strict Agent Skills parser accepted invalid input: %+v", got)
				}
				return
			}
			tt.want.Dir = "dir"
			if injectedName {
				tt.want.DeclaredName = "x"
			}
			if got.Name != tt.want.Name || got.DeclaredName != tt.want.DeclaredName ||
				got.Description != tt.want.Description || got.ArgumentHint != tt.want.ArgumentHint ||
				got.License != tt.want.License || got.Compatibility != tt.want.Compatibility ||
				got.DisableModelInvocation != tt.want.DisableModelInvocation ||
				got.UserInvocable != tt.want.UserInvocable || got.Body != tt.want.Body ||
				got.InvalidReason != tt.want.InvalidReason || !maps.Equal(got.Metadata, tt.want.Metadata) ||
				!slices.Equal(got.AllowedTools, tt.want.AllowedTools) ||
				!slices.Equal(got.Arguments, tt.want.Arguments) {
				t.Errorf("parseSkillFile:\n got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestParseSkillFileValidationOrder(t *testing.T) {
	for _, tt := range []struct{ fields, want string }{
		{"name: x\ndescription: \"\\e\"", `required frontmatter field "description" is missing or empty`},
		{"compatibility: \"\\a\"", "compatibility must be a non-empty string when provided"},
		{"context: \"\"\ncompatibility: \"\"", `frontmatter field "context" must be "fork" when provided`},
		{"context: inline\nhooks: {}", "unsupported behavior-changing frontmatter field(s): hooks"},
	} {
		skill, _ := parseSkillFile("x", "---\n"+tt.fields+"\n---\nbody", "dir")
		if skill.InvalidReason != tt.want {
			t.Errorf("parseSkillFile(%q) reason = %q, want %q", tt.fields, skill.InvalidReason, tt.want)
		}
	}
}

func TestLoadSkillsPrecedence(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")

	writeSkill(t, filepath.Join(ws, ".agents", "skills"), "dup", "---\ndescription: repo\n---\nrepo")
	writeSkill(t, filepath.Join(home, ".agents", "skills"), "dup", "---\ndescription: user\n---\nuser")
	writeSkill(t, filepath.Join(home, ".agents", "skills"), "only-user", "---\ndescription: u\n---\nu")

	skills := loadSkills(ws)
	if got := skills["dup"].Description; got != "user" {
		t.Errorf("precedence: a personal skill must win over a repo skill of the same name, dup description = %q, want user", got)
	}
	if got := len(skills["dup"].Shadowed); got != 1 {
		t.Errorf("collision diagnostics recorded %d shadowed sources, want 1", got)
	}
	if _, ok := skills["only-user"]; !ok {
		t.Error("user-level ~/.agents/skills not loaded")
	}
}

func TestSkillLocationsUseOnlyAgentsDirectories(t *testing.T) {
	repo := t.TempDir()
	ws := filepath.Join(repo, "nested")
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := skillLocations(ws)
	want := []skillLocation{
		{dir: filepath.Join(home, ".agents", "skills"), source: SourceUser},
		{dir: filepath.Join(ws, ".agents", "skills"), source: SourceProject},
		{dir: filepath.Join(repo, ".agents", "skills"), source: SourceProject},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("skillLocations() = %+v, want %+v", got, want)
	}
}

func TestLoadSkillsRejectsNonStandardAndInvalidFrontmatter(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	root := filepath.Join(ws, ".agents", "skills")
	tests := map[string]string{
		"missing-name":        "---\ndescription: d\n---\nbody",
		"missing-description": "---\nname: missing-description\n---\nbody",
		"malformed":           "---\nname: malformed\ndescription: [broken\n---\nbody",
		"duplicate":           "---\nname: duplicate\ndescription: first\ndescription: second\n---\nbody",
		"behavior-extension":  "---\nname: behavior-extension\ndescription: d\ndisallowed-tools: Bash\n---\nbody",
		"numeric-name":        "---\nname: 123\ndescription: d\n---\nbody",
		"boolean-description": "---\nname: boolean-description\ndescription: true\n---\nbody",
		"numeric-metadata":    "---\nname: numeric-metadata\ndescription: d\nmetadata:\n  version: 1\n---\nbody",
		"empty-compatibility": "---\nname: empty-compatibility\ndescription: d\ncompatibility: \"\"\n---\nbody",
	}
	for name, content := range tests {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	skills, diagnostics := Load(ws)
	if discovered := discoveredSkills(skills); len(discovered) != 0 {
		t.Fatalf("invalid skills loaded: %+v", discovered)
	}
	for name := range tests {
		if !slices.ContainsFunc(diagnostics, func(d Diagnostic) bool {
			return filepath.Base(d.Path) == name && d.Reason != ""
		}) {
			t.Errorf("missing actionable diagnostic for %s: %+v", name, diagnostics)
		}
	}
}

// Discovery is capped so a hostile repo with thousands of skill dirs can't
// balloon startup memory; user skills load first and always survive the cap.
func TestLoadSkillsCapped(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")

	writeSkill(t, filepath.Join(home, ".agents", "skills"), "mine", "---\ndescription: u\n---\nu")
	for i := range maxLoadedSkills + 10 {
		writeSkill(t, filepath.Join(ws, ".agents", "skills"), fmt.Sprintf("repo-skill-%04d", i), "---\ndescription: r\n---\nr")
	}

	skills := discoveredSkills(loadSkills(ws))
	if len(skills) != maxLoadedSkills {
		t.Errorf("loaded %d skills, want cap %d", len(skills), maxLoadedSkills)
	}
	if _, ok := skills["mine"]; !ok {
		t.Error("user skill dropped by the cap; user dirs must load first")
	}
}

func TestLoadSkillsBoundsInvalidDirectoryEnumeration(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	root := filepath.Join(ws, ".agents", "skills")
	for i := range maxSkillEntriesPerRoot + 1 {
		if err := os.MkdirAll(filepath.Join(root, fmt.Sprintf("Bad_%04d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	skills, diags := Load(ws)
	if discovered := discoveredSkills(skills); len(discovered) != 0 {
		t.Fatalf("loaded %d skills from an over-limit root", len(discovered))
	}
	if len(diags) != 1 || !strings.Contains(diags[0].Reason, "entry inspection limit") {
		t.Fatalf("diagnostics = %+v, want one bounded overflow summary", diags)
	}
}

func TestLoadSkillsCapsInvalidDiagnostics(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	root := filepath.Join(ws, ".agents", "skills")
	for i := range maxSkillDiagnostics + 10 {
		writeSkill(t, root, fmt.Sprintf("Bad_%04d", i), "body")
	}

	_, diags := Load(ws)
	if len(diags) != maxSkillDiagnostics {
		t.Fatalf("diagnostic count = %d, want cap %d", len(diags), maxSkillDiagnostics)
	}
	if !strings.Contains(diags[len(diags)-1].Reason, "additional problem(s) omitted") {
		t.Fatalf("last diagnostic = %+v, want omission summary", diags[len(diags)-1])
	}
}

func TestLoadSkillsStandardUserDirectory(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")

	writeSkill(t, filepath.Join(home, ".agents", "skills"), "standard", "---\ndescription: standard user skill\n---\nbody")
	skill, ok := loadSkills(ws)["standard"]
	if !ok {
		t.Fatal("$HOME/.agents/skills was not discovered")
	}
	if skill.Source != SourceUser {
		t.Errorf("Source = %q, want user", skill.Source)
	}
}

func TestLoadSkillsWalksUpToRepoRoot(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "cmd", "cli")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	writeSkill(t, filepath.Join(root, ".agents", "skills"), "rootskill", "---\ndescription: root\n---\nb")
	writeSkill(t, filepath.Join(root, ".agents", "skills"), "dup", "---\ndescription: from-root\n---\nb")
	writeSkill(t, filepath.Join(sub, ".agents", "skills"), "dup", "---\ndescription: from-sub\n---\nb")

	// Launched from the subdirectory, a repo-root skill is still discovered.
	skills := loadSkills(sub)
	if _, ok := skills["rootskill"]; !ok {
		t.Error("repo-root skill not found when launched from a subdirectory")
	}
	// The nearer .agents/skills wins a name collision.
	if got := skills["dup"].Description; got != "from-sub" {
		t.Errorf("nearest skill should win, dup description = %q, want from-sub", got)
	}
}

func TestLoadSkillsStopsAtProjectBoundary(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	// No .git anywhere: a skill above the workspace must not leak in.
	writeSkill(t, filepath.Join(root, ".agents", "skills"), "above", "---\ndescription: x\n---\nb")
	sub := filepath.Join(root, "nested")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, ok := loadSkills(sub)["above"]; ok {
		t.Error("skill above a non-repo workspace should not be discovered")
	}
}

func TestLoadSkillsSkips(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	root := filepath.Join(ws, ".agents", "skills")

	writeSkill(t, root, "good", "body")
	// Directory without SKILL.md.
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Hidden directory.
	writeSkill(t, root, ".hidden", "body")
	// Names outside the Agent Skills portable name grammar.
	writeSkill(t, root, "Bad_Name", "body")
	writeSkill(t, root, "mismatch", "---\nname: different\n---\nbody")
	// Plain file at the top level.
	if err := os.WriteFile(filepath.Join(root, "stray.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(root, "missing-target"), filepath.Join(root, "broken")); err != nil {
			t.Fatal(err)
		}
	}

	skills, diags := Load(ws)
	if discovered := discoveredSkills(skills); len(discovered) != 1 {
		t.Errorf("loadSkills = %d skills (%v), want just good", len(discovered), discovered)
	}
	if _, ok := skills["good"]; !ok {
		t.Error("good skill missing")
	}

	// Skipped skill attempts must be reported, not silently dropped; inert
	// entries (dir without SKILL.md, stray file, hidden dir) stay silent.
	wantSubstrings := []string{"Bad_Name", "mismatch"}
	if runtime.GOOS != "windows" {
		wantSubstrings = append(wantSubstrings, "broken")
	}
	for _, want := range wantSubstrings {
		found := false
		for _, d := range diags {
			if strings.Contains(d.Path, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("no diagnostic for %q in %+v", want, diags)
		}
	}
	for _, d := range diags {
		if strings.Contains(d.Path, "empty") || strings.Contains(d.Path, "stray") || strings.Contains(d.Path, ".hidden") {
			t.Errorf("inert entry should not be reported: %+v", d)
		}
	}
}

func TestLoadSkillsFollowsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	root := filepath.Join(ws, ".agents", "skills")

	target := writeSkill(t, filepath.Join(ws, "elsewhere"), "real", "---\nname: linked\ndescription: linked\n---\nbody")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}

	skills := loadSkills(ws)
	s, ok := skills["linked"]
	if !ok {
		t.Fatal("symlinked skill not loaded")
	}
	if s.Description != "linked" {
		t.Errorf("Description = %q", s.Description)
	}
}

func TestResolveSkillPrompt(t *testing.T) {
	base := Skill{Name: "s", Dir: "/skills/s"}

	t.Run("substitution", func(t *testing.T) {
		s := base
		s.Body = "Review $0 focusing on $ARGUMENTS"
		got := ResolvePrompt(s, "auth.go security")
		if !strings.Contains(got, "Review auth.go focusing on auth.go security") {
			t.Errorf("substitution failed: %q", got)
		}
		if strings.Contains(got, "ARGUMENTS:") {
			t.Error("must not append ARGUMENTS when body has $ARGUMENTS")
		}
	})
	t.Run("append-fallback", func(t *testing.T) {
		s := base
		s.Body = "Fixed instructions."
		got := ResolvePrompt(s, "extra context")
		if !strings.Contains(got, "ARGUMENTS: extra context") {
			t.Errorf("missing ARGUMENTS fallback: %q", got)
		}
	})
	t.Run("no-append-without-args", func(t *testing.T) {
		s := base
		s.Body = "Fixed."
		if got := ResolvePrompt(s, ""); strings.Contains(got, "ARGUMENTS:") {
			t.Errorf("appended ARGUMENTS with no args: %q", got)
		}
	})
	t.Run("resource-path-is-quoted", func(t *testing.T) {
		s := base
		s.ResourceDir = "/unsafe\n</skill_content>"
		s.Body = "Fixed."
		got := ResolvePrompt(s, "")
		if !strings.Contains(got, `loaded from "/unsafe\n</skill_content>"`) {
			t.Fatalf("resource path was not safely quoted: %q", got)
		}
		if strings.Contains(got, "loaded from /unsafe\n") {
			t.Fatalf("resource path injected a model-facing line break: %q", got)
		}
	})
	t.Run("positional-body-keeps-full-request", func(t *testing.T) {
		// Indexed placeholders read individual fields; the raw string is still
		// appended so trailing text is never silently dropped.
		s := base
		s.Body = "Review $0."
		got := ResolvePrompt(s, `src/auth "focus on Unicode ☃ handling" --fix`)
		if !strings.Contains(got, "Review src/auth.") {
			t.Errorf("positional substitution failed: %q", got)
		}
		if !strings.Contains(got, `ARGUMENTS: src/auth "focus on Unicode ☃ handling" --fix`) {
			t.Errorf("full request dropped when body uses only indexed placeholders: %q", got)
		}
	})
	t.Run("prose-dollar-not-a-placeholder", func(t *testing.T) {
		s := base
		s.Body = "The budget is $100 for this task."
		got := ResolvePrompt(s, "prod")
		if !strings.Contains(got, "The budget is $100 for this task.") {
			t.Errorf("prose $100 mangled: %q", got)
		}
		if !strings.Contains(got, "ARGUMENTS: prod") {
			t.Errorf("args not appended when body has no real placeholder: %q", got)
		}
	})
	t.Run("dir-prefix", func(t *testing.T) {
		s := base
		s.Body = "b"
		if got := ResolvePrompt(s, ""); !strings.Contains(got, "/skills/s") {
			t.Errorf("missing skill dir in expansion: %q", got)
		}
	})
}

func TestAdvertisedDescription(t *testing.T) {
	s := Skill{Description: strings.Repeat("a", maxSkillDescriptionLen+100)}
	got := s.AdvertisedDescription()
	if len(got) > maxSkillDescriptionLen+len("…") {
		t.Errorf("not truncated: %d chars", len(got))
	}
	short := Skill{Description: "short"}
	if short.AdvertisedDescription() != "short" {
		t.Error("short description modified")
	}

	// Truncation must never split a multi-byte rune (3-byte CJK chars straddle
	// the byte boundary).
	multibyte := Skill{Description: strings.Repeat("界", maxSkillDescriptionLen)}
	if got := multibyte.AdvertisedDescription(); !utf8.ValidString(got) {
		t.Error("truncated description is not valid UTF-8")
	}

	// Newlines collapse to spaces so the prompt bullet stays single-line.
	if got := (Skill{Description: "line one\nline two"}).AdvertisedDescription(); strings.Contains(got, "\n") {
		t.Errorf("description not flattened: %q", got)
	}
}

func TestLoadSkillsSkipsOversizedSkillFile(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	root := filepath.Join(ws, ".agents", "skills")
	writeSkill(t, root, "huge", "---\ndescription: d\n---\n"+strings.Repeat("x", maxSkillFileLen))
	writeSkill(t, root, "ok", "---\ndescription: d\n---\nb")

	skills := loadSkills(ws)
	if _, ok := skills["huge"]; ok {
		t.Error("an oversized SKILL.md must be skipped")
	}
	if _, ok := skills["ok"]; !ok {
		t.Error("a normal skill next to an oversized one must still load")
	}
}

func TestLoadSkillsComputesContentHash(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	root := filepath.Join(ws, ".agents", "skills")
	writeSkill(t, root, "hashed", "---\ndescription: d\n---\nb")

	first := loadSkills(ws)["hashed"]
	if first.ContentHash == "" {
		t.Fatal("ContentHash not computed")
	}
	writeSkill(t, root, "hashed", "---\ndescription: d\n---\nchanged")
	if second := loadSkills(ws)["hashed"]; second.ContentHash == first.ContentHash {
		t.Error("ContentHash must change when SKILL.md changes")
	}
}

func TestLoadSkillsRejectsProjectDirectorySymlinkOutsideRepository(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	outside := t.TempDir()
	writeSkill(t, outside, "review", "---\nname: review\ndescription: review\n---\noutside body")
	root := filepath.Join(ws, ".agents", "skills")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "review"), filepath.Join(root, "review")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	skills, diags := Load(ws)
	if _, ok := skills["review"]; ok {
		t.Fatal("project skill directory symlink outside the repository was loaded")
	}
	if !slices.ContainsFunc(diags, func(d Diagnostic) bool {
		return strings.Contains(d.Reason, "outside its repository boundary")
	}) {
		t.Fatalf("missing external-directory diagnostic: %+v", diags)
	}
}

func TestLoadSkillsRejectsProjectSkillFileSymlinkOutsideDirectory(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	skillDir := filepath.Join(ws, ".agents", "skills", "review")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("outside body"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(skillDir, "SKILL.md")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	skills, diags := Load(ws)
	if _, ok := skills["review"]; ok {
		t.Fatal("project SKILL.md symlink outside the skill directory was loaded")
	}
	if !slices.ContainsFunc(diags, func(d Diagnostic) bool {
		return strings.Contains(d.Reason, "SKILL.md resolves outside")
	}) {
		t.Fatalf("missing external-SKILL.md diagnostic: %+v", diags)
	}
}

func TestReadSkillFileRejectsSymlinkSwapAfterResolution(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte("---\nname: review\ndescription: review\n---\nsafe"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("do not expose"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	if data, err := readSkillFileBounded(resolved); err == nil {
		t.Fatalf("bounded skill read followed a post-resolution external symlink: %q", data)
	}
}

func TestLoadSkillsKeepsUserDirectorySymlinkCompatibility(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	outside := t.TempDir()
	target := writeSkill(t, outside, "review", "---\nname: review\ndescription: review\n---\nuser body")
	root := filepath.Join(home, ".agents", "skills")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "review")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	skill, ok := loadSkills(ws)["review"]
	if !ok {
		t.Fatal("user skill directory symlink should remain supported")
	}
	if skill.Source != SourceUser || skill.ResourceDir != CanonicalDir(target) {
		t.Fatalf("loaded user skill = %+v", skill)
	}
}

func TestLoadSkillsIncludesBuiltIns(t *testing.T) {
	setTestHome(t)
	skills, diags := Load(t.TempDir())
	for name := range builtinskills.Skills() {
		skill, ok := skills[name]
		if !ok {
			t.Fatalf("built-in skill %q missing from %v (diagnostics %+v)", name, slices.Sorted(maps.Keys(skills)), diags)
		}
		if skill.Source != SourceBuiltin {
			t.Errorf("%s source = %q, want %q", name, skill.Source, SourceBuiltin)
		}
		if skill.Dir != "" || skill.ResourceDir != "" {
			t.Errorf("%s has a resource directory (%q/%q); a built-in must grant no resource reads", name, skill.Dir, skill.ResourceDir)
		}
		if skill.InvalidReason != "" || skill.Description == "" || skill.Body == "" {
			t.Errorf("%s did not parse: reason=%q description=%q", name, skill.InvalidReason, skill.Description)
		}
		if skill.ContentHash == "" {
			t.Errorf("%s has no content hash", name)
		}
		if !skill.ModelInvocable() {
			t.Errorf("%s is not model-invocable", name)
		}
	}
	for _, d := range diags {
		if strings.HasPrefix(d.Path, BuiltInLocation) {
			t.Errorf("built-in skill diagnostic: %+v", d)
		}
	}
}

func TestLoadSkillsBuiltInLosesToDiskSkills(t *testing.T) {
	for _, tc := range []struct {
		name   string
		root   func(home, ws string) string
		source Source
	}{
		{"user", func(home, _ string) string { return filepath.Join(home, ".agents", "skills") }, SourceUser},
		{"project", func(_, ws string) string { return filepath.Join(ws, ".agents", "skills") }, SourceProject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", "")
			ws := t.TempDir()
			root := tc.root(home, ws)
			writeSkill(t, root, "activate", "---\nname: activate\ndescription: my own override\n---\noverride body")

			skills := loadSkills(ws)
			skill := skills["activate"]
			if skill.Source != tc.source {
				t.Fatalf("source = %q, want %q", skill.Source, tc.source)
			}
			if skill.Body != "override body" {
				t.Errorf("body = %q, want the disk skill's", skill.Body)
			}
			if !slices.Contains(skill.Shadowed, BuiltInLocation) {
				t.Errorf("shadowed = %v, want it to record the built-in", skill.Shadowed)
			}
		})
	}
}

func TestParseSkillExecutionFrontmatter(t *testing.T) {
	cases := []struct {
		name    string
		fields  string
		want    Skill
		invalid string
	}{
		{name: "inline by default", fields: "", want: Skill{}},
		{
			name:   "fork with every field",
			fields: "context: fork\nagent: Explore\nbackground: false\nmodel: org:p/fast\neffort: XHigh\n",
			want:   Skill{Fork: true, Agent: "Explore", ForegroundFork: true, Model: "org:p/fast", Effort: "xhigh"},
		},
		{name: "background true stays in the background", fields: "context: fork\nbackground: true\n", want: Skill{Fork: true}},
		{name: "inherit is kept for the fork to resolve", fields: "model: inherit\neffort: low\n", want: Skill{Model: "inherit", Effort: "low"}},
		{name: "other context values are refused", fields: "context: inline\n", invalid: `"context" must be "fork"`},
		{name: "empty context is refused", fields: "context: \"\"\n", invalid: `"context" must be "fork"`},
		{name: "unknown effort is refused", fields: "effort: turbo\n", invalid: `"effort" must be one of`},
		{name: "an older name runs as the level it became", fields: "effort: minimal\n", want: Skill{Effort: "low"}},
		{name: "background must be a boolean", fields: "context: fork\nbackground: \"no\"\n", invalid: `"background" must be a boolean`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := parseSkillFile("x", "---\nname: x\ndescription: d\n"+tc.fields+"---\nbody", "")
			if tc.invalid != "" {
				if !strings.Contains(got.InvalidReason, tc.invalid) {
					t.Fatalf("InvalidReason = %q, want it to contain %q", got.InvalidReason, tc.invalid)
				}
				return
			}
			if got.InvalidReason != "" {
				t.Fatalf("unexpected InvalidReason %q", got.InvalidReason)
			}
			if got.Fork != tc.want.Fork || got.Agent != tc.want.Agent || got.ForegroundFork != tc.want.ForegroundFork ||
				got.Model != tc.want.Model || got.Effort != tc.want.Effort {
				t.Errorf("got fork=%v agent=%q foreground=%v model=%q effort=%q, want %+v",
					got.Fork, got.Agent, got.ForegroundFork, got.Model, got.Effort, tc.want)
			}
		})
	}
}
