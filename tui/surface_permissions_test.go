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

func testPermissionRules() serverapi.PermissionRules {
	return serverapi.PermissionRules{
		Rules: []PermissionRule{
			{Rule: "WebFetch(https://go.dev/*)", Scopes: []string{"user"}},
			{Rule: "Bash(make *)", Scopes: []string{"project", "local", "cli"}},
			{Rule: "bash(go test *)", Scopes: []string{"local"}},
		},
		Scopes: []PermissionScope{
			{Scope: "user", Path: "/home/me/.config/pw/code.json"},
			{Scope: "project", Path: "/ws/core/.agents/settings.json"},
			{Scope: "local", Path: "/ws/core/.agents/settings.local.json"},
		},
	}
}

func permissionsFS(t *testing.T, stub *stubAgent) FSModel {
	t.Helper()
	return submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24), "/permissions")
}

func TestPermissionsOpensOnRecentlyDeniedOnlyWithDenials(t *testing.T) {
	denials := []ReviewDenial{{Id: "1", Action: "git push", Rationale: "Pushes to an unverified remote."}}
	for name, tc := range map[string]struct {
		denials []ReviewDenial
		child   bool
		want    int
		body    string
	}{
		"with denials":          {denials: denials, want: permissionsDenied, body: "git push"},
		"without":               {want: permissionsAllow, body: "No recent denials"},
		"from a child's window": {denials: denials, child: true, want: permissionsAllow, body: "only available from the main session"},
	} {
		root := &stubAgent{mode: "auto", reviewDenials: tc.denials}
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: root}), 80, 24)
		if tc.child {
			m.sessions = append(m.sessions, &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "auto"}})
			m.sessionByID["task-1"] = m.sessions[1]
			m.switchSession(1)
		}
		m = submitFS(t, m, "/permissions")
		p := requireSurface[*permissionsSurface](t, m)
		if p.active != tc.want {
			t.Errorf("%s: opened on tab %d, want %d", name, p.active, tc.want)
		}
		if body := ansi.Strip(p.tabs[permissionsDenied].body(80, 10)); !strings.Contains(body, tc.body) {
			t.Errorf("%s: Recently denied reads %q, want %q", name, body, tc.body)
		}
	}
}

func TestPermissionsAllowSearchHidesTheAddRow(t *testing.T) {
	m := permissionsFS(t, &stubAgent{mode: "accept-edits", permissionRules: testPermissionRules()})
	allow := requireSurface[*permissionsSurface](t, m).tabs[permissionsAllow]
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'g', Text: "g"})
	fsKey(t, m, tea.KeyPressMsg{Code: 'o', Text: "o"})
	if got, want := listedRows(allow.body(80, 12)), []string{"bash(go test *)  local", "WebFetch(https://go.dev/*)  user"}; !slices.Equal(got, want) {
		t.Errorf("filtered rows = %q, want %q without the add row", got, want)
	}
}

// listedRows are a body's list rows, past the description and the search box.
func listedRows(body string) []string {
	lines := strings.Split(ansi.Strip(body), "\n")
	var rows []string
	for _, line := range lines[1+searchListTop():] {
		if line = strings.TrimSpace(strings.TrimPrefix(line, pickerPointer)); line != "" {
			rows = append(rows, line)
		}
	}
	return rows
}

func TestPermissionsAddsARuleToTheChosenFile(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", permissionRules: testPermissionRules(), slashResult: "Added allow rule to local: Bash(git status *)"}
	m := permissionsFS(t, stub)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*ruleInputSurface](t, m)
	u, _ := m.Update(tea.PasteMsg{Content: "Bash(git status *)"})
	m = fsKey(t, u.(FSModel), tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*choiceSurface](t, m)

	stub.permissionRules.Rules = append(stub.permissionRules.Rules, PermissionRule{Rule: "Bash(git status *)", Scopes: []string{"local"}})
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAll(u.(FSModel), cmd)
	if !slices.Equal(stub.slashCalls, []string{"permissions add local Bash(git status *)"}) {
		t.Errorf("ran %q, want the rule added to the local file", stub.slashCalls)
	}
	p := requireSurface[*permissionsSurface](t, m)
	if body := ansi.Strip(p.tabs[permissionsAllow].body(80, 12)); !strings.Contains(body, "Bash(git status *)  local") {
		t.Errorf("the Allow tab didn't read the rules again:\n%s", body)
	}
	if !transcriptHas(m.cur().items, "Added allow rule to local") {
		t.Error("the answer isn't left as a notice")
	}
}

func TestPermissionsRuleInputRefusesAMalformedRule(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", permissionRules: testPermissionRules()}
	m := fsKey(t, permissionsFS(t, stub), tea.KeyPressMsg{Code: tea.KeyEnter})
	u, _ := m.Update(tea.PasteMsg{Content: "Bash(git status"})
	m = fsKey(t, u.(FSModel), tea.KeyPressMsg{Code: tea.KeyEnter})
	s := requireSurface[*ruleInputSurface](t, m)
	view := ansi.Strip(s.view(40, 20))
	if !strings.Contains(strings.Join(strings.Fields(view), " "), "missing closing paren edit the rule or esc back") {
		t.Errorf("the input doesn't say why and what to do:\n%s", view)
	}
	for line := range strings.SplitSeq(view, "\n") {
		if ansi.StringWidth(line) > 40 {
			t.Errorf("line %q is wider than the view, which the screen would cut", line)
		}
	}
	if len(stub.slashCalls) != 0 {
		t.Errorf("ran %q for a malformed rule", stub.slashCalls)
	}
}

func TestPermissionsDeleteAsksWithNoAsTheDefault(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", permissionRules: testPermissionRules()}
	m := fsKey(t, permissionsFS(t, stub), tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if confirm := requireSurface[*deleteRuleSurface](t, m); confirm.subject != "Bash(make *)" {
		t.Errorf("the confirm asks about %q, want Bash(make *)", confirm.subject)
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*permissionsSurface](t, m)
	if len(stub.slashCalls) != 0 {
		t.Fatalf("enter on the default ran %q, want nothing deleted", stub.slashCalls)
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	u, cmd := m.Update(tea.KeyPressMsg{Code: '1', Text: "1"})
	landAll(u.(FSModel), cmd)
	if !slices.Equal(stub.slashCalls, []string{"permissions remove Bash(make *)"}) {
		t.Errorf("ran %q, want the rule removed", stub.slashCalls)
	}
}

func TestPermissionsAllowClickOpensTheRowsAction(t *testing.T) {
	tab := &allowTab{picker: newPickerWithSearch(0), svc: &stubAgent{permissionRules: testPermissionRules()}}
	tab.update(tabShownMsg{})
	tab.body(80, 12)
	firstRow := 1 + searchListTop()
	res, _, took := tab.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, firstRow+1)
	if c, ok := res.push.(*deleteRuleSurface); !took || !ok || c.subject != "bash(go test *)" {
		t.Errorf("a click on the first rule = %+v, want its delete confirm", res)
	}
	res, _, _ = tab.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, firstRow)
	if _, ok := res.push.(*ruleInputSurface); !ok {
		t.Errorf("a click on the add row = %+v, want the rule input", res)
	}
}

func TestPermissionsRecentlyDeniedApprovesAndCloses(t *testing.T) {
	stub := &stubAgent{mode: "auto", reviewDenials: []ReviewDenial{{Id: "1", Action: "git push", Rationale: "Pushes to an unverified remote."}}}
	u, cmd := permissionsFS(t, stub).Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m := landAll(u.(FSModel), cmd)
	if stub.approvedDenial != "1" {
		t.Errorf("approved %q, want 1", stub.approvedDenial)
	}
	if m.host.owner() != nil {
		t.Errorf("%T stayed open after the approval", m.host.owner())
	}
}

func TestPermissionsRecentlyDeniedWithoutDenialsIgnoresEnter(t *testing.T) {
	m := permissionsFS(t, &stubAgent{mode: "auto"})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if p := requireSurface[*permissionsSurface](t, m); p.active != permissionsDenied || m.agent.(*stubAgent).approvedDenial != "" {
		t.Errorf("enter on an empty Recently denied left tab %d and approved %q, want the tab kept and nothing approved", p.active, m.agent.(*stubAgent).approvedDenial)
	}
}

type unreadableRules struct{}

func (unreadableRules) PermissionRules() (serverapi.PermissionRules, error) {
	return serverapi.PermissionRules{}, errors.New("daemon gone")
}

// With no settings files to offer, the scope choice would have no options to pick from.
func TestPermissionsAddRowWaitsForTheRulesToLoad(t *testing.T) {
	tab := &allowTab{picker: newPickerWithSearch(0), svc: unreadableRules{}}
	tab.update(tabShownMsg{})
	if res := tab.activate(); res.push != nil {
		t.Errorf("enter on the add row with no rules loaded pushed %T", res.push)
	}
}

func TestPermissionsScopeChoiceWrapsALongPathWhole(t *testing.T) {
	path := "/home/me/projects/a/deeply/nested/workspace/that/runs/long/.agents/settings.local.json"
	c := newRuleScopeChoice("Bash(ls *)", []PermissionScope{{Scope: "local", Path: path}})
	view := ansi.Strip(c.view(60, 20))
	if !strings.Contains(strings.Join(strings.Fields(view), ""), path) {
		t.Errorf("the file choice cut its path:\n%s", view)
	}
	for line := range strings.SplitSeq(view, "\n") {
		if ansi.StringWidth(line) > 60 {
			t.Errorf("line %q is wider than the view", line)
		}
	}
}

// Both tabs fit the terminal down to 20 columns, the strip and the whole hint on screen.
func TestPermissionsPanelFitsNarrowTerminals(t *testing.T) {
	for _, width := range []int{20, 40, 80} {
		stub := &stubAgent{mode: "accept-edits", permissionRules: testPermissionRules(), reviewDenials: []ReviewDenial{
			{Id: "1", Action: "git push --force origin main", Rationale: "Overwrites the remote branch's history."},
		}}
		m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), width, 24), "/permissions")
		for range 2 {
			p := requireSurface[*permissionsSurface](t, m)
			requireOnScreen(t, m, append([]string{"Recently denied", "Allow"}, strings.Fields(p.tabs[p.active].hint())...)...)
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
		}
	}
}
