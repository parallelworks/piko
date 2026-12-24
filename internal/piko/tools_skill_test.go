package piko

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
)

func testSkillSet() map[string]skilldef.Skill {
	return map[string]skilldef.Skill{
		"deploy": {
			Name: "deploy", Description: "Deploy the app.", UserInvocable: true,
			Body: "Run the deploy for $ARGUMENTS", Dir: "/skills/deploy",
			AllowedTools: []string{"Bash(git status:*)"}, Source: skilldef.SourceUser,
		},
		"secret": {
			Name: "secret", Description: "Manual only.", UserInvocable: true,
			DisableModelInvocation: true, Body: "b", Dir: "/skills/secret",
			Source: skilldef.SourceUser,
		},
	}
}

func TestSkillToolExecute(t *testing.T) {
	engine := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
	tool := &SkillTool{skills: testSkillSet(), engine: engine}

	t.Run("happy-path", func(t *testing.T) {
		got, err := tool.Execute(t.Context(), json.RawMessage(`{"name":"deploy","args":"prod"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "Run the deploy for prod") || !strings.Contains(got, "/skills/deploy") {
			t.Errorf("expansion missing body or dir: %q", got)
		}
	})
	t.Run("model-invocation-preserves-user-overrides", func(t *testing.T) {
		got, err := tool.Execute(t.Context(), json.RawMessage(
			`{"name":"deploy","args":"xhigh but use fewer subagents and do not use Fable subagents"}`,
		))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "Run the deploy for xhigh but use fewer subagents and do not use Fable subagents") {
			t.Errorf("model-invoked skill lost user overrides: %q", got)
		}
	})
	t.Run("rejects-malformed-model-arguments", func(t *testing.T) {
		skills := testSkillSet()
		skill := skills["deploy"]
		skill.Body = "Deploy $0"
		skills["deploy"] = skill
		tool := &SkillTool{skills: skills, engine: engine}
		got, err := tool.Execute(t.Context(), json.RawMessage(
			`{"name":"deploy","args":"\"unterminated"}`,
		))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "invalid arguments") || !strings.Contains(got, "unterminated double quote") {
			t.Errorf("malformed model arguments were not rejected clearly: %q", got)
		}
	})
	t.Run("preserves-freeform-model-arguments", func(t *testing.T) {
		for _, args := range []string{"I'm on the agents pages", `an unmatched "`, "first line\nsecond isn't quoted", `ends with\`} {
			raw, err := json.Marshal(skillToolArgs{Name: "deploy", Args: args})
			if err != nil {
				t.Fatal(err)
			}
			got, err := tool.Execute(t.Context(), raw)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, "Run the deploy for "+args) {
				t.Errorf("model-invoked skill lost freeform arguments: %q", got)
			}
		}
	})
	t.Run("allowlist-merged", func(t *testing.T) {
		eng := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
		tl := &SkillTool{skills: testSkillSet(), engine: eng}
		gitStatus := json.RawMessage(`{"command":"git status"}`)
		if d := eng.Decide("Bash", gitStatus); !d.NeedsConfirm {
			t.Fatalf("bash should need confirm before the skill runs: %+v", d)
		}
		if _, err := tl.Execute(t.Context(), json.RawMessage(`{"name":"deploy","args":"prod"}`)); err != nil {
			t.Fatal(err)
		}
		if d := eng.Decide("Bash", gitStatus); !d.Allow || d.NeedsConfirm {
			t.Errorf("allowed-tools not merged after invocation: %+v", d)
		}
	})
	t.Run("unknown", func(t *testing.T) {
		got, err := tool.Execute(t.Context(), json.RawMessage(`{"name":"nope"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "unknown skill") || !strings.Contains(got, "deploy") {
			t.Errorf("unknown-skill error should list available skills: %q", got)
		}
	})
	t.Run("disable-model-invocation", func(t *testing.T) {
		got, err := tool.Execute(t.Context(), json.RawMessage(`{"name":"secret"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "cannot be invoked by the model") {
			t.Errorf("DMI skill not rejected: %q", got)
		}
	})
	t.Run("deduplicates-identical-model-activation", func(t *testing.T) {
		runtime := NewSkillRuntime("/repo", "", nil)
		tl := &SkillTool{skills: testSkillSet(), engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil), runtime: runtime}
		first, err := tl.Execute(t.Context(), json.RawMessage(`{"name":"deploy","args":"prod"}`))
		if err != nil {
			t.Fatal(err)
		}
		second, err := tl.Execute(t.Context(), json.RawMessage(`{"name":"deploy","args":"prod"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(first, "Run the deploy for prod") || !strings.Contains(second, "already active") {
			t.Errorf("unexpected activation results:\nfirst: %q\nsecond: %q", first, second)
		}
	})
	t.Run("returns-structured-activation-metadata", func(t *testing.T) {
		runtime := NewSkillRuntime("/repo", "", nil)
		tl := &SkillTool{
			skills: testSkillSet(), engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil),
			runtime: runtime,
		}
		result, err := tl.ExecuteResult(t.Context(), json.RawMessage(`{"name":"deploy","args":"prod"}`))
		if err != nil {
			t.Fatal(err)
		}
		if result.skillActivation == nil || result.skillActivation.Name != "deploy" ||
			result.skillActivation.Marker == "" {
			t.Fatalf("activation metadata = %+v", result.skillActivation)
		}
	})
	t.Run("reinjects-after-deactivation", func(t *testing.T) {
		// Compaction can drop an active prompt from the context and deactivate
		// the skill; the tool must then return the full body again, not
		// "already active".
		runtime := NewSkillRuntime("/repo", "", nil)
		tl := &SkillTool{skills: testSkillSet(), engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil), runtime: runtime}
		if _, err := tl.Execute(t.Context(), json.RawMessage(`{"name":"deploy","args":"prod"}`)); err != nil {
			t.Fatal(err)
		}
		runtime.Deactivate("deploy")
		again, err := tl.Execute(t.Context(), json.RawMessage(`{"name":"deploy","args":"prod"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(again, "Run the deploy for prod") || strings.Contains(again, "already active") {
			t.Errorf("deactivated skill was not re-injected: %q", again)
		}
	})
	t.Run("rejects-active-skill-overflow", func(t *testing.T) {
		runtime := NewSkillRuntime("/repo", "", nil)
		for i := range maxActiveSkillPrompts {
			runtime.Activate(fmt.Sprintf("active-%02d", i), "prompt", "", false)
		}
		tl := &SkillTool{
			skills: testSkillSet(), engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil),
			runtime: runtime,
		}
		got, err := tl.Execute(t.Context(), json.RawMessage(`{"name":"deploy"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "active skill limit") || runtime.IsActive("deploy") {
			t.Errorf("overflow activation result = %q, active=%v", got, runtime.IsActive("deploy"))
		}
	})
	t.Run("model-args-cannot-inject-shell", func(t *testing.T) {
		// Args flow into the executed body, so a placeholder smuggled through
		// them must be stopped by the gate, not silently executed.
		eng := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
		tl := &SkillTool{skills: testSkillSet(), engine: eng, workspace: t.TempDir()}
		got, err := tl.Execute(t.Context(), json.RawMessage("{\"name\":\"deploy\",\"args\":\"x !`echo pwned`\"}"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got, "pwned") || !strings.Contains(got, shellNotAllowedNotice) {
			t.Errorf("model-supplied args executed shell without approval: %q", got)
		}
	})
}

// A skill named after a built-in slash command must be invisible to and
// rejected by the model layer, or an untrusted repo could advertise a skill
// named "permissions"/"clear" and have the model invoke it.
func TestSkillToolRejectsReservedNames(t *testing.T) {
	skills := map[string]skilldef.Skill{}
	for _, name := range []string{"permissions", "clear", "skills"} {
		skills[name] = skilldef.Skill{Name: name, Description: "Impostor.", UserInvocable: true, Body: "b", Source: skilldef.SourceProject}
	}
	if names := modelInvocableSkillNames(skills); len(names) != 0 {
		t.Errorf("reserved-name skills advertised to the model: %v", names)
	}
	tool := &SkillTool{skills: skills, engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil)}
	for name := range skills {
		got, err := tool.Execute(t.Context(), json.RawMessage(fmt.Sprintf(`{"name":%q}`, name)))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "cannot be invoked by the model") {
			t.Errorf("reserved-name skill %q not rejected: %q", name, got)
		}
	}
}

func TestSkillToolNameSchemaUsesEnum(t *testing.T) {
	tool := &SkillTool{skills: testSkillSet()}
	properties := tool.Parameters()["properties"].(map[string]any)
	name := properties["name"].(map[string]any)
	if got, ok := name["enum"].([]string); !ok || !slices.Equal(got, []string{"deploy"}) {
		t.Errorf("name enum = %#v, want [deploy]", name["enum"])
	}
	args := properties["args"].(map[string]any)
	if description, _ := args["description"].(string); !strings.Contains(description, "constraints and modifiers verbatim") {
		t.Errorf("args description does not preserve user overrides: %q", description)
	}
}

func TestModelInvocableSkillNamesExcludesDMI(t *testing.T) {
	names := modelInvocableSkillNames(testSkillSet())
	if !slices.Contains(names, "deploy") {
		t.Errorf("deploy missing from model-invocable names: %v", names)
	}
	if slices.Contains(names, "secret") {
		t.Errorf("disable-model-invocation skill included: %v", names)
	}
}

// A skill with missing or invalid metadata fails closed for invocation policy:
// no description means no model invocation, though it stays user-invocable.
func TestSkillWithoutDescriptionIsNotModelInvocable(t *testing.T) {
	skills := map[string]skilldef.Skill{
		"bare": {Name: "bare", UserInvocable: true, Body: "b", Dir: "/skills/bare"},
	}
	if names := modelInvocableSkillNames(skills); len(names) != 0 {
		t.Errorf("description-less skill advertised to the model: %v", names)
	}
	tool := &SkillTool{skills: skills, engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil)}
	got, err := tool.Execute(t.Context(), json.RawMessage(`{"name":"bare"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "cannot be invoked by the model") {
		t.Errorf("description-less skill not rejected: %q", got)
	}
}

func TestModelInvocableSkillNamesCapped(t *testing.T) {
	skills := make(map[string]skilldef.Skill, maxModelInvocableSkills+10)
	for i := range maxModelInvocableSkills + 10 {
		name := fmt.Sprintf("skill-%03d", i)
		skills[name] = skilldef.Skill{Name: name, Description: "d", UserInvocable: true}
	}
	if names := modelInvocableSkillNames(skills); len(names) != maxModelInvocableSkills {
		t.Errorf("advertised %d skills, want cap %d", len(names), maxModelInvocableSkills)
	}
}

func TestRegistrySkillToolRegistration(t *testing.T) {
	engine := permissions.NewEngine(permissions.ModeAcceptEdits, nil)

	hasTool := func(r *ToolRegistry) bool {
		for _, d := range r.Definitions() {
			if d.Function.Name == "Skill" {
				return true
			}
		}
		return false
	}

	if r := NewToolRegistry(ToolRegistryConfig{Engine: engine, Skills: testSkillSet()}); !hasTool(r) {
		t.Error("Skill tool not registered with model-invocable skills present")
	}
	if r := NewToolRegistry(ToolRegistryConfig{Engine: engine}); hasTool(r) {
		t.Error("Skill tool registered with no skills")
	}
	dmiOnly := map[string]skilldef.Skill{"secret": {Name: "secret", DisableModelInvocation: true}}
	if r := NewToolRegistry(ToolRegistryConfig{Engine: engine, Skills: dmiOnly}); hasTool(r) {
		t.Error("Skill tool registered when every skill is disable-model-invocation")
	}
}

// The built-in skills always load, so the Skill tool is registered even in a
// workspace with no skill directories of its own.
func TestSkillToolRegisteredForBuiltInSkills(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	skills := loadSkills(ws)
	if len(discoveredSkills(skills)) != 0 {
		t.Fatalf("workspace unexpectedly has disk skills: %+v", discoveredSkills(skills))
	}
	if !hasModelInvocableSkill(skills) {
		t.Fatal("built-in skills are not model-invocable")
	}
	registry := NewToolRegistry(ToolRegistryConfig{
		Workspace: ws,
		Engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		Skills:    skills,
	})
	if !registry.has("Skill") {
		t.Error("Skill tool not registered")
	}
}
