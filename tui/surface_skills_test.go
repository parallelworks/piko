package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func skillsTestStatus() SkillsStatus {
	return SkillsStatus{
		Skills: []SkillInfo{
			{Name: "code-review", Description: "Review the current diff for correctness bugs.", Source: "built-in", UserInvocable: true, ModelInvocable: true, Tokens: 240},
			{Name: "deploy", ArgumentHint: "<env>", Description: "Deploy the app, running the release checklist first.", Source: "project", Path: "/repo/.agents/skills/deploy", UserInvocable: true, ModelInvocable: true, Trust: serverapi.SkillTrustRequired, AllowedTools: []string{"Bash(git status:*)"}, DynamicShell: true, Tokens: 1234},
			{Name: "notes", Description: "Keep notes.", Source: "user", Path: "/home/me/.agents/skills/notes", Disabled: true, UserInvocable: true, Tokens: 15},
			{Name: "setup-env", Command: true, Description: "Set up the env.", Source: "project", Path: "/repo/.agents/commands/setup-env.md", UserInvocable: true, Trust: serverapi.SkillTrustRequired, DynamicShell: true},
		},
		Problems: []serverapi.SkillProblem{
			{Path: "/repo/.agents/skills/broken/SKILL.md", Reason: "yaml: line 2: did not find expected node content"},
			{Path: "/repo/.agents/skills/deploy/SKILL.md", Reason: `unknown field "when" ignored`},
		},
	}
}

func skillsBrowser(t *testing.T, stub *stubAgent) *skillsSurface {
	t.Helper()
	s := newSkillsSurface(t.Context(), stub)
	s.view(80, 30)
	return s
}

// pressSkills sends a key to the browser and runs the change it starts, as the tea runtime would.
func pressSkills(t *testing.T, s *skillsSurface, k tea.KeyPressMsg) {
	t.Helper()
	if _, cmd := s.update(k); cmd != nil {
		s.update(cmd())
	}
}

func selectSkill(t *testing.T, s *skillsSurface, name string) {
	t.Helper()
	i := slices.IndexFunc(s.shown, func(sk SkillInfo) bool { return sk.Name == name })
	if i < 0 {
		t.Fatalf("%s is not listed", name)
	}
	s.cursor = i
}

func TestSkillsBrowserTogglesASkillWithEnterOrSpace(t *testing.T) {
	for key, k := range map[string]tea.KeyPressMsg{"enter": {Code: tea.KeyEnter}, "space": {Code: ' ', Text: " "}} {
		t.Run(key, func(t *testing.T) {
			stub := &stubAgent{skillsStatus: skillsTestStatus(), slashResult: "Enabled skill /notes."}
			s := skillsBrowser(t, stub)
			selectSkill(t, s, "notes")
			stub.skillsStatus = skillsTestStatus()
			stub.skillsStatus.Skills[2].Disabled = false
			pressSkills(t, s, k)
			if !slices.Equal(stub.slashCalls, []string{"skills enable notes"}) {
				t.Fatalf("ran %q, want skills enable notes", stub.slashCalls)
			}
			v := ansi.Strip(s.view(80, 30))
			if !strings.Contains(v, pickerPointer+"✔ notes") || !strings.Contains(v, "Enabled skill /notes.") {
				t.Fatalf("the list does not show the change and its answer:\n%s", v)
			}
		})
	}
}

func TestSkillsBrowserLeavesACustomCommandOn(t *testing.T) {
	stub := &stubAgent{skillsStatus: skillsTestStatus()}
	s := skillsBrowser(t, stub)
	selectSkill(t, s, "setup-env")
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(stub.slashCalls) != 0 || !strings.Contains(ansi.Strip(s.view(80, 30)), "A custom command can't be turned off.") {
		t.Fatalf("toggling a command ran %q", stub.slashCalls)
	}
}

// The daemon refuses a change while any turn runs, and the browser says so instead of looking changed.
func TestSkillsBrowserShowsARefusedChange(t *testing.T) {
	refusal := "A root or subagent turn is still running; wait for every agent to finish before changing skill state."
	stub := &stubAgent{skillsStatus: skillsTestStatus(), slashResult: refusal}
	s := skillsBrowser(t, stub)
	selectSkill(t, s, "deploy")
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyEnter})
	v := ansi.Strip(s.view(80, 30))
	if !strings.Contains(v, pickerPointer+"✔ deploy") || !strings.Contains(strings.Join(strings.Fields(v), " "), refusal) {
		t.Fatalf("the refusal is missing or the row changed:\n%s", v)
	}
}

func TestSkillsBrowserDetailsOfferOnlyTheChangesThatApply(t *testing.T) {
	for _, tc := range []struct {
		skill SkillInfo
		want  []string
	}{
		{SkillInfo{Name: "a", Trust: serverapi.SkillTrustRequired}, []string{"Disable", "Trust"}},
		{SkillInfo{Name: "a", Trust: serverapi.SkillTrustSaved}, []string{"Disable", "Untrust"}},
		{SkillInfo{Name: "a", Trust: serverapi.SkillTrustImplicit}, []string{"Disable"}},
		{SkillInfo{Name: "a", Disabled: true}, []string{"Enable"}},
		{SkillInfo{Name: "a", Command: true, Trust: serverapi.SkillTrustRequired}, []string{"Trust"}},
		{SkillInfo{Name: "a", Command: true, Trust: serverapi.SkillTrustImplicit}, nil},
	} {
		if got := skillActions(tc.skill); !slices.Equal(got, tc.want) {
			t.Errorf("%+v offers %q, want %q", tc.skill, got, tc.want)
		}
	}
}

func TestSkillsBrowserTrustsFromTheDetails(t *testing.T) {
	stub := &stubAgent{skillsStatus: skillsTestStatus()}
	s := skillsBrowser(t, stub)
	selectSkill(t, s, "deploy")
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyRight})
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(stub.slashCalls) != 0 {
		t.Fatalf("enter with no action selected ran %q", stub.slashCalls)
	}
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyDown})
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyDown})
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !slices.Equal(stub.slashCalls, []string{"skills trust deploy"}) {
		t.Fatalf("ran %q, want skills trust deploy", stub.slashCalls)
	}
}

// On a short terminal ↓ scrolls the details to their end, then moves onto the actions, the only time enter applies.
func TestSkillsBrowserDetailsScrollThenReachTheActions(t *testing.T) {
	s := skillsBrowser(t, &stubAgent{skillsStatus: skillsTestStatus()})
	selectSkill(t, s, "deploy")
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyRight})
	v := ansi.Strip(s.view(80, 16))
	if !strings.Contains(v, "  Disable") || strings.Contains(v, "release checklist") || strings.Contains(v, "enter apply") {
		t.Fatalf("the details opened with an action selected or nothing to scroll:\n%s", v)
	}
	sawDescription := false
	for range 20 {
		pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyDown})
		v = ansi.Strip(s.view(80, 16))
		sawDescription = sawDescription || strings.Contains(v, "release checklist")
		if strings.Contains(v, pickerPointer+"Disable") {
			break
		}
	}
	if !sawDescription || !strings.Contains(v, pickerPointer+"Disable") || !strings.Contains(v, "enter apply") {
		t.Fatalf("↓ did not scroll to the description and then select an action:\n%s", v)
	}
}

// A problem inside a listed skill shows in its details; one no listed skill owns shows under the list.
func TestSkillsBrowserPlacesEachProblem(t *testing.T) {
	s := skillsBrowser(t, &stubAgent{skillsStatus: skillsTestStatus()})
	list := ansi.Strip(s.view(80, 30))
	if !strings.Contains(list, "broken/SKILL.md") || strings.Contains(list, "deploy/SKILL.md") {
		t.Errorf("the list shows the wrong problems:\n%s", list)
	}
	selectSkill(t, s, "deploy")
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyRight})
	detail := ansi.Strip(s.view(80, 30))
	if !strings.Contains(detail, `unknown field "when" ignored`) || strings.Contains(detail, "broken/SKILL.md") {
		t.Errorf("the details show the wrong problems:\n%s", detail)
	}
}

func TestSkillsBrowserFiltersAndSorts(t *testing.T) {
	s := skillsBrowser(t, &stubAgent{skillsStatus: skillsTestStatus()})
	names := func() []string {
		var out []string
		for _, sk := range s.shown {
			out = append(out, sk.Name)
		}
		return out
	}
	if got := names(); !slices.Equal(got, []string{"code-review", "deploy", "setup-env", "notes"}) {
		t.Errorf("by source = %q", got)
	}
	pressSkills(t, s, tea.KeyPressMsg{Code: 't', Text: "t"})
	if got := names(); !slices.Equal(got, []string{"deploy", "code-review", "notes", "setup-env"}) {
		t.Errorf("by tokens = %q", got)
	}
	// Typing moves into the search box, so a later t is text.
	for _, r := range "set" {
		pressSkills(t, s, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if got := names(); s.query() != "set" || !slices.Equal(got, []string{"setup-env"}) {
		t.Errorf("searching %q lists %q", s.query(), got)
	}
}

// A reload that reorders the list leaves the cursor, and open details, on the skill the user picked.
func TestSkillsBrowserKeepsItsSkillWhenTheListChanges(t *testing.T) {
	stub := &stubAgent{skillsStatus: skillsTestStatus()}
	s := skillsBrowser(t, stub)
	selectSkill(t, s, "deploy")
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyRight})
	stub.skillsStatus = skillsTestStatus()
	stub.skillsStatus.Skills = append(stub.skillsStatus.Skills, SkillInfo{Name: "aaa", Source: "built-in"})
	s.update(CommandsChangedMsg{})
	if sk, _ := s.current(); sk.Name != "deploy" || !s.detail {
		t.Fatalf("after a skill sorted in ahead, the cursor is on %q (details open: %v)", sk.Name, s.detail)
	}
	stub.skillsStatus.Skills = slices.DeleteFunc(stub.skillsStatus.Skills, func(sk SkillInfo) bool { return sk.Name == "deploy" })
	s.update(CommandsChangedMsg{})
	if s.detail {
		t.Fatal("the details stayed open on whichever skill took the removed one's row")
	}
}

// A second press before the first answer switches the skill back instead of repeating it.
func TestSkillsBrowserSecondPressSwitchesBack(t *testing.T) {
	stub := &stubAgent{skillsStatus: skillsTestStatus()}
	s := skillsBrowser(t, stub)
	selectSkill(t, s, "deploy")
	var pending []tea.Cmd
	for range 2 {
		_, cmd := s.update(tea.KeyPressMsg{Code: ' ', Text: " "})
		pending = append(pending, cmd)
		if v := ansi.Strip(s.view(80, 30)); len(pending) == 1 && !strings.Contains(v, pickerPointer+"◯ deploy") {
			t.Fatalf("the row did not switch off at once:\n%s", v)
		}
	}
	for _, cmd := range pending {
		cmd()
	}
	if want := []string{"skills disable deploy", "skills enable deploy"}; !slices.Equal(stub.slashCalls, want) {
		t.Fatalf("ran %q, want %q", stub.slashCalls, want)
	}
}

// Trust outlives the session, so its risk shows while it is selected, before enter.
func TestSkillsBrowserWarnsBeforeTrust(t *testing.T) {
	s := skillsBrowser(t, &stubAgent{skillsStatus: skillsTestStatus()})
	selectSkill(t, s, "deploy")
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyRight})
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyDown})
	if v := ansi.Strip(s.view(80, 30)); strings.Contains(v, "can run any code") {
		t.Fatalf("the warning shows on Disable:\n%s", v)
	}
	pressSkills(t, s, tea.KeyPressMsg{Code: tea.KeyDown})
	if v := strings.Join(strings.Fields(ansi.Strip(s.view(80, 30))), " "); !strings.Contains(v, pickerPointer+"Trust") || !strings.Contains(v, "can run any code") {
		t.Fatalf("Trust is selected without its warning:\n%s", v)
	}
}

func TestSkillsBrowserNamesWhoCanRunASkill(t *testing.T) {
	for _, tc := range []struct {
		skill    SkillInfo
		first    string // the row's first fact; the source when nothing limits who runs it
		runnable bool   // whether its over-limit note says it can still run
	}{
		{SkillInfo{Source: "user", UserInvocable: true, ModelInvocable: true}, "user", true},
		{SkillInfo{Source: "user", UserInvocable: true}, "user-only", true},
		{SkillInfo{Source: "user", ModelInvocable: true}, "model-only", false},
		{SkillInfo{Source: "user"}, "not invocable", false},
		{SkillInfo{Source: "user", ModelInvocable: true, OverModelLimit: true}, "not invocable", false},
		{SkillInfo{Source: "user", UserInvocable: true, ModelInvocable: true, OverModelLimit: true}, "over the model's limit", true},
	} {
		if facts := skillFacts(tc.skill); facts[0] != tc.first {
			t.Errorf("%+v reads %q, want %q first", tc.skill, facts, tc.first)
		}
		if !tc.skill.OverModelLimit {
			continue
		}
		if notes := strings.Join(skillNotes(tc.skill), " "); strings.Contains(notes, "You can still run it") != tc.runnable {
			t.Errorf("%+v notes %q", tc.skill, notes)
		}
	}
}

func TestSkillsBrowserRowLeavesABuiltInsTrustToItsSource(t *testing.T) {
	for _, tc := range []struct {
		skill SkillInfo
		want  string
	}{
		{SkillInfo{Source: "built-in", UserInvocable: true, ModelInvocable: true, Trust: serverapi.SkillTrustImplicit, Tokens: 300}, "built-in · ~300 tok"},
		{SkillInfo{Source: "user", UserInvocable: true, ModelInvocable: true, Trust: serverapi.SkillTrustImplicit, Tokens: 300}, "user · trusted · ~300 tok"},
		{SkillInfo{Source: "project", UserInvocable: true, ModelInvocable: true, Trust: serverapi.SkillTrustSaved, Tokens: 300}, "project · trusted · ~300 tok"},
		{SkillInfo{Source: "project", UserInvocable: true, ModelInvocable: true, Trust: serverapi.SkillTrustRequired, Tokens: 300}, "project · needs trust · ~300 tok"},
	} {
		if got := strings.Join(skillFacts(tc.skill), " · "); got != tc.want {
			t.Errorf("%s skill reads %q, want %q", tc.skill.Source, got, tc.want)
		}
	}
}

func TestSkillsBrowserSaysWhyItCouldNotLoad(t *testing.T) {
	s := skillsBrowser(t, &stubAgent{skillsErr: errors.New("they load once a model is chosen")})
	if v := ansi.Strip(s.view(80, 30)); !strings.Contains(v, "Couldn't load skills: they load once a model is chosen") || strings.Contains(v, "No skills found") {
		t.Fatalf("the browser hides why it is empty:\n%s", v)
	}
}

// Changing a skill can add or drop a palette entry, so the window reloads its commands.
func TestFSSkillsChangeReloadsThePalette(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", skillsStatus: skillsTestStatus()}
	m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 30), "/skills")
	requireSurface[*skillsSurface](t, m)
	stub.paletteCommands = []SlashCommandInfo{{Name: "notes"}}
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	next, _ = next.(FSModel).Update(cmd())
	m = next.(FSModel)
	if _, ok := m.composer.knownCommand("notes"); !ok {
		t.Fatalf("the palette was not reloaded: %v", m.composer.commands)
	}
}

func TestFSSkillsBrowserFollowsAChangeFromAnotherWindow(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", skillsStatus: skillsTestStatus()}
	m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 30), "/skills")
	stub.skillsStatus = skillsTestStatus()
	stub.skillsStatus.Skills[2].Disabled = false
	next, _ := m.Update(CommandsChangedMsg{})
	if v := ansi.Strip(next.(FSModel).View().Content); !strings.Contains(v, "✔ notes") {
		t.Fatalf("the open browser kept the old state:\n%s", v)
	}
}

func TestFSSkillsOpensDuringATurnAndItsSubcommandsBypassTheBrowser(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", skillsStatus: skillsTestStatus()}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 30)
	busy := m
	busy.sessions[0].events = make(chan any, 1)
	busy.cur().events = busy.sessions[0].events
	busy.cur().beginTurn(func() {})
	requireSurface[*skillsSurface](t, submitFS(t, busy, "/skills"))
	for _, cmd := range []string{"/skills reload", "/skills trust deploy"} {
		mm, _ := m.submitMessage(cmd)
		if _, ok := mm.(FSModel).host.owner().(*skillsSurface); ok {
			t.Fatalf("%s opened the browser", cmd)
		}
	}
}

func TestGoldenSkillsBrowser(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).skillsStatus = skillsTestStatus()
	snapshot(t, submitFS(t, m, "/skills"))
}

func TestGoldenSkillsBrowserDetails(t *testing.T) {
	m := goldenFS(t)
	m.agent.(*stubAgent).skillsStatus = skillsTestStatus()
	m = submitFS(t, m, "/skills")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	snapshot(t, fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight}))
}
