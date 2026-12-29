package piko

import (
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestWithCodeReviewDefaultsOnlyTouchesBuiltInCodeReview(t *testing.T) {
	setTestHome(t)
	if err := settings.SaveCodeReview(func(settings.CodeReviewSettings) settings.CodeReviewSettings {
		return settings.CodeReviewSettings{Level: "high"}
	}); err != nil {
		t.Fatal(err)
	}
	builtIn := skilldef.Skill{Name: codeReviewSkillName, Source: skilldef.SourceBuiltin}
	if _, got, remember := withCodeReviewDefaults(builtIn, "123", ""); !strings.HasPrefix(got, "high 123\n\n") || remember != nil {
		t.Errorf("built-in = %q, remember = %t; want saved level and nothing new to remember", got, remember != nil)
	}
	if _, _, remember := withCodeReviewDefaults(builtIn, "low", ""); remember == nil || remember(settings.CodeReviewSettings{}).Level != "low" {
		t.Error("typed level was not remembered as low")
	}
	override := skilldef.Skill{Name: codeReviewSkillName, Source: skilldef.SourceUser}
	if _, got, remember := withCodeReviewDefaults(override, "123", ""); got != "123" || remember != nil {
		t.Errorf("user override = %q, remember = %t; want args unchanged", got, remember != nil)
	}
}

func TestSaveCodeReviewKeepsTheFieldItLeavesAlone(t *testing.T) {
	setTestHome(t)
	builtIn := skilldef.Skill{Name: codeReviewSkillName, Source: skilldef.SourceBuiltin}
	_, _, setLevel := withCodeReviewDefaults(builtIn, "low", "")
	_, _, setBoth := withCodeReviewDefaults(builtIn, "xhigh --max-findings all", "")
	if setLevel == nil || setBoth == nil {
		t.Fatal("expected both invocations to change the saved defaults")
	}
	if err := settings.SaveCodeReview(setBoth); err != nil {
		t.Fatal(err)
	}
	if err := settings.SaveCodeReview(setLevel); err != nil {
		t.Fatal(err)
	}
	want := settings.CodeReviewSettings{Level: "low", MaxFindings: "all"}
	if got := settings.LoadCode().CodeReview; got == nil || *got != want {
		t.Fatalf("saved = %+v, want %+v", got, want)
	}
	if err := settings.SaveCodeReview(func(settings.CodeReviewSettings) settings.CodeReviewSettings {
		return settings.CodeReviewSettings{}
	}); err != nil {
		t.Fatal(err)
	}
	if got := settings.LoadCode().CodeReview; got != nil {
		t.Fatalf("cleared = %+v, want nil", got)
	}
}

func TestResolveSkillRemembersTheTypedLevelAndRecordsWhatWasTyped(t *testing.T) {
	setTestHome(t)
	skill := skilldef.Skill{Name: codeReviewSkillName, Source: skilldef.SourceBuiltin, UserInvocable: true, Body: "Review.", ContentHash: "hash"}
	agent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient("http://127.0.0.1:0"), Model: "test", SessionId: NewSessionId(), DisableTools: true,
		Skills: map[string]skilldef.Skill{skill.Name: skill},
	})
	if _, ok := agent.ResolveSkill(t.Context(), skill.Name, "high 123"); !ok {
		t.Fatal("ResolveSkill did not resolve the built-in code-review")
	}
	if got := settings.LoadCode().CodeReview; got == nil || got.Level != "high" {
		t.Fatalf("saved = %+v, want the typed level", got)
	}
	prompt, ok := agent.ResolveSkill(t.Context(), skill.Name, "123")
	if !ok || !strings.Contains(prompt, "ARGUMENTS: high 123") {
		t.Fatalf("prompt = %q, want the saved level filled in", prompt)
	}
	rec, found := activationRecordForEnvelope(agent.skillRuntime.ActiveRecords(), prompt)
	if !found || rec.Invocation != "/code-review 123" {
		t.Fatalf("invocation = %q (found %v), want what the user typed", rec.Invocation, found)
	}
}

func TestCodeReviewNonUserInvocationsDoNotSaveDefaults(t *testing.T) {
	skill := skilldef.Skill{Name: codeReviewSkillName, Source: skilldef.SourceBuiltin, Description: "Review.", Body: "Review $ARGUMENTS.", Fork: true}
	skills := map[string]skilldef.Skill{skill.Name: skill}
	agent, requests := newRecordingAgent(t, skills)
	saved := settings.CodeReviewSettings{Level: "high"}
	if err := settings.SaveCodeReview(func(settings.CodeReviewSettings) settings.CodeReviewSettings { return saved }); err != nil {
		t.Fatal(err)
	}
	prompt := agent.ResolveScheduledPrompt(t.Context(), skill.Name, "42 --max-findings 3", "/code-review 42 --max-findings 3")
	if !strings.Contains(prompt, "high 42 --max-findings 3") {
		t.Fatalf("scheduled review did not use the saved level: %q", prompt)
	}
	tool := SkillTool{skills: skills, runFork: agent.runForkedSkill}
	if _, err := tool.Execute(t.Context(), []byte(`{"name":"code-review","args":"low 42"}`)); err != nil {
		t.Fatal(err)
	}
	if got := requests(); len(got) != 1 || got[0].Effort != "low" {
		t.Fatalf("model-invoked review = %+v, want one request at low effort", got)
	}
	if got := settings.LoadCode().CodeReview; got == nil || *got != saved {
		t.Fatalf("saved = %+v, want unchanged defaults %+v", got, saved)
	}
}

func TestCodeReviewRunsAsAForkAtTheTypedLevel(t *testing.T) {
	setTestHome(t)
	skills, _ := skilldef.Load(t.TempDir())
	review := skills[codeReviewSkillName]
	if !review.Fork {
		t.Fatal("the built-in code-review does not run as a fork")
	}
	agent, requests := newRecordingAgent(t, map[string]skilldef.Skill{codeReviewSkillName: review})
	prompt, ok := agent.ResolveSkill(t.Context(), codeReviewSkillName, "xhigh 123")
	if !ok {
		t.Fatal("code-review did not resolve")
	}
	if _, err := agent.RunTurn(t.Context(), prompt); err != nil {
		t.Fatal(err)
	}
	got := requests()
	if len(got) < 2 {
		t.Fatalf("got %d requests, want the review subagent's and the invoking turn's", len(got))
	}
	if child := got[0]; child.Effort != "xhigh" || !strings.Contains(child.text(), "xhigh 123") {
		t.Errorf("review subagent effort=%q, want xhigh with the typed arguments in its task", child.Effort)
	}
	if main := got[len(got)-1]; main.Effort != serverapi.DefaultEffort {
		t.Errorf("invoking turn effort = %q; the level belongs to the review subagent", main.Effort)
	}
}

func TestCodeReviewGetsAPasteThatFollowsMaxFindings(t *testing.T) {
	for _, flag := range []string{"--max-findings ", "--max-findings="} {
		t.Run(flag, func(t *testing.T) {
			rig := newPasteRig(t)
			id := rig.newSession(t)
			runner := rig.runner(t, id)
			saved, err := runner.SaveTextAttachment("pasted diff\nits second line\n")
			require.NoError(t, err)
			_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "/code-review high "+flag+saved.Placeholder, refsTo(saved)))
			require.NotNil(t, done)
			var started serverapi.StreamEvent
			testwait.For(t, "the review to start", func() (ok bool) {
				started, ok = emittedEvent(rig.server.get(id), "subagent_start")
				return ok
			})
			require.Contains(t, started.Args, "high pasted diff\nits second line\n")
			require.Contains(t, started.Args, "`--max-findings` had no effect")
		})
	}
}
