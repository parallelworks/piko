package code

import (
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func TestApplyCodeReviewDefaults(t *testing.T) {
	cases := []struct {
		name     string
		args     string
		saved    settings.CodeReviewSettings
		effort   string
		wantArgs string
		wantNote string
		wantNext settings.CodeReviewSettings
	}{
		{name: "nothing saved or typed runs medium", args: "", wantArgs: "medium"},
		{name: "session effort fills a missing level", args: "123", effort: "high", wantArgs: "high 123"},
		{name: "session effort that is not a level is ignored", args: "", effort: "minimal", wantArgs: "medium"},
		{name: "typed level is remembered", args: "high 123 --fix", wantArgs: "high 123 --fix", wantNext: settings.CodeReviewSettings{Level: "high"}},
		{name: "level match ignores case", args: "XHigh", wantArgs: "xhigh", wantNext: settings.CodeReviewSettings{Level: "xhigh"}},
		{name: "med is medium", args: "med", wantArgs: "medium", wantNext: settings.CodeReviewSettings{Level: "medium"}},
		{name: "level after a flag", args: "--fix high 123", wantArgs: "high --fix 123", wantNext: settings.CodeReviewSettings{Level: "high"}},
		{name: "level before a newline", args: "high\nfocus on auth", wantArgs: "high focus on auth", wantNext: settings.CodeReviewSettings{Level: "high"}},
		{name: "saved level fills a missing one", args: "123 --fix", saved: settings.CodeReviewSettings{Level: "low"}, effort: "high", wantArgs: "low 123 --fix", wantNote: "reusing `low`", wantNext: settings.CodeReviewSettings{Level: "low"}},
		{name: "typed level replaces saved", args: "max", saved: settings.CodeReviewSettings{Level: "low"}, wantArgs: "max", wantNext: settings.CodeReviewSettings{Level: "max"}},
		{name: "a target word is not a level", args: "maximal.go", saved: settings.CodeReviewSettings{Level: "low"}, wantArgs: "low maximal.go", wantNote: "reusing `low`", wantNext: settings.CodeReviewSettings{Level: "low"}},
		{name: "ultra runs max and is not remembered", args: "ultra 123", saved: settings.CodeReviewSettings{Level: "low"}, wantArgs: "max 123", wantNote: "`ultra` runs at `max`", wantNext: settings.CodeReviewSettings{Level: "low"}},
		{name: "typed cap is remembered", args: "high --max-findings 7", wantArgs: "high --max-findings 7", wantNext: settings.CodeReviewSettings{Level: "high", MaxFindings: "7"}},
		{name: "equals form", args: "--max-findings=all", wantArgs: "medium --max-findings all", wantNext: settings.CodeReviewSettings{MaxFindings: "all"}},
		{name: "last cap wins", args: "high --max-findings 5 --max-findings default", saved: settings.CodeReviewSettings{MaxFindings: "9"}, wantArgs: "high", wantNext: settings.CodeReviewSettings{Level: "high"}},
		{name: "saved cap is appended", args: "medium", saved: settings.CodeReviewSettings{MaxFindings: "all"}, wantArgs: "medium --max-findings all", wantNote: "`--max-findings all`", wantNext: settings.CodeReviewSettings{Level: "medium", MaxFindings: "all"}},
		{name: "default forgets the cap and is removed", args: "123 --max-findings default --fix", saved: settings.CodeReviewSettings{Level: "high", MaxFindings: "9"}, wantArgs: "high 123 --fix", wantNote: "reusing `high`", wantNext: settings.CodeReviewSettings{Level: "high"}},
		{name: "a flag after the cap is not its value", args: "high --max-findings --fix", saved: settings.CodeReviewSettings{MaxFindings: "4"}, wantArgs: "high --fix --max-findings 4", wantNote: "had no effect", wantNext: settings.CodeReviewSettings{Level: "high", MaxFindings: "4"}},
		{name: "a bare cap is ignored", args: "high --max-findings", wantArgs: "high", wantNote: "Using the usual limit", wantNext: settings.CodeReviewSettings{Level: "high"}},
		{name: "invalid cap is ignored and not saved", args: "--max-findings 0", saved: settings.CodeReviewSettings{MaxFindings: "4"}, wantArgs: "medium --max-findings 4", wantNote: "had no effect", wantNext: settings.CodeReviewSettings{MaxFindings: "4"}},
		{name: "signed cap is invalid", args: "low --max-findings +5", wantArgs: "low", wantNote: "had no effect", wantNext: settings.CodeReviewSettings{Level: "low"}},
		{name: "cap is normalized", args: "low --max-findings 007", wantArgs: "low --max-findings 7", wantNext: settings.CodeReviewSettings{Level: "low", MaxFindings: "7"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, typed, _ := applyCodeReviewDefaults(tc.args, tc.saved, tc.effort)
			gotArgs, note, _ := strings.Cut(got, "\n\n(piko: ")
			if gotArgs != tc.wantArgs {
				t.Errorf("args = %q, want %q", gotArgs, tc.wantArgs)
			}
			if tc.wantNote == "" && note != "" {
				t.Errorf("note = %q, want none", note)
			}
			if !strings.Contains(note, tc.wantNote) {
				t.Errorf("note = %q, want it to mention %q", note, tc.wantNote)
			}
			if gotNext := typed.applyTo(tc.saved); gotNext != tc.wantNext {
				t.Errorf("next = %+v, want %+v", gotNext, tc.wantNext)
			}
		})
	}
}

func TestWithCodeReviewDefaultsOnlyTouchesBuiltInCodeReview(t *testing.T) {
	setTestHome(t)
	if err := settings.SaveCodeReview(func(settings.CodeReviewSettings) settings.CodeReviewSettings {
		return settings.CodeReviewSettings{Level: "high"}
	}); err != nil {
		t.Fatal(err)
	}
	builtIn := Skill{Name: codeReviewSkillName, Source: SkillSourceBuiltin}
	if _, got, remember := withCodeReviewDefaults(builtIn, "123", ""); !strings.HasPrefix(got, "high 123\n\n") || remember != nil {
		t.Errorf("built-in = %q, %+v; want saved level and nothing new to remember", got, remember)
	}
	if _, _, remember := withCodeReviewDefaults(builtIn, "low", ""); remember == nil || remember.level != "low" {
		t.Errorf("typed level remember = %+v, want low", remember)
	}
	override := Skill{Name: codeReviewSkillName, Source: SkillSourceUser}
	if _, got, remember := withCodeReviewDefaults(override, "123", ""); got != "123" || remember != nil {
		t.Errorf("user override = %q, %+v; want args unchanged", got, remember)
	}
}

func TestSaveCodeReviewKeepsTheFieldItLeavesAlone(t *testing.T) {
	setTestHome(t)
	if err := settings.SaveCodeReview(codeReviewChoice{level: "xhigh", maxFindings: "all"}.applyTo); err != nil {
		t.Fatal(err)
	}
	if err := settings.SaveCodeReview(codeReviewChoice{level: "low"}.applyTo); err != nil {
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
	skill := Skill{Name: codeReviewSkillName, Source: SkillSourceBuiltin, UserInvocable: true, Body: "Review.", ContentHash: "hash"}
	agent := NewAgent(AgentConfig{
		Client: parallelworks.NewClient("http://127.0.0.1:0"), Model: "test", SessionId: NewSessionId(), DisableTools: true,
		Skills: map[string]Skill{skill.Name: skill},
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

func TestCodeReviewRunsAsAForkAtTheTypedLevel(t *testing.T) {
	skills, _ := LoadSkillsWithDiagnostics(t.TempDir())
	review := skills[codeReviewSkillName]
	if !review.Fork {
		t.Fatal("the built-in code-review does not run as a fork")
	}
	agent, requests := newRecordingAgent(t, map[string]Skill{codeReviewSkillName: review})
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

func TestCodeReviewEffortIsTheTypedOrSavedLevel(t *testing.T) {
	cases := []struct {
		name, args, savedLevel, session, want string
	}{
		{name: "typed", args: "high 123", session: "low", want: "high"},
		{name: "ultra runs at max", args: "ultra", want: "max"},
		{name: "saved", args: "123", savedLevel: "xhigh", session: "low", want: "xhigh"},
		{name: "session effort leaves the reviewer alone", args: "123", session: "high", want: ""},
		{name: "nothing typed or saved leaves the reviewer alone", args: "123", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, effort := applyCodeReviewDefaults(tc.args, settings.CodeReviewSettings{Level: tc.savedLevel}, tc.session)
			if effort != tc.want {
				t.Errorf("effort = %q, want %q", effort, tc.want)
			}
		})
	}
}
