package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
)

func testPermissionRules() serverapi.PermissionRules {
	return serverapi.PermissionRules{
		Rules: []PermissionRule{
			{Rule: "WebFetch(https://go.dev/*)", Kind: "allow", Scopes: []string{"user"}},
			{Rule: "Bash(make *)", Kind: "allow", Scopes: []string{"project", "local", "cli"}},
			{Rule: "bash(go test *)", Kind: "allow", Scopes: []string{"local"}},
			{Rule: "Bash(git push *)", Kind: "deny", Scopes: []string{"user"}},
			{Rule: "Read(.env)", Kind: "deny", Scopes: []string{"project"}},
			{Rule: "mcp__github", Kind: "ask", Scopes: []string{"user"}},
			{Rule: "Bash(npm publish *)", Kind: "ask", Scopes: []string{"local"}},
		},
		Scopes: []PermissionScope{
			{Scope: "user", Path: "/home/me/.config/pw/code.json"},
			{Scope: "project", Path: "/ws/core/.agents/settings.json"},
			{Scope: "local", Path: "/ws/core/.agents/settings.local.json"},
		},
		WorkingDirectory: "/ws/core",
		Directories: []AddedDirectory{
			{Path: "/data/shared"},
			{Path: "/home/me/notes", Scopes: []string{"project", "local"}},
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
		"without":               {want: permissionsAllow, body: "No recently denied actions are available for approval."},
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

	stub.permissionRules.Rules = append(stub.permissionRules.Rules, PermissionRule{Rule: "Bash(git status *)", Kind: "allow", Scopes: []string{"local"}})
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
	tab := newPermissionsSurface(t.Context(), &stubAgent{permissionRules: testPermissionRules()}, nil, true).tabs[permissionsAllow].(*ruleTab)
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

func (unreadableRules) CheckDirectory(context.Context, string) (serverapi.DirectoryCheck, error) {
	return serverapi.DirectoryCheck{}, errors.New("daemon gone")
}

// With no settings files to offer, the scope choice would have no options to pick from.
func TestPermissionsAddRowWaitsForTheRulesToLoad(t *testing.T) {
	tab := newPermissionsSurface(t.Context(), unreadableRules{}, nil, true).tabs[permissionsAllow].(*ruleTab)
	if res := tab.activate(); res.push != nil {
		t.Errorf("enter on the add row with no rules loaded pushed %T", res.push)
	}
}

func TestPermissionsScopeChoiceWrapsALongPathWhole(t *testing.T) {
	path := "/home/me/projects/a/deeply/nested/workspace/that/runs/long/.agents/settings.local.json"
	c := newRuleScopeChoice(permissions.KindAllow, "Bash(ls *)", []PermissionScope{{Scope: "local", Path: path}})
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

func TestPermissionsAskTabAddsAndDeletesAskRules(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", permissionRules: testPermissionRules()}
	m := fsKey(t, permissionsFS(t, stub), tea.KeyPressMsg{Code: tea.KeyTab})
	if p := requireSurface[*permissionsSurface](t, m); p.active != permissionsAsk {
		t.Fatalf("tab moved to %d, want Ask", p.active)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	u, _ := m.Update(tea.PasteMsg{Content: "Bash(git push *)"})
	m = fsKey(t, u.(FSModel), tea.KeyPressMsg{Code: tea.KeyEnter})
	if c := requireSurface[*choiceSurface](t, m); c.title != "Add ask permission rule" {
		t.Errorf("scope choice title = %q", c.title)
	}
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAll(u.(FSModel), cmd)

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if c := requireSurface[*deleteRuleSurface](t, m); c.title != "Delete ask rule?" || c.subject != "Bash(npm publish *)" {
		t.Errorf("delete confirm = %q about %q", c.title, c.subject)
	}
	u, cmd = m.Update(tea.KeyPressMsg{Code: '1', Text: "1"})
	landAll(u.(FSModel), cmd)
	if want := []string{"permissions add ask local Bash(git push *)", "permissions remove ask Bash(npm publish *)"}; !slices.Equal(stub.slashCalls, want) {
		t.Errorf("ran %q, want %q", stub.slashCalls, want)
	}
}

// Each rule tab marks what keeps a rule from doing what it says: the deny rule that blocks an allow rule or the ask rule that shadows it, and an ask or deny rule that matches nothing.
func TestPermissionsRuleTabsWarn(t *testing.T) {
	rules := serverapi.PermissionRules{Rules: []PermissionRule{
		{Rule: "Bash(ls *)", Kind: "allow", Scopes: []string{"user"}, BlockedBy: "Bash"},
		{Rule: "WebFetch(domain:x.com)", Kind: "allow", Scopes: []string{"user"}, ShadowedBy: "WebFetch"},
		{Rule: "ReadFile", Kind: "allow", Scopes: []string{"user"}},
		{Rule: "WebFetch", Kind: "ask", Scopes: []string{"project"}},
		{Rule: "Edit(src/**)", Kind: "ask", Scopes: []string{"user"}},
		{Rule: "Bash", Kind: "deny", Scopes: []string{"local"}},
	}}
	p := newPermissionsSurface(t.Context(), &stubAgent{permissionRules: rules}, nil, true)
	for tab, want := range map[int]map[string]string{
		permissionsAllow: {"Bash(ls *)": `blocked by deny rule "Bash" (local)`, "WebFetch(domain:x.com)": `shadowed by ask rule "WebFetch" (project)`, "ReadFile": ""},
		permissionsAsk:   {"WebFetch": "", "Edit(src/**)": "matches no piko tool; did you mean EditFile?"},
		permissionsDeny:  {"Bash": ""},
	} {
		rt := p.tabs[tab].(*ruleTab)
		for _, r := range rt.rules {
			if got := rt.warning(r); got != want[r.Rule] {
				t.Errorf("%s tab: %s warns %q, want %q", rt.title(), r.Rule, got, want[r.Rule])
			}
		}
		if len(rt.rules) != len(want) {
			t.Errorf("%s tab lists %d rules, want %d", rt.title(), len(rt.rules), len(want))
		}
	}
}

func TestPermissionsDenyTabAddsAndDeletesDenyRules(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", permissionRules: testPermissionRules()}
	m := fsKey(t, permissionsFS(t, stub), tea.KeyPressMsg{Code: tea.KeyTab})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if p := requireSurface[*permissionsSurface](t, m); p.active != permissionsDeny {
		t.Fatalf("tab moved to %d, want Deny", p.active)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	u, _ := m.Update(tea.PasteMsg{Content: "Bash(rm *)"})
	m = fsKey(t, u.(FSModel), tea.KeyPressMsg{Code: tea.KeyEnter})
	if c := requireSurface[*choiceSurface](t, m); c.title != "Add deny permission rule" {
		t.Errorf("scope choice title = %q", c.title)
	}
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAll(u.(FSModel), cmd)

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if c := requireSurface[*deleteRuleSurface](t, m); c.title != "Delete deny rule?" || c.subject != "Bash(git push *)" {
		t.Errorf("delete confirm = %q about %q", c.title, c.subject)
	}
	u, cmd = m.Update(tea.KeyPressMsg{Code: '1', Text: "1"})
	landAll(u.(FSModel), cmd)
	if want := []string{"permissions add deny local Bash(rm *)", "permissions remove deny Bash(git push *)"}; !slices.Equal(stub.slashCalls, want) {
		t.Errorf("ran %q, want %q", stub.slashCalls, want)
	}
}

// Both rule tabs show one read of the rules, taken as the panel opens and again after a change, never on a tab switch.
func TestPermissionsReadsTheRulesOncePerChange(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", permissionRules: testPermissionRules()}
	m := permissionsFS(t, stub)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if stub.ruleReads != 1 {
		t.Errorf("opening and switching tabs read the rules %d times, want 1", stub.ruleReads)
	}
	u, cmd := m.Update(rulesChangedMsg{result: "Added deny rule"})
	landAll(u.(FSModel), cmd)
	if stub.ruleReads != 2 {
		t.Errorf("a change read the rules %d times in all, want 2", stub.ruleReads)
	}
}

// Every tab fits the terminal down to 20 columns, the strip and the whole hint on screen.
func TestPermissionsPanelFitsNarrowTerminals(t *testing.T) {
	for _, width := range []int{20, 40, 80} {
		stub := &stubAgent{mode: "accept-edits", permissionRules: testPermissionRules(), reviewDenials: []ReviewDenial{
			{Id: "1", Action: "git push --force origin main", Rationale: "Overwrites the remote branch's history."},
		}}
		m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), width, 24), "/permissions")
		for range 5 {
			p := requireSurface[*permissionsSurface](t, m)
			requireOnScreen(t, m, append([]string{"Recently denied", "Allow", "Ask", "Deny", "Workspace"}, strings.Fields(p.tabs[p.active].hint())...)...)
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
		}
	}
}

// workspaceFS is the Permissions panel on its Workspace tab.
func workspaceFS(t *testing.T, stub *stubAgent) FSModel {
	t.Helper()
	m := fsKey(t, permissionsFS(t, stub), tea.KeyPressMsg{Code: tea.KeyTab})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if p := requireSurface[*permissionsSurface](t, m); p.active != permissionsWorkspace {
		t.Fatalf("tab moved to %d, want Workspace", p.active)
	}
	return m
}

func TestPermissionsWorkspaceListsTheDirectories(t *testing.T) {
	m := workspaceFS(t, &stubAgent{mode: "accept-edits", permissionRules: testPermissionRules()})
	body := ansi.Strip(requireSurface[*permissionsSurface](t, m).tabs[permissionsWorkspace].body(80, 12))
	want := []string{
		"piko can read, search and edit files in these directories without asking.",
		"",
		"  /ws/core  (Original working directory)",
		pickerPointer + "/data/shared  this session",
		"  /home/me/notes  project · local",
		"  Add directory…",
	}
	if got := strings.Split(strings.TrimSuffix(body, "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("Workspace reads\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestPermissionsWorkspaceRemoveAsksWithNoAsTheDefault(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	stub := &stubAgent{mode: "accept-edits", permissionRules: testPermissionRules(), slashResult: "Removed directory /home/me/notes from workspace"}
	m := fsKey(t, workspaceFS(t, stub), tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	c := requireSurface[*deleteRuleSurface](t, m)
	if c.title != "Remove directory from workspace?" || c.subject != "~/notes" || c.cursor != 1 {
		t.Errorf("the confirm asks %q about %q with option %d focused", c.title, c.subject, c.cursor+1)
	}
	if want := []string{"From /ws/core/.agents/settings.json", "From /ws/core/.agents/settings.local.json"}; !slices.Equal(c.from, want) {
		t.Errorf("the confirm names %q, want %q", c.from, want)
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*permissionsSurface](t, m)
	if len(stub.slashCalls) != 0 {
		t.Fatalf("enter on the default ran %q, want nothing removed", stub.slashCalls)
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	stub.permissionRules.Directories = stub.permissionRules.Directories[:1]
	m = pressAddDir(t, m, tea.KeyPressMsg{Code: '1', Text: "1"})
	if want := []string{"permissions remove dir /home/me/notes"}; !slices.Equal(stub.slashCalls, want) {
		t.Errorf("ran %q, want %q", stub.slashCalls, want)
	}
	p := requireSurface[*permissionsSurface](t, m)
	if body := ansi.Strip(p.tabs[permissionsWorkspace].body(80, 12)); strings.Contains(body, "/home/me/notes") {
		t.Errorf("Workspace didn't read the directories again:\n%s", body)
	}
	if !transcriptHas(m.cur().items, "Removed directory /home/me/notes from workspace") {
		t.Error("the answer isn't left as a notice")
	}
}

func TestPermissionsWorkspaceAddsADirectory(t *testing.T) {
	stub := &stubAgent{
		mode: "accept-edits", permissionRules: testPermissionRules(),
		dirChecks:   map[string]serverapi.DirectoryCheck{"/data/new": {Path: "/data/new"}},
		slashResult: "Added /data/new as a working directory for this session · /permissions to manage",
	}
	m := fsKey(t, workspaceFS(t, stub), tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if hint := requireSurface[*permissionsSurface](t, m).tabs[permissionsWorkspace].hint(); !strings.Contains(hint, "enter add") {
		t.Fatalf("hint on the last row = %q, want the add row's", hint)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireSurface[*addDirSurface](t, m)

	reads := stub.ruleReads
	stub.permissionRules.Directories = append(stub.permissionRules.Directories, AddedDirectory{Path: "/data/new"})
	m = pressAddDir(t, pasteAddDir(t, m, "/data/new"), tea.KeyPressMsg{Code: tea.KeyEnter})
	if want := []string{"add-dir /data/new"}; !slices.Equal(stub.slashCalls, want) {
		t.Errorf("ran %q, want %q", stub.slashCalls, want)
	}
	p := requireSurface[*permissionsSurface](t, m)
	if body := ansi.Strip(p.tabs[permissionsWorkspace].body(80, 12)); stub.ruleReads != reads+1 || !strings.Contains(body, "/data/new  this session") {
		t.Errorf("Workspace read the directories %d more times and reads:\n%s\nwant one read listing /data/new", stub.ruleReads-reads, body)
	}
}

func TestPermissionsWorkspaceClickOpensTheRowsAction(t *testing.T) {
	tab := newPermissionsSurface(t.Context(), &stubAgent{permissionRules: testPermissionRules()}, nil, true).tabs[permissionsWorkspace].(*workspaceTab)
	tab.body(80, 12)
	res, _, took := tab.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, 3)
	if c, ok := res.push.(*deleteRuleSurface); !took || !ok || c.subject != "/data/shared" {
		t.Errorf("a click on the first directory = %+v, want its remove confirm", res)
	}
	if res, _, _ = tab.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, 2); res.push != nil {
		t.Errorf("a click on the working directory pushed %T", res.push)
	}
	res, _, _ = tab.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, 5)
	if _, ok := res.push.(*addDirSurface); !ok {
		t.Errorf("a click on the add row = %+v, want the add dialog", res)
	}
}

const longDataDir = "/home/me/dev/climate-research/shared-datasets/atmospheric/reanalysis/era5-reanalysis"

// workspaceRules add what approvals opened to testPermissionRules: n directories, the first three each a kind of grant.
func workspaceRules(n int) serverapi.PermissionRules {
	rules := testPermissionRules()
	kinds := []AllowedDirectory{
		{Path: "/home/me"},
		{Path: "/home/me/dev/scratch", Subtree: true, Edit: true},
		{Path: "/srv/logs", Subtree: true},
	}
	for i := range n {
		if i < len(kinds) {
			rules.Allowed = append(rules.Allowed, kinds[i])
			continue
		}
		rules.Allowed = append(rules.Allowed, AllowedDirectory{Path: fmt.Sprintf("/srv/extra%d", i), Subtree: true})
	}
	return rules
}

func workspaceTabOf(t *testing.T, rules serverapi.PermissionRules) *workspaceTab {
	t.Helper()
	return newPermissionsSurface(t.Context(), &stubAgent{permissionRules: rules}, nil, true).tabs[permissionsWorkspace].(*workspaceTab)
}

func TestPermissionsWorkspaceListsWhatApprovalsOpened(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	tab := workspaceTabOf(t, workspaceRules(3))
	want := []string{
		"piko can read, search and edit files in these directories without asking.",
		"",
		"  /ws/core  (Original working directory)",
		pickerPointer + "/data/shared  this session",
		"  ~/notes  project · local",
		"  Add directory…",
		"",
		"Allowed this session by approvals",
		"  ~  read · this folder only",
		"  ~/dev/scratch  read and edit",
		"  /srv/logs  read",
	}
	if got := strings.Split(strings.TrimSuffix(ansi.Strip(tab.body(80, 20)), "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("Workspace reads\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	for range 6 {
		tab.update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if _, adding := tab.current(); !adding || tab.cursor != len(tab.dirs) || !strings.Contains(tab.hint(), "enter add") {
		t.Errorf("the cursor went to %d past the add row at %d", tab.cursor, len(tab.dirs))
	}
	for row := 6; row <= 10; row++ {
		if res, _, _ := tab.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, row); res.push != nil {
			t.Errorf("a click on row %d, under the list, pushed %T", row, res.push)
		}
	}
}

func TestPermissionsWorkspaceCapsWhatApprovalsOpened(t *testing.T) {
	for n, want := range map[int][]string{
		4: {"  ~  read · this folder only", "  ~/dev/scratch  read and edit", "  /srv/logs  read", "  /srv/extra3  read"},
		6: {"  ~  read · this folder only", "  ~/dev/scratch  read and edit", "  /srv/logs  read", "  … and 3 more"},
	} {
		t.Setenv("HOME", "/home/me")
		body := strings.TrimSuffix(ansi.Strip(workspaceTabOf(t, workspaceRules(n)).body(80, 30)), "\n")
		_, section, _ := strings.Cut(body, "Allowed this session by approvals\n")
		if got := strings.Split(section, "\n"); !slices.Equal(got, want) {
			t.Errorf("%d directories list\n%s\nwant\n%s", n, section, strings.Join(want, "\n"))
		}
	}
}

// The section gives up lines, then itself, before the list scrolls tighter than it does without it.
func TestPermissionsWorkspaceFitsItsHeight(t *testing.T) {
	rules := workspaceRules(6)
	for i := range 6 {
		rules.Directories = append(rules.Directories, AddedDirectory{Path: fmt.Sprintf("/data/set%d", i)})
	}
	for height := 8; height <= 20; height++ {
		tab := workspaceTabOf(t, rules)
		tab.body(80, height)
		for range len(rules.Directories) {
			tab.update(tea.KeyPressMsg{Code: tea.KeyDown})
		}
		body := ansi.Strip(tab.body(80, height))
		if lines := strings.Count(body, "\n"); lines > height || !strings.Contains(body, pickerPointer+"Add directory…") {
			t.Errorf("at %d rows the tab takes %d with the cursor on the add row:\n%s", height, lines, body)
		}
		if section := strings.Contains(body, "Allowed this session"); section != (height >= 12) {
			t.Errorf("at %d rows the section shows: %v\n%s", height, section, body)
		}
	}
}

// The section never makes the panel taller than the screen leaves it, and gives way where the panel can't fit, which at 20 columns the Allow tab's wrapped search box already makes it outgrow.
func TestPermissionsWorkspaceFitsNarrowTerminals(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	withAllowed := workspaceRules(6)
	withAllowed.Directories = append(withAllowed.Directories, AddedDirectory{Path: longDataDir, Scopes: []string{"local"}})
	without := withAllowed
	without.Allowed = nil
	open := func(rules serverapi.PermissionRules, width, height int) FSModel {
		stub := &stubAgent{mode: "accept-edits", permissionRules: rules}
		m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), width, height), "/permissions")
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
		return fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	}
	rows := func(m FSModel) int {
		return strings.Count(framedView(m.host.owner(), m.width, m.host.budget(m.height)), "\n") + 1
	}
	for _, width := range []int{20, 40, 80} {
		for _, height := range []int{24, 30} {
			m := open(withAllowed, width, height)
			p := requireSurface[*permissionsSurface](t, m)
			want := append([]string{"Workspace"}, strings.Fields(p.tabs[p.active].hint())...)
			budget := m.host.budget(m.height)
			if width >= 40 {
				want = append(want, "Add directory…", "era5-reanalysis  local")
				if got := rows(m); got > budget {
					t.Errorf("%dx%d: the panel takes %d rows of %d", width, height, got, budget)
				}
			}
			requireOnScreen(t, m, want...)
			if got, before := rows(m), rows(open(without, width, height)); got > max(budget, before) {
				t.Errorf("%dx%d: the section grew the panel from %d rows to %d of %d", width, height, before, got, budget)
			}
		}
	}
}
