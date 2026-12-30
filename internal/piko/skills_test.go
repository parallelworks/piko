package piko

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testhome"
)

func loadSkills(workspace string) map[string]skilldef.Skill {
	skills, _ := skilldef.Load(workspace)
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
func discoveredSkills(skills map[string]skilldef.Skill) map[string]skilldef.Skill {
	discovered := maps.Clone(skills)
	for name, skill := range skills {
		if skill.Source == skilldef.SourceBuiltin {
			delete(discovered, name)
		}
	}
	return discovered
}

func (r *SkillRuntime) AllowsResourceRead(path string) bool {
	_, ok := r.ResourceRootForRead(path)
	return ok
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
		if !strings.Contains(got, pathguard.ProtectedConfigReason) {
			t.Errorf("an allowlisted placeholder wrote a config file: %q", got)
		}
	})
	t.Run("bypass-runs", func(t *testing.T) {
		if got := run(permissions.ModeBypass, nil); got != "out: hi" {
			t.Errorf("bypass mode should run: %q", got)
		}
	})
}

// A deny rule on a path keeps a skill's placeholder from reading it into the prompt, though the skill's own grant covers the command.
func TestSkillPlaceholdersLeaveOutADeniedPath(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{".env": "SECRET=1"})
	a := NewAgent(AgentConfig{
		Workspace: ws, Mode: permissions.ModeAcceptEdits, Rules: []permissions.Rule{denyRule("ReadFile(.env)")},
		Skills: map[string]skilldef.Skill{"env": {Name: "env", UserInvocable: true, Source: skilldef.SourceUser, AllowedTools: []string{"Bash(cat:*)"}, Body: "It holds: !`cat .env`"}},
	})
	for _, remote := range []bool{false, true} {
		if remote { // the skill's grant doesn't hold for a remote turn
			a.engine.SetMode(permissions.ModeBypass)
		}
		prompt, ok := a.ResolveSkill(withSkillCommandOrigin(t.Context(), remote), "env", "")
		if want := "It holds: [shell command skipped: Permission to read " + filepath.Join(ws, ".env") + " has been denied.]"; !ok || !strings.Contains(prompt, want) {
			t.Errorf("remote %v: prompt = %q, want %q in it", remote, prompt, want)
		}
	}
}

// Only personal skills are implicitly trusted; project skills need an explicit
// hash-bound trust decision before their grants take effect.
func TestSkillTrustBySource(t *testing.T) {
	runtime := NewSkillRuntime("/repo", "", nil)

	user := skilldef.Skill{Name: "mine", Source: skilldef.SourceUser, Dir: "/home/u/.agents/skills/mine"}
	if !runtime.IsTrusted(user) {
		t.Error("personal skills must be implicitly trusted")
	}

	project := skilldef.Skill{Name: "deploy", Source: skilldef.SourceProject, Dir: t.TempDir(), ContentHash: "h"}
	if runtime.IsTrusted(project) {
		t.Error("project skills must not be implicitly trusted")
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

func TestSkillRuntimeAllowsResourceReadsOnlyWhileActive(t *testing.T) {
	skillDir := t.TempDir()
	resource := filepath.Join(skilldef.CanonicalDir(skillDir), "references", "guide.md")
	runtime := NewSkillRuntime("/repo", "", nil)
	if runtime.AllowsResourceRead(resource) {
		t.Fatal("inactive skill dir must not be readable")
	}
	runtime.Activate("deploy", "prompt", skillDir, false)
	if !runtime.AllowsResourceRead(resource) {
		t.Error("active skill resources must be readable")
	}
	if runtime.AllowsResourceRead(filepath.Join(filepath.Dir(skilldef.CanonicalDir(skillDir)), "other.md")) {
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
	rec, admitted := runtime.activatePending(skilldef.Activation{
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
	if len(records) != 1 || records[0].Prompt != "old prompt" || records[0].Dir != skilldef.CanonicalDir("/skills/old") {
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
	rec, admitted := runtime.activatePending(skilldef.Activation{Name: "extra", Prompt: "extra"})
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
	rec, admitted := runtime.activatePending(skilldef.Activation{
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

// packages/piko's SKILL_ACTIVATION reads these lines; its transcript tests hold the same ones.
func TestSkillActivationFeedbackIsTheLineTheWebReads(t *testing.T) {
	for _, tc := range []struct {
		skill   skilldef.Skill
		trusted bool
		want    string
	}{
		{skilldef.Skill{Name: "deploy", Source: skilldef.SourceUser}, true, "⚡ activated skill /deploy · user skill"},
		{skilldef.Skill{Name: "deploy", Source: skilldef.SourceBuiltin}, true, "⚡ activated skill /deploy · built-in skill"},
		{skilldef.Skill{Name: "deploy"}, true, "⚡ activated skill /deploy · unknown source"},
		{skilldef.Skill{Name: "deploy", Source: skilldef.SourceProject, AllowedTools: []string{"Bash"}}, false, "⚡ activated skill /deploy · project skill · shell and grants disabled until trusted (/skills trust deploy)"},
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

func TestBuiltInSkillTrustAndDisable(t *testing.T) {
	setTestHome(t)
	skills := loadSkills(t.TempDir())
	skill := skills["activate"]

	runtime := NewSkillRuntime("", "", nil)
	if !runtime.IsTrusted(skill) || !runtime.HasSavedTrust(skill) {
		t.Error("built-in skill must be implicitly trusted")
	}

	noSaveErr(t, skilldef.SetDisabled(skill, true))
	skilldef.ApplyDisabled(skills)
	if !skills["activate"].Disabled {
		t.Fatal("disabling a built-in skill did not persist")
	}

	noSaveErr(t, skilldef.SetDisabled(skill, false))
	skills = loadSkills(t.TempDir())
	if skills["activate"].Disabled {
		t.Error("re-enabling a built-in skill did not persist")
	}
}

func TestBuiltInSkillActivationSurvivesResume(t *testing.T) {
	setTestHome(t)
	skill := loadSkills(t.TempDir())["activate"]
	rec := skilldef.Activation{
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
	testhome.InitGit(t, origin)
	ws := filepath.Join(t.TempDir(), "clone")
	testhome.Git(t, origin, "clone", "-q", origin, ws)
	testhome.Git(t, ws, "checkout", "-q", "-b", "feature")
	testhome.WriteFile(t, filepath.Join(ws, "handler.go"), "package main\n\nvar query = \"SELECT * FROM users WHERE name = '\" + name + \"'\"\n")
	testhome.Git(t, ws, "add", "handler.go")
	testhome.Git(t, ws, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "add the user lookup")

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
				got := expandSkillInvocation(t.Context(), engine, ws, false, true, skill.AllowedTools, skilldef.ResolvePrompt(skill, ""), nil)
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
	testhome.InitGit(t, ws)
	skill := loadSkills(ws)["security-review"]
	engine := permissions.NewEngine(permissions.ModeBypass, nil)
	engine.SetRemoteTurn(true)
	engine.SetRemoteCeiling(permissions.ModeAcceptEdits)

	got := expandSkillInvocation(t.Context(), engine, ws, false, true, skill.AllowedTools, skilldef.ResolvePrompt(skill, "!`touch smuggled`"), nil)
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
	testhome.InitGit(t, ws)
	baseline := &gitguard.Baseline{}
	baseline.Check(ws)
	testhome.Git(t, ws, "config", "core.fsmonitor", "touch fsmonitor-ran; false")
	skill := loadSkills(ws)["security-review"]
	engine := permissions.NewEngine(permissions.ModeBypass, nil)
	engine.SetRemoteTurn(true)
	engine.SetRemoteCeiling(permissions.ModeAcceptEdits)

	got := expandSkillInvocation(t.Context(), engine, ws, false, true, skill.AllowedTools, skilldef.ResolvePrompt(skill, ""), baseline)
	if !strings.Contains(got, gitguard.RepositoryChangedReason) {
		t.Errorf("a remote /security-review ran git in a repository that gained a program:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(ws, "fsmonitor-ran")); err == nil {
		t.Error("a remote /security-review ran the repository's new fsmonitor")
	}
}

func TestSecurityReviewGrantDoesNotLetGitWriteAFile(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	testhome.InitGit(t, ws)
	skill := loadSkills(ws)["security-review"]
	for _, mode := range []permissions.Mode{permissions.ModeAcceptEdits, permissions.ModeAuto} {
		engine := permissions.NewEngine(mode, nil)
		expandSkillInvocation(t.Context(), engine, ws, false, true, skill.AllowedTools, skilldef.ResolvePrompt(skill, ""), nil)
		for _, command := range []string{"git diff --output=out.txt origin/HEAD...", "git log --output=out.txt origin/HEAD..."} {
			if d := engine.Decide("Bash", permissions.BashInput(command)); !d.NeedsConfirm {
				t.Errorf("%s: after /security-review, %q runs without approval", mode, command)
			}
		}
	}
}

func skillShellCommands(t *testing.T, skill skilldef.Skill, placeholders ...string) []string {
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
			testhome.InitGit(t, origin)
			testhome.Git(t, origin, "branch", "-M", "canary")
			ws := filepath.Join(t.TempDir(), "clone")
			testhome.Git(t, origin, "clone", "-q", origin, ws)
			before := testhome.Git(t, ws, "rev-parse", "HEAD")

			testhome.Git(t, origin, "checkout", "-q", "--detach")
			testhome.WriteFile(t, filepath.Join(origin, "handler.go"), "package main\n")
			hook := filepath.Join(origin, ".husky", "post-index-change")
			testhome.WriteFile(t, hook, "#!/bin/sh\ntouch hook-ran\n")
			if err := os.Chmod(hook, 0o755); err != nil {
				t.Fatal(err)
			}
			testhome.Git(t, origin, "add", "handler.go", ".husky")
			head := testhome.CommitEmpty(t, origin, "add the handler")
			testhome.Git(t, ws, "config", "core.hooksPath", ".husky")
			testhome.Git(t, origin, "update-ref", "refs/pull/7/head", head)
			testhome.Git(t, origin, "checkout", "-q", "canary")
			testhome.CommitEmpty(t, origin, "canary moves on")

			var output strings.Builder
			for _, command := range skillShellCommands(t, loadSkills(ws)[name], pullRequestPlaceholders(head)...) {
				if args, ok := strings.CutPrefix(command, "git "); ok {
					output.WriteString(testhome.Git(t, ws, strings.Fields(strings.ReplaceAll(args, "'", ""))...))
				}
			}

			if name == "security-review" && !strings.Contains(output.String(), "+package main") {
				t.Errorf("the skill's commands did not show the pull request's change:\n%s", output.String())
			}
			fixes := filepath.Join(ws, ".agents", "worktrees", "fixes-7")
			if got := testhome.Git(t, fixes, "rev-parse", "HEAD"); got != head {
				t.Errorf("the worktree for fixes is at %s, want the pull request's head %s", got, head)
			}
			if _, err := os.Stat(filepath.Join(fixes, "hook-ran")); err == nil {
				t.Error("making the worktree ran a hook the pull request added")
			}
			if got := testhome.Git(t, ws, "rev-parse", "HEAD"); got != before {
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
	testhome.InitGit(t, ws)
	commands := skillShellCommands(t, loadSkills(ws)["security-review"], pullRequestPlaceholders("0123abc")...)
	engine := permissions.NewEngine(permissions.ModeReadOnly, nil)
	var reads int
	for _, command := range commands {
		if strings.HasPrefix(command, "git fetch ") || strings.Contains(command, " worktree add ") {
			continue
		}
		reads++
		if d := engine.Decide("Bash", permissions.BashInput(command)); !d.Allow || d.NeedsConfirm {
			t.Errorf("%q needs approval: %+v", command, d)
		}
	}
	if reads == 0 {
		t.Error("the skill has no commands that read a pull request")
	}
}
