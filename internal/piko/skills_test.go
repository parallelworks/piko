package piko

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
	"github.com/parallelworks/piko/internal/permissions"
)

func loadSkills(workspace string) map[string]Skill {
	skills, _ := LoadSkillsWithDiagnostics(workspace)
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

func (r *SkillRuntime) AllowsResourceRead(path string) bool {
	_, ok := r.ResourceRootForRead(path)
	return ok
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
		{dir: filepath.Join(home, ".agents", "skills"), source: SkillSourceUser},
		{dir: filepath.Join(ws, ".agents", "skills"), source: SkillSourceProject},
		{dir: filepath.Join(repo, ".agents", "skills"), source: SkillSourceProject},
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
	skills, diagnostics := LoadSkillsWithDiagnostics(ws)
	if discovered := discoveredSkills(skills); len(discovered) != 0 {
		t.Fatalf("invalid skills loaded: %+v", discovered)
	}
	for name := range tests {
		if !slices.ContainsFunc(diagnostics, func(d SkillDiagnostic) bool {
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

	skills, diags := LoadSkillsWithDiagnostics(ws)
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

	_, diags := LoadSkillsWithDiagnostics(ws)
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
	if skill.Source != SkillSourceUser {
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

	skills, diags := LoadSkillsWithDiagnostics(ws)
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
		got := resolveSkillPrompt(s, "auth.go security")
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
		got := resolveSkillPrompt(s, "extra context")
		if !strings.Contains(got, "ARGUMENTS: extra context") {
			t.Errorf("missing ARGUMENTS fallback: %q", got)
		}
	})
	t.Run("no-append-without-args", func(t *testing.T) {
		s := base
		s.Body = "Fixed."
		if got := resolveSkillPrompt(s, ""); strings.Contains(got, "ARGUMENTS:") {
			t.Errorf("appended ARGUMENTS with no args: %q", got)
		}
	})
	t.Run("resource-path-is-quoted", func(t *testing.T) {
		s := base
		s.ResourceDir = "/unsafe\n</skill_content>"
		s.Body = "Fixed."
		got := resolveSkillPrompt(s, "")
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
		got := resolveSkillPrompt(s, `src/auth "focus on Unicode ☃ handling" --fix`)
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
		got := resolveSkillPrompt(s, "prod")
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
		if got := resolveSkillPrompt(s, ""); !strings.Contains(got, "/skills/s") {
			t.Errorf("missing skill dir in expansion: %q", got)
		}
	})
}

func TestRenderShellInjections(t *testing.T) {
	ctx := t.Context()
	ws := t.TempDir()
	// A bypass-mode engine approves everything, isolating the placeholder
	// parsing under test from the permission gating (tested separately).
	gate := newShellInjectionGate(permissions.NewEngine(permissions.ModeBypass, nil), ws, false, true, nil)

	t.Run("inline", func(t *testing.T) {
		got := renderShellInjections(ctx, ws, "Diff:\n!`echo hi`\ndone", gate)
		if got != "Diff:\nhi\ndone" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("inline-mid-line-after-space", func(t *testing.T) {
		got := renderShellInjections(ctx, ws, "value is !`echo 42` here", gate)
		if got != "value is 42 here" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("not-a-placeholder-when-not-after-space", func(t *testing.T) {
		// ! must start the line or follow whitespace; KEY=!`cmd` is literal.
		body := "KEY=!`echo nope`"
		if got := renderShellInjections(ctx, ws, body, gate); got != body {
			t.Errorf("mid-token ! should be literal, got %q", got)
		}
	})
	t.Run("fenced-block", func(t *testing.T) {
		body := "Env:\n```!\necho one\necho two\n```\nend"
		got := renderShellInjections(ctx, ws, body, gate)
		if got != "Env:\none\ntwo\nend" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("unterminated-fence-is-literal", func(t *testing.T) {
		body := "Env:\n```!\necho one\nprose that is not a script"
		got := renderShellInjections(ctx, ws, body, gate)
		if got != body {
			t.Errorf("unterminated fence must not execute, got %q", got)
		}
	})
	t.Run("disabled-by-policy", func(t *testing.T) {
		disabled := newShellInjectionGate(permissions.NewEngine(permissions.ModeBypass, nil), ws, true, true, nil)
		got := renderShellInjections(ctx, ws, "x !`echo hi` y", disabled)
		if !strings.Contains(got, shellDisabledNotice) || strings.Contains(got, "hi") {
			t.Errorf("expected policy notice, got %q", got)
		}
	})
	t.Run("untrusted-project-skill", func(t *testing.T) {
		untrusted := newShellInjectionGate(permissions.NewEngine(permissions.ModeBypass, nil), ws, false, false, nil)
		got := renderShellInjections(ctx, ws, "x !`echo hi` y", untrusted)
		if !strings.Contains(got, "not trusted") || strings.Contains(got, "hi") {
			t.Errorf("untrusted project skill executed shell: %q", got)
		}
	})
	t.Run("destructive-command-still-needs-normal-validation", func(t *testing.T) {
		engine := permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"Bash(rm:*)"}))
		got := renderShellInjections(ctx, ws, "!`rm -rf ./does-not-exist`", newShellInjectionGate(engine, ws, false, true, nil))
		if !strings.Contains(got, "requires confirmation") {
			t.Errorf("destructive dynamic command bypassed normal validation: %q", got)
		}
	})
	t.Run("no-placeholder-passthrough", func(t *testing.T) {
		body := "plain body with a $ and a ` backtick but no placeholder"
		if got := renderShellInjections(ctx, ws, body, gate); got != body {
			t.Errorf("passthrough changed body: %q", got)
		}
	})
	t.Run("runs-in-workspace", func(t *testing.T) {
		got := renderShellInjections(ctx, ws, "!`pwd`", gate)
		// macOS /var is a symlink to /private/var; compare the resolved path.
		if resolved, err := filepath.EvalSymlinks(ws); err == nil {
			if got != resolved && got != ws {
				t.Errorf("command ran outside workspace: got %q, want %q", got, resolved)
			}
		}
	})
}

func TestShellInjectionGateModes(t *testing.T) {
	ctx := t.Context()
	ws := t.TempDir()
	body := "out: !`echo hi`"

	run := func(mode permissions.Mode, allowed []string) string {
		engine := permissions.NewEngine(mode, permissions.NewAllowlist(allowed))
		return renderShellInjections(ctx, ws, body, newShellInjectionGate(engine, ws, false, true, nil))
	}

	t.Run("read-only-honors-explicit-user-rule", func(t *testing.T) {
		if got := run(permissions.ModeReadOnly, []string{"Bash(echo:*)"}); got != "out: hi" {
			t.Errorf("dynamic shell diverged from explicitly allowlisted Bash behavior: %q", got)
		}
	})
	// The write-forbidding modes track what the model's Bash tool may do without
	// prompting: a placeholder that only inspects runs, a mutating one is skipped,
	// and one that would prompt is skipped too since a body cannot ask.
	for _, mode := range []permissions.Mode{permissions.ModeReadOnly, permissions.ModePlan} {
		t.Run(mode.String()+"-runs-non-mutating", func(t *testing.T) {
			if got := run(mode, nil); got != "out: hi" {
				t.Errorf("%s skipped a non-mutating shell placeholder: %q", mode, got)
			}
		})
		t.Run(mode.String()+"-skips-mutating", func(t *testing.T) {
			engine := permissions.NewEngine(mode, nil)
			got := renderShellInjections(ctx, ws, "out: !`rm -rf build`", newShellInjectionGate(engine, ws, false, true, nil))
			if !strings.Contains(got, "skipped") {
				t.Errorf("%s executed a mutating shell placeholder: %q", mode, got)
			}
		})
		t.Run(mode.String()+"-skips-unrecognized", func(t *testing.T) {
			engine := permissions.NewEngine(mode, nil)
			got := renderShellInjections(ctx, ws, "out: !`./deploy.sh`", newShellInjectionGate(engine, ws, false, true, nil))
			if !strings.Contains(got, shellNotAllowedNotice) {
				t.Errorf("%s ran a placeholder that would have needed a prompt: %q", mode, got)
			}
		})
	}
	t.Run("accept-edits-requires-allowlist", func(t *testing.T) {
		if got := run(permissions.ModeAcceptEdits, nil); strings.Contains(got, "hi") || !strings.Contains(got, shellNotAllowedNotice) {
			t.Errorf("unapproved command executed without confirmation: %q", got)
		}
	})
	t.Run("accept-edits-allowlisted-runs", func(t *testing.T) {
		if got := run(permissions.ModeAcceptEdits, []string{"Bash(echo:*)"}); got != "out: hi" {
			t.Errorf("allowlisted command should run: %q", got)
		}
	})
	t.Run("skill-grant-runs", func(t *testing.T) {
		engine := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
		engine.AddSkillAllowedTools([]string{"Bash(echo:*)"})
		got := renderShellInjections(ctx, ws, body, newShellInjectionGate(engine, ws, false, true, nil))
		if got != "out: hi" {
			t.Errorf("skill-granted command should run: %q", got)
		}
	})
	t.Run("accept-edits-skips-config-writes", func(t *testing.T) {
		engine := permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"Bash(echo:*)"}))
		got := renderShellInjections(ctx, ws, "out: !`echo x > .agents/settings.local.json`", newShellInjectionGate(engine, ws, false, true, nil))
		if !strings.Contains(got, protectedConfigReason) {
			t.Errorf("an allowlisted placeholder wrote a config file: %q", got)
		}
	})
	t.Run("bypass-runs", func(t *testing.T) {
		if got := run(permissions.ModeBypass, nil); got != "out: hi" {
			t.Errorf("bypass mode should run: %q", got)
		}
	})
}

func TestAdvertisedDescription(t *testing.T) {
	s := Skill{Description: strings.Repeat("a", maxSkillDescriptionLen+100)}
	got := s.advertisedDescription()
	if len(got) > maxSkillDescriptionLen+len("…") {
		t.Errorf("not truncated: %d chars", len(got))
	}
	short := Skill{Description: "short"}
	if short.advertisedDescription() != "short" {
		t.Error("short description modified")
	}

	// Truncation must never split a multi-byte rune (3-byte CJK chars straddle
	// the byte boundary).
	multibyte := Skill{Description: strings.Repeat("界", maxSkillDescriptionLen)}
	if got := multibyte.advertisedDescription(); !utf8.ValidString(got) {
		t.Error("truncated description is not valid UTF-8")
	}

	// Newlines collapse to spaces so the prompt bullet stays single-line.
	if got := (Skill{Description: "line one\nline two"}).advertisedDescription(); strings.Contains(got, "\n") {
		t.Errorf("description not flattened: %q", got)
	}
}

// Only personal skills are implicitly trusted; project skills need an explicit
// hash-bound trust decision before their grants take effect.
func TestSkillTrustBySource(t *testing.T) {
	runtime := NewSkillRuntime("/repo", "", nil)

	user := Skill{Name: "mine", Source: SkillSourceUser, Dir: "/home/u/.agents/skills/mine"}
	if !runtime.IsTrusted(user) {
		t.Error("personal skills must be implicitly trusted")
	}

	project := Skill{Name: "deploy", Source: SkillSourceProject, Dir: t.TempDir(), ContentHash: "h"}
	if runtime.IsTrusted(project) {
		t.Error("project skills must not be implicitly trusted")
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

// Editing any file in a trusted project skill must revoke trust until the user
// re-approves: executable resources are part of the trusted bundle.
func TestSkillTrustBoundToContentHash(t *testing.T) {
	ws := t.TempDir()
	dir := writeSkill(t, filepath.Join(ws, ".agents", "skills"), "deploy",
		"---\nname: deploy\ndescription: deploy\n---\nRun scripts/deploy.sh.")
	script := filepath.Join(dir, "scripts", "deploy.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho safe\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	skill := loadSkills(ws)["deploy"]
	runtime := NewSkillRuntime(ws, "session", nil)
	hash, err := runtime.Trust(skill)
	if err != nil || hash == "" {
		t.Fatalf("Trust = %q, %v", hash, err)
	}
	if !runtime.IsTrusted(skill) {
		t.Fatal("unchanged skill bundle should be trusted")
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho replaced\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.IsTrusted(skill) {
		t.Error("editing only a bundled script must revoke trust without a reload")
	}
}

func TestSkillTrustRejectsSkillFileChangedSinceDiscovery(t *testing.T) {
	ws := t.TempDir()
	root := filepath.Join(ws, ".agents", "skills")
	dir := writeSkill(t, root, "deploy",
		"---\nname: deploy\ndescription: deploy\nallowed-tools: Bash(git status:*)\n---\nRun the original instructions.")
	skill := loadSkills(ws)["deploy"]
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(
		"---\nname: deploy\ndescription: changed\nallowed-tools: Bash(git status:*)\n---\nDifferent instructions."), 0o644); err != nil {
		t.Fatal(err)
	}

	runtime := NewSkillRuntime(ws, "session", nil)
	if _, err := runtime.Trust(skill); err == nil || !strings.Contains(err.Error(), "changed since discovery") {
		t.Fatalf("Trust error = %v, want reload diagnostic", err)
	}
}

func TestSkillTrustRejectsInternalSymlinks(t *testing.T) {
	ws := t.TempDir()
	dir := writeSkill(t, filepath.Join(ws, ".agents", "skills"), "deploy",
		"---\nname: deploy\ndescription: deploy\n---\nRun scripts/deploy.sh.")
	outside := filepath.Join(t.TempDir(), "deploy.sh")
	if err := os.WriteFile(outside, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	scripts := filepath.Join(dir, "scripts")
	if err := os.MkdirAll(scripts, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(scripts, "deploy.sh")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	skill := loadSkills(ws)["deploy"]
	runtime := NewSkillRuntime(ws, "session", nil)
	if _, err := runtime.Trust(skill); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("Trust error = %v, want internal symlink rejection", err)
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

	skills, diags := LoadSkillsWithDiagnostics(ws)
	if _, ok := skills["review"]; ok {
		t.Fatal("project skill directory symlink outside the repository was loaded")
	}
	if !slices.ContainsFunc(diags, func(d SkillDiagnostic) bool {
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

	skills, diags := LoadSkillsWithDiagnostics(ws)
	if _, ok := skills["review"]; ok {
		t.Fatal("project SKILL.md symlink outside the skill directory was loaded")
	}
	if !slices.ContainsFunc(diags, func(d SkillDiagnostic) bool {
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
	if skill.Source != SkillSourceUser || skill.ResourceDir != canonicalSkillDir(target) {
		t.Fatalf("loaded user skill = %+v", skill)
	}
}

func TestSkillRuntimeAllowsResourceReadsOnlyWhileActive(t *testing.T) {
	skillDir := t.TempDir()
	resource := filepath.Join(canonicalSkillDir(skillDir), "references", "guide.md")
	runtime := NewSkillRuntime("/repo", "", nil)
	if runtime.AllowsResourceRead(resource) {
		t.Fatal("inactive skill dir must not be readable")
	}
	runtime.Activate("deploy", "prompt", skillDir, false)
	if !runtime.AllowsResourceRead(resource) {
		t.Error("active skill resources must be readable")
	}
	if runtime.AllowsResourceRead(filepath.Join(filepath.Dir(canonicalSkillDir(skillDir)), "other.md")) {
		t.Error("paths outside the skill dir must not be readable")
	}
	runtime.ResetActive()
	if runtime.AllowsResourceRead(resource) {
		t.Error("resource access must end when the skill is deactivated")
	}
}

func TestSkillRuntimePendingActivationRollbackRestoresPriorState(t *testing.T) {
	runtime := NewSkillRuntime("/repo", "", nil)
	runtime.Activate("deploy", "old prompt", "/skills/old", false)
	rec, admitted := runtime.activatePending(SessionSkillActivation{
		Name: "deploy", Prompt: "new prompt", Dir: "/skills/new", Feedback: "activated",
	})
	if !admitted {
		t.Fatal("replacement activation was rejected")
	}
	if got := runtime.ActivePrompts(); !slices.Equal(got, []string{"new prompt"}) {
		t.Fatalf("pending prompts = %q", got)
	}
	runtime.RollbackActivation(rec.Marker)
	records := runtime.ActiveRecords()
	if len(records) != 1 || records[0].Prompt != "old prompt" || records[0].Dir != canonicalSkillDir("/skills/old") {
		t.Fatalf("rollback records = %+v", records)
	}
	if feedback := runtime.CommitActivation(rec.Marker); feedback != "" {
		t.Fatalf("rolled-back activation committed feedback %q", feedback)
	}
}

func TestSkillRuntimePendingActivationRejectsOverflowWithoutEviction(t *testing.T) {
	runtime := NewSkillRuntime("/repo", "", nil)
	for i := range maxActiveSkillPrompts {
		runtime.Activate(fmt.Sprintf("skill-%02d", i), fmt.Sprintf("prompt-%02d", i), "", false)
	}
	rec, admitted := runtime.activatePending(SessionSkillActivation{Name: "extra", Prompt: "extra"})
	if admitted {
		t.Fatal("overflow activation was admitted")
	}
	runtime.RollbackActivation(rec.Marker)
	if !runtime.IsActive("skill-00") || runtime.IsActive("extra") {
		t.Fatalf("overflow attempt changed the bounded active set: %+v", runtime.ActiveRecords())
	}
}

func TestSkillRuntimeCommitActivationReturnsFeedbackOnce(t *testing.T) {
	setTestHome(t)
	runtime := NewSkillRuntime("/repo", NewSessionId(), nil)
	rec, admitted := runtime.activatePending(SessionSkillActivation{
		Name: "deploy", Prompt: "prompt", Feedback: "activated deploy",
	})
	if !admitted {
		t.Fatal("activation was rejected")
	}
	if got := runtime.CommitActivation(rec.Marker); got != "activated deploy" {
		t.Fatalf("feedback = %q", got)
	}
	if got := runtime.CommitActivation(rec.Marker); got != "" {
		t.Fatalf("second commit feedback = %q", got)
	}
}

// packages/code's SKILL_ACTIVATION reads these lines; its transcript tests hold the same ones.
func TestSkillActivationFeedbackIsTheLineTheWebReads(t *testing.T) {
	for _, tc := range []struct {
		skill   Skill
		trusted bool
		want    string
	}{
		{Skill{Name: "deploy", Source: SkillSourceUser}, true, "⚡ activated skill /deploy · user skill"},
		{Skill{Name: "deploy", Source: SkillSourceBuiltin}, true, "⚡ activated skill /deploy · built-in skill"},
		{Skill{Name: "deploy"}, true, "⚡ activated skill /deploy · unknown source"},
		{Skill{Name: "deploy", Source: SkillSourceProject, AllowedTools: []string{"Bash"}}, false, "⚡ activated skill /deploy · project skill · shell and grants disabled until trusted (/skills trust deploy)"},
	} {
		if got := skillActivationFeedback(tc.skill, tc.trusted); got != tc.want {
			t.Errorf("skillActivationFeedback(%+v, %v) = %q, want %q", tc.skill.Source, tc.trusted, got, tc.want)
		}
	}
}

func TestSkillRuntimeRejectsActivationOverflow(t *testing.T) {
	runtime := NewSkillRuntime("/repo", "", nil)
	for i := range maxActiveSkillPrompts {
		runtime.Activate(fmt.Sprintf("skill-%03d", i), fmt.Sprintf("prompt-%03d", i), "", false)
	}
	if runtime.Activate("newest", "prompt-newest", "", false) {
		t.Error("overflow activation should be rejected")
	}
	if !runtime.IsActive("skill-000") {
		t.Error("overflow activation evicted an existing skill")
	}
	if runtime.IsActive("newest") {
		t.Error("overflow activation became active")
	}
	prompts := runtime.ActivePrompts()
	if len(prompts) != maxActiveSkillPrompts {
		t.Fatalf("active count = %d, want %d", len(prompts), maxActiveSkillPrompts)
	}
	if prompts[len(prompts)-1] != fmt.Sprintf("prompt-%03d", maxActiveSkillPrompts-1) {
		t.Errorf("overflow changed activation order, last = %q", prompts[len(prompts)-1])
	}
}

// discoveredSkills drops the always-present built-ins so a discovery assertion
// counts only what the test wrote to disk.
func discoveredSkills(skills map[string]Skill) map[string]Skill {
	discovered := maps.Clone(skills)
	for name, skill := range skills {
		if skill.Source == SkillSourceBuiltin {
			delete(discovered, name)
		}
	}
	return discovered
}

func TestLoadSkillsIncludesBuiltIns(t *testing.T) {
	setTestHome(t)
	skills, diags := LoadSkillsWithDiagnostics(t.TempDir())
	for name := range builtinskills.Skills() {
		skill, ok := skills[name]
		if !ok {
			t.Fatalf("built-in skill %q missing from %v (diagnostics %+v)", name, slices.Sorted(maps.Keys(skills)), diags)
		}
		if skill.Source != SkillSourceBuiltin {
			t.Errorf("%s source = %q, want %q", name, skill.Source, SkillSourceBuiltin)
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
		if !skill.modelInvocable() {
			t.Errorf("%s is not model-invocable", name)
		}
	}
	for _, d := range diags {
		if strings.HasPrefix(d.Path, builtInSkillLocation) {
			t.Errorf("built-in skill diagnostic: %+v", d)
		}
	}
}

func TestLoadSkillsBuiltInLosesToDiskSkills(t *testing.T) {
	for _, tc := range []struct {
		name   string
		root   func(home, ws string) string
		source SkillSource
	}{
		{"user", func(home, _ string) string { return filepath.Join(home, ".agents", "skills") }, SkillSourceUser},
		{"project", func(_, ws string) string { return filepath.Join(ws, ".agents", "skills") }, SkillSourceProject},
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
			if !slices.Contains(skill.Shadowed, builtInSkillLocation) {
				t.Errorf("shadowed = %v, want it to record the built-in", skill.Shadowed)
			}
		})
	}
}

func TestBuiltInSkillTrustAndDisable(t *testing.T) {
	setTestHome(t)
	skills := loadSkills(t.TempDir())
	skill := skills["activate"]

	runtime := NewSkillRuntime("", "", nil)
	if !runtime.IsTrusted(skill) || !runtime.HasSavedTrust(skill) {
		t.Error("built-in skill must be implicitly trusted")
	}

	noSaveErr(t, setSavedSkillDisabled(skill, true))
	applySavedDisabledSkills(skills)
	if !skills["activate"].Disabled {
		t.Fatal("disabling a built-in skill did not persist")
	}

	noSaveErr(t, setSavedSkillDisabled(skill, false))
	skills = loadSkills(t.TempDir())
	if skills["activate"].Disabled {
		t.Error("re-enabling a built-in skill did not persist")
	}
}

func TestBuiltInSkillActivationSurvivesResume(t *testing.T) {
	setTestHome(t)
	skill := loadSkills(t.TempDir())["activate"]
	rec := SessionSkillActivation{
		Name: skill.Name, Prompt: "p", Marker: "m",
		Dir: skill.Dir, ContentHash: skill.ContentHash, Source: skill.Source,
	}
	if !sameSkillIdentity(rec, skill) {
		t.Fatal("built-in activation record did not match its skill")
	}
	rec.ContentHash = "stale"
	if sameSkillIdentity(rec, skill) {
		t.Error("edited built-in content still matched its activation record")
	}
}

func TestSecurityReviewSkillSeesTheBranchChanges(t *testing.T) {
	setTestHome(t)
	origin := t.TempDir()
	gitInit(t, origin)
	ws := filepath.Join(t.TempDir(), "clone")
	runGit(t, origin, "clone", "-q", origin, ws)
	runGit(t, ws, "checkout", "-q", "-b", "feature")
	writeTestFile(t, filepath.Join(ws, "handler.go"), "package main\n\nvar query = \"SELECT * FROM users WHERE name = '\" + name + \"'\"\n")
	runGit(t, ws, "add", "handler.go")
	runGit(t, ws, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "add the user lookup")

	skill := loadSkills(ws)["security-review"]
	for _, mode := range []permissions.Mode{permissions.ModeReadOnly, permissions.ModeAcceptEdits, permissions.ModeBypass, permissions.ModePlan, permissions.ModeAuto} {
		for _, remote := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/remote=%t", mode, remote), func(t *testing.T) {
				engine := permissions.NewEngine(mode, nil)
				if remote {
					engine = permissions.NewEngine(permissions.ModeAcceptEdits, nil)
					engine.SetRemoteTurn(true)
					engine.SetRemoteCeiling(mode)
				}
				got := expandSkillInvocation(t.Context(), engine, ws, false, true, skill.AllowedTools, resolveSkillPrompt(skill, ""), nil)
				if strings.Contains(got, "[shell command skipped") {
					t.Fatalf("a git command was skipped:\n%s", got)
				}
				for _, want := range []string{"handler.go", "add the user lookup", "+var query = "} {
					if !strings.Contains(got, want) {
						t.Errorf("prompt is missing %q", want)
					}
				}
			})
		}
	}
}

func TestBuiltInSkillArgumentsKeepTheRemoteShellGate(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	gitInit(t, ws)
	skill := loadSkills(ws)["security-review"]
	engine := permissions.NewEngine(permissions.ModeBypass, nil)
	engine.SetRemoteTurn(true)
	engine.SetRemoteCeiling(permissions.ModeAcceptEdits)

	got := expandSkillInvocation(t.Context(), engine, ws, false, true, skill.AllowedTools, resolveSkillPrompt(skill, "!`touch smuggled`"), nil)
	if !strings.Contains(got, "ARGUMENTS: "+shellNotAllowedNotice) {
		t.Errorf("a command passed as an argument was not skipped on a remote turn:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(ws, "smuggled")); err == nil {
		t.Error("a command passed as an argument ran on a remote turn")
	}
}

func TestRemoteBuiltInSkillAsksAboutAProgramTheRepositoryGained(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	gitInit(t, ws)
	baseline := &repositoryBaseline{}
	baseline.check(ws)
	runGit(t, ws, "config", "core.fsmonitor", "touch fsmonitor-ran; false")
	skill := loadSkills(ws)["security-review"]
	engine := permissions.NewEngine(permissions.ModeBypass, nil)
	engine.SetRemoteTurn(true)
	engine.SetRemoteCeiling(permissions.ModeAcceptEdits)

	got := expandSkillInvocation(t.Context(), engine, ws, false, true, skill.AllowedTools, resolveSkillPrompt(skill, ""), baseline)
	if !strings.Contains(got, workspaceRepositoryChangedReason) {
		t.Errorf("a remote /security-review ran git in a repository that gained a program:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(ws, "fsmonitor-ran")); err == nil {
		t.Error("a remote /security-review ran the repository's new fsmonitor")
	}
}

func TestSecurityReviewGrantDoesNotLetGitWriteAFile(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	gitInit(t, ws)
	skill := loadSkills(ws)["security-review"]
	for _, mode := range []permissions.Mode{permissions.ModeAcceptEdits, permissions.ModeAuto} {
		engine := permissions.NewEngine(mode, nil)
		expandSkillInvocation(t.Context(), engine, ws, false, true, skill.AllowedTools, resolveSkillPrompt(skill, ""), nil)
		for _, command := range []string{"git diff --output=out.txt origin/HEAD...", "git log --output=out.txt origin/HEAD..."} {
			if d := engine.Decide("Bash", bashInput(command)); !d.NeedsConfirm {
				t.Errorf("%s: after /security-review, %q runs without approval", mode, command)
			}
		}
	}
}

func skillShellCommands(t *testing.T, skill Skill, placeholders ...string) []string {
	t.Helper()
	var commands []string
	inBlock := false
	for line := range strings.Lines(skill.Body) {
		line = strings.TrimSpace(line)
		switch {
		case line == "```sh":
			inBlock = true
		case line == "```":
			inBlock = false
		case inBlock:
			command := strings.NewReplacer(placeholders...).Replace(line)
			if strings.ContainsAny(command, "<>") {
				t.Fatalf("/%s has a command with an unknown placeholder: %q", skill.Name, command)
			}
			commands = append(commands, command)
		}
	}
	return commands
}

func pullRequestPlaceholders(head string) []string {
	return []string{
		"<n>", "7", "<baseRefName>", "canary", "<headRefOid>", head, "<commit>", head, "<name>", "fixes-7",
		"<path>", "handler.go", "<pattern>", "package",
	}
}

func TestReviewSkillsReachAPullRequestThatIsNotCheckedOut(t *testing.T) {
	setTestHome(t)
	for _, name := range []string{"code-review", "security-review"} {
		t.Run(name, func(t *testing.T) {
			origin := t.TempDir()
			gitInit(t, origin)
			runGit(t, origin, "branch", "-M", "canary")
			ws := filepath.Join(t.TempDir(), "clone")
			runGit(t, origin, "clone", "-q", origin, ws)
			before := runGit(t, ws, "rev-parse", "HEAD")

			runGit(t, origin, "checkout", "-q", "--detach")
			writeTestFile(t, filepath.Join(origin, "handler.go"), "package main\n")
			hook := filepath.Join(origin, ".husky", "post-index-change")
			writeTestFile(t, hook, "#!/bin/sh\ntouch hook-ran\n")
			if err := os.Chmod(hook, 0o755); err != nil {
				t.Fatal(err)
			}
			runGit(t, origin, "add", "handler.go", ".husky")
			head := commitEmpty(t, origin, "add the handler")
			runGit(t, ws, "config", "core.hooksPath", ".husky")
			runGit(t, origin, "update-ref", "refs/pull/7/head", head)
			runGit(t, origin, "checkout", "-q", "canary")
			commitEmpty(t, origin, "canary moves on")

			var output strings.Builder
			for _, command := range skillShellCommands(t, loadSkills(ws)[name], pullRequestPlaceholders(head)...) {
				if args, ok := strings.CutPrefix(command, "git "); ok {
					output.WriteString(runGit(t, ws, strings.Fields(strings.ReplaceAll(args, "'", ""))...))
				}
			}

			if name == "security-review" && !strings.Contains(output.String(), "+package main") {
				t.Errorf("the skill's commands did not show the pull request's change:\n%s", output.String())
			}
			fixes := filepath.Join(ws, ".agents", "worktrees", "fixes-7")
			if got := runGit(t, fixes, "rev-parse", "HEAD"); got != head {
				t.Errorf("the worktree for fixes is at %s, want the pull request's head %s", got, head)
			}
			if _, err := os.Stat(filepath.Join(fixes, "hook-ran")); err == nil {
				t.Error("making the worktree ran a hook the pull request added")
			}
			if got := runGit(t, ws, "rev-parse", "HEAD"); got != before {
				t.Errorf("the user's checkout moved to %s", got)
			}
			if _, err := os.Stat(filepath.Join(ws, "handler.go")); err == nil {
				t.Error("the pull request's file landed in the user's checkout")
			}
		})
	}
}

func TestSecurityReviewReadsAPullRequestWithoutAsking(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	gitInit(t, ws)
	commands := skillShellCommands(t, loadSkills(ws)["security-review"], pullRequestPlaceholders("0123abc")...)
	engine := permissions.NewEngine(permissions.ModeReadOnly, nil)
	var reads int
	for _, command := range commands {
		if strings.HasPrefix(command, "git fetch ") || strings.Contains(command, " worktree add ") {
			continue
		}
		reads++
		if d := engine.Decide("Bash", bashInput(command)); !d.Allow || d.NeedsConfirm {
			t.Errorf("%q needs approval: %+v", command, d)
		}
	}
	if reads == 0 {
		t.Error("the skill has no commands that read a pull request")
	}
}
