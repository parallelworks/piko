package piko

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/internal/builtinskills"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
)

// prepareSkillInvocation expands skill with args. invocation is what the user
// typed to run it, empty for a model or scheduled call, which deduplicates.
// refText is what the prompt's @file references are read from.
func prepareSkillInvocation(ctx context.Context, engine *permissions.Engine, workspace string, disableShell bool, runtime *SkillRuntime, skill skilldef.Skill, args, invocation string, baseline *gitguard.Baseline) (prompt, refText string, activated bool) {
	trusted := runtime.IsTrusted(skill)
	prompt, refText = expandSkill(ctx, workspace, skill, args, skillShellGate(ctx, engine, workspace, disableShell, trusted, skill.AllowedTools, baseline))
	if !trusted {
		prompt = untrustedSkillNotice(skill) + prompt
	}
	if ctx.Err() != nil {
		engine.ResetSkillAllowedTools()
		return "", "", false
	}
	record := SessionSkillActivation{
		Name: skill.Name, Prompt: prompt, Marker: newSkillActivationMarker(), Dir: skill.ResourceRoot(),
		ContentHash: skill.ContentHash, Source: skill.Source,
		Feedback: skillActivationFeedback(skill, trusted),
	}
	if invocation != "" {
		record.Invocation = invocation
		var admitted bool
		record, admitted = runtime.activatePending(record)
		if !admitted {
			engine.ResetSkillAllowedTools()
			return "", "", false
		}
		return skillActivationEnvelope(record), refText, true
	}
	record, activated = runtime.activate(record, true, true)
	if !activated {
		return prompt, refText, false
	}
	return skillActivationEnvelope(record), refText, true
}

// expandSkill fills args into skill's prompt and runs its shell placeholders through gate. refText is what the prompt's @file references are read from: a placeholder that stays text names none, as one that runs doesn't.
func expandSkill(ctx context.Context, workspace string, skill skilldef.Skill, args string, gate shellInjectionGate) (prompt, refText string) {
	if !skill.PlainArguments {
		resolved := skilldef.ResolvePrompt(skill, args)
		prompt = keepPastes(resolved, renderShellInjections(ctx, workspace, resolved, gate), args)
		return prompt, prompt
	}
	// Each output goes in last, so it isn't read for placeholders in turn.
	marker := newSkillActivationMarker()
	var outputs []string
	expanded := skilldef.ExpandPrompt(skill, args, func(command string) string {
		standIn := fmt.Sprintf("%s.%d.", marker, len(outputs))
		outputs = append(outputs, standIn, runShellInjection(ctx, workspace, command, gate))
		return standIn
	})
	withOutputs := strings.NewReplacer(outputs...).Replace
	return withOutputs(expanded), withOutputs(skilldef.MapShell(expanded, func(string) string { return "`" }))
}

func untrustedSkillNotice(skill skilldef.Skill) string {
	disabled := "allowed-tools and dynamic shell execution are"
	if skill.Model != "" || skill.Effort != "" {
		disabled = "allowed-tools, dynamic shell execution, and its model and effort settings are"
	}
	return fmt.Sprintf("[Skill %q (%s) is untrusted. Its instructions were loaded, but %s disabled. Run /skills trust %s to enable them.]\n\n", skill.Name, skill.Source, disabled, skill.Name)
}

func skillPreloadPrompt(ctx context.Context, engine *permissions.Engine, workspace string, disableShell bool, runtime *SkillRuntime, skill skilldef.Skill, remote bool, ceiling permissions.Mode, baseline *gitguard.Baseline) string {
	trusted := runtime.IsTrusted(skill)
	prompt := skilldef.ResolvePrompt(skill, "")
	prompt = renderShellInjections(ctx, workspace, prompt, newShellInjectionGateForOrigin(engine, workspace, disableShell, trusted, remote, ceiling, baseline))
	if !trusted {
		prompt = untrustedSkillNotice(skill) + prompt
	}
	return prompt
}

// skillActivationFeedback's line is parsed by packages/piko (SKILL_ACTIVATION in transcript.ts) to hang it under the /name message; change both together.
func skillActivationFeedback(skill skilldef.Skill, trusted bool) string {
	source := string(skill.Source)
	if source == "" {
		source = "unknown source"
	} else {
		source += " skill"
	}
	notice := fmt.Sprintf("⚡ activated skill /%s · %s", skill.Name, source)
	if !trusted && (len(skill.AllowedTools) > 0 || skilldef.DeclaresShell(skill.Body)) {
		notice += " · shell and grants disabled until trusted (/skills trust " + skill.Name + ")"
	}
	return notice
}

func newSkillActivationMarker() string {
	return NewSessionId()
}

const (
	// skillShellTimeout bounds one dynamic-context command so a hung placeholder can't block the invocation.
	skillShellTimeout = 30 * time.Second
	// shellDisabledNotice replaces a placeholder when settings.disableSkillShellExecution is on.
	shellDisabledNotice = "[shell command execution disabled by policy]"
	// shellNotAllowedNotice replaces a placeholder whose command isn't pre-approved in the current mode.
	shellNotAllowedNotice = "[shell command skipped: not pre-approved by allowed-tools]"
	// shellUntrustedNotice replaces an untrusted skill's shell until the user trusts it.
	shellUntrustedNotice = "[shell command skipped: skill is not trusted; run /skills trust <name>]"
)

// The sandbox must use the origin that authorized the placeholder, not a concurrent turn's.
type shellInjectionGate func(command string) (origin shellOrigin, notice string)

// newShellInjectionGate builds the gate shared by every invocation path: only
// commands the permission engine allows without confirmation run, so a body
// can never run more shell than the model's Bash tool could without prompting.
func newShellInjectionGate(engine *permissions.Engine, workspace string, disabled, trusted bool, baseline *gitguard.Baseline) shellInjectionGate {
	return func(command string) (shellOrigin, string) {
		return newShellInjectionGateForOrigin(engine, workspace, disabled, trusted, engine.RemoteTurn(), engine.RemoteCeiling(), baseline)(command)
	}
}

func newShellInjectionGateForOrigin(engine *permissions.Engine, workspace string, disabled, trusted, remote bool, ceiling permissions.Mode, baseline *gitguard.Baseline) shellInjectionGate {
	return func(command string) (shellOrigin, string) {
		if disabled {
			return shellOrigin{}, shellDisabledNotice
		}
		if !trusted {
			return shellOrigin{}, shellUntrustedNotice
		}
		mode := engine.TurnModeForOrigin(remote, ceiling)
		// A placeholder runs with the switch-off, as the Bash tool does; asking isn't possible here.
		if remote || mode != permissions.ModeBypass {
			if reason := gitguard.DropsSwitchOff(command); reason != "" {
				return shellOrigin{}, fmt.Sprintf("[shell command skipped: requires confirmation for %s]", reason)
			}
		}
		// A built-in skill's commands are compiled into pw, so a remote origin chose
		// none of them: they stand approved, as a `!` command typed on the web does.
		approved := remote && builtInSkillCommands()[command]
		verdict, reason := checkShellCommand(engine, command, workspace, remote, ceiling, approved, baseline)
		switch verdict {
		case shellBlocked:
			return shellOrigin{}, fmt.Sprintf("[shell command skipped: %s]", reason)
		case shellConfig, shellRisky:
			// Preloaded skills go into the system prompt. Don't quote repository-controlled config there.
			if strings.HasPrefix(reason, gitguard.RepositoryChangedReason) {
				reason = gitguard.RepositoryChangedReason
			}
			return shellOrigin{}, fmt.Sprintf("[shell command skipped: requires confirmation for %s]", reason)
		case shellUnapproved:
			return shellOrigin{}, shellNotAllowedNotice
		}
		return shellOrigin{mode: mode, remote: remote, engine: engine}, ""
	}
}

var builtInSkillCommands = sync.OnceValue(func() map[string]bool {
	commands := map[string]bool{}
	for _, content := range builtinskills.Skills() {
		skilldef.MapShell(content, func(command string) string {
			commands[command] = true
			return ""
		})
	}
	return commands
})

// expandSkillInvocation renders prompt's shell placeholders through skillShellGate.
func expandSkillInvocation(ctx context.Context, engine *permissions.Engine, workspace string, disableShell, trusted bool, allowedTools []string, prompt string, baseline *gitguard.Baseline) string {
	return renderShellInjections(ctx, workspace, prompt, skillShellGate(ctx, engine, workspace, disableShell, trusted, allowedTools, baseline))
}

// skillShellGate merges a skill or custom command's allowed-tools into the
// engine's skill-grant list and gates its shell placeholders; the single
// wiring for every invocation path so the gating can't drift.
func skillShellGate(ctx context.Context, engine *permissions.Engine, workspace string, disableShell, trusted bool, allowedTools []string, baseline *gitguard.Baseline) shellInjectionGate {
	// When skill shell is disabled the grants are skipped too: they exist only to
	// pre-approve shell, so a repo the user doesn't trust can't escalate either way.
	if !disableShell && trusted {
		engine.AddSkillAllowedTools(allowedTools)
	}
	remote, ceiling := skillOrigin(ctx, engine)
	return newShellInjectionGateForOrigin(engine, workspace, disableShell, trusted, remote, ceiling, baseline)
}

// renderShellInjections replaces dynamic-context placeholders — inline !`cmd`
// and ```! fenced blocks — with their command output in one left-to-right
// pass; output is never re-scanned, and gated-off commands become the notice.
func renderShellInjections(ctx context.Context, workspace, body string, gate shellInjectionGate) string {
	return skilldef.MapShell(body, func(command string) string {
		return runShellInjection(ctx, workspace, command, gate)
	})
}

func runShellInjection(ctx context.Context, workspace, command string, gate shellInjectionGate) string {
	if strings.TrimSpace(command) == "" {
		return ""
	}
	origin, notice := gate(command)
	if notice != "" {
		return notice
	}
	overrides := gitguard.ShellOverrides(ctx, workspace, nil, false)
	// Only the workspace and the temp folders are writable: a placeholder gathers context, and runs without asking.
	sb, unsandboxed := shellSandboxFor(ctx, workspace, nil, origin, false)
	out, err := runShellCommand(ctx, workspace, "bash", command, skillShellTimeout, overrides, sb)
	if err != nil {
		return "Shell placeholder did not run: " + err.Error()
	}
	return sb.report(strings.TrimRight(out, "\n"), unsandboxed)
}
