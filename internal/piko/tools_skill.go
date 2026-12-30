package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/serverapi"
)

// SkillTool lets the model self-invoke a skill: the expansion is returned as
// the tool result and trusted allowed-tools apply for the current turn.
type SkillTool struct {
	skills       map[string]skilldef.Skill
	engine       *permissions.Engine
	workspace    string
	disableShell bool
	runtime      *SkillRuntime
	effort       func() string
	runFork      func(context.Context, skilldef.Skill, string, bool) (string, error)
	applyEffort  func(skilldef.Skill, bool)
	baseline     func() *gitguard.Baseline
}

func (t *SkillTool) sessionEffort() string {
	if t.effort == nil {
		return ""
	}
	return t.effort()
}

func (t *SkillTool) Name() string { return "Skill" }

func (t *SkillTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "Skill", Arg: "name"}
}

// Description stays generic: per-skill names and descriptions live in the
// system prompt's Skills section, so repeating them here would double the text.
func (t *SkillTool) Description() string {
	return "Execute a skill: a pre-packaged instruction set for a specialized task, chosen from the ones listed in the Skills section of the system prompt. The skill's instructions are returned as the tool result; follow them."
}

// canMoveToBackground: a skill that runs as a subagent moves like a Task call; runSubagent decides.
func (t *SkillTool) canMoveToBackground() bool { return t.runFork != nil }

func (t *SkillTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"description": "Name of the skill to execute, as listed in the Skills section of the system prompt",
				"enum":        modelInvocableSkillNames(t.skills),
			},
			"args": map[string]any{
				"type":        "string",
				"description": "Optional arguments for the skill. Preserve the user's trailing constraints and modifiers verbatim.",
			},
		},
		"required": []string{"name"},
	}
}

type skillToolArgs struct {
	Name string `json:"name"`
	Args string `json:"args"`
}

func (t *SkillTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	result, err := t.ExecuteResult(ctx, rawArgs)
	return result.Text, err
}

func (t *SkillTool) ExecuteResult(ctx context.Context, rawArgs json.RawMessage) (ToolResult, error) {
	args, err := parseArgs[skillToolArgs](rawArgs)
	if err != nil {
		return ToolResult{}, err
	}
	s, ok := t.skills[args.Name]
	if !ok {
		return TextResult(fmt.Sprintf("Error: unknown skill %q. Available: %s", args.Name, strings.Join(modelInvocableSkillNames(t.skills), ", "))), nil
	}
	if !s.ModelInvocable() || isReservedSlashName(args.Name) {
		return TextResult(fmt.Sprintf("Error: skill %q cannot be invoked by the model", args.Name)), nil
	}
	if err := skilldef.ValidateTemplateArgs(s.Body, args.Args, s.Arguments); err != nil {
		return TextResult(fmt.Sprintf("Error: invalid arguments for skill %q: %s", args.Name, err)), nil
	}
	s, skillArgs, _ := withCodeReviewDefaults(s, args.Args, t.sessionEffort())
	if s.Fork {
		if t.runFork == nil {
			return TextResult(fmt.Sprintf("Error: skill %q runs as a subagent, and subagents are not available here", s.Name)), nil
		}
		out, err := t.runFork(ctx, s, skillArgs, false)
		if errors.Is(err, errTurnEnded) {
			return ToolResult{}, err
		}
		if err != nil {
			return TextResult(fmt.Sprintf("Error: skill %q could not run its subagent: %v", s.Name, err)), nil
		}
		return TextResult(out), nil
	}
	if !t.runtime.CanActivate(s.Name) {
		return TextResult(fmt.Sprintf("Error: active skill limit (%d) reached; ask the user to clear the session or disable an active skill before activating %q", maxActiveSkillPrompts, s.Name)), nil
	}
	prompt, _, activated := prepareSkillInvocation(ctx, t.engine, t.workspace, t.disableShell, t.runtime, s, skillArgs, "", gitguard.BaselineOf(t.baseline))
	if !activated && !t.runtime.IsActive(s.Name) {
		return TextResult(fmt.Sprintf("Error: active skill limit (%d) reached; ask the user to clear the session or disable an active skill before activating %q", maxActiveSkillPrompts, s.Name)), nil
	}
	if t.applyEffort != nil {
		t.applyEffort(s, t.runtime.IsTrusted(s))
	}
	if !activated {
		return TextResult(fmt.Sprintf("Skill %q is already active with the same instructions; continue using the existing skill context.", s.Name)), nil
	}
	result := TextResult(prompt)
	if rec, ok := activationRecordForEnvelope(t.runtime.ActiveRecords(), prompt); ok {
		result.skillActivation = &rec
	}
	return result, nil
}

// maxModelInvocableSkills caps the advertised skill list so the tool schema's
// name enum stays bounded alongside the system-prompt catalog; excess skills
// remain user-invocable.
const maxModelInvocableSkills = 128

// modelInvocableSkillNames returns the sorted model-invocable skill names.
// Reserved built-in names are excluded so an untrusted repo can't advertise or
// self-invoke a skill named e.g. "permissions".
func modelInvocableSkillNames(skills map[string]skilldef.Skill) []string {
	names := make([]string, 0, len(skills))
	for name, s := range skills {
		if s.ModelInvocable() && !isReservedSlashName(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) > maxModelInvocableSkills {
		names = names[:maxModelInvocableSkills]
	}
	return names
}

// hasModelInvocableSkill reports whether registering the Skill tool would
// advertise anything.
func hasModelInvocableSkill(skills map[string]skilldef.Skill) bool {
	return len(modelInvocableSkillNames(skills)) > 0
}
