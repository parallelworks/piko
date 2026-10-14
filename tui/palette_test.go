package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestSlashQuery(t *testing.T) {
	cases := []struct {
		in     string
		want   string
		wantOk bool
	}{
		{"/", "", true},
		{"/he", "he", true},
		{"hello /", "", true},
		{"hello /he", "he", true},
		{"hello /help ", "", false},
		{"a/b", "", false},
		{"/foo bar", "", false},
		{"@/foo", "", false}, // the @ picker owns a token starting with "@"
		{"", "", false},
		{"hello", "", false},
	}
	for _, c := range cases {
		got, ok := slashQuery(c.in)
		if got != c.want || ok != c.wantOk {
			t.Errorf("slashQuery(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.wantOk)
		}
		if isSlashTyping(c.in) != c.wantOk {
			t.Errorf("isSlashTyping(%q) = %v, want %v", c.in, isSlashTyping(c.in), c.wantOk)
		}
	}
}

func TestFilterCommandsUsesTrailingSlashToken(t *testing.T) {
	cmds := []SlashCommandInfo{{Name: "compact"}, {Name: "cost"}, {Name: "help"}}
	names := func(in string) []string {
		out := []string{}
		for _, c := range filterCommands(cmds, in) {
			out = append(out, c.Name)
		}
		return out
	}
	cases := []struct {
		in   string
		want []string
	}{
		{"/co", []string{"compact", "cost"}},
		{"hello /co", []string{"compact", "cost"}},
		{"hello /", []string{"compact", "cost", "help"}},
		{"hello", nil},
		{"/co bar", nil},
	}
	for _, c := range cases {
		got := names(c.in)
		if len(got) != len(c.want) {
			t.Errorf("filterCommands(%q) = %v, want %v", c.in, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("filterCommands(%q) = %v, want %v", c.in, got, c.want)
				break
			}
		}
	}
}

// A user command carrying an mcp__ name wins dispatch, so the palette must
// keep its entry and drop the colliding MCP prompt — never advertise a
// description for a command that would not run.
func TestMergeMCPPromptCommandsFollowsDispatchPrecedence(t *testing.T) {
	static := []SlashCommandInfo{
		{Name: "help", Description: "builtin"},
		{Name: "mcp__github__review", Description: "custom command"},
	}
	merged := mergeMCPPromptCommands(static, []SlashCommandInfo{
		{Name: "mcp__github__review", Description: "MCP prompt"},
		{Name: "mcp__github__triage", Description: "MCP prompt"},
	})
	byName := map[string]SlashCommandInfo{}
	for _, c := range merged {
		byName[c.Name] = c
	}
	if len(merged) != 3 {
		t.Fatalf("merged = %+v, want 3 entries", merged)
	}
	if got := byName["mcp__github__review"]; got.Description != "custom command" || got.MCP {
		t.Errorf("colliding entry = %+v, want the user command", got)
	}
	if got := byName["mcp__github__triage"]; !got.MCP {
		t.Errorf("prompt entry not marked MCP: %+v", got)
	}

	// A re-merge replaces only the MCP entries; static ones survive.
	merged = mergeMCPPromptCommands(merged, []SlashCommandInfo{{Name: "mcp__github__labels", Description: "MCP prompt"}})
	names := make([]string, 0, len(merged))
	for _, c := range merged {
		names = append(names, c.Name)
	}
	want := []string{"help", "mcp__github__labels", "mcp__github__review"}
	if len(names) != len(want) || names[0] != want[0] || names[1] != want[1] || names[2] != want[2] {
		t.Errorf("re-merged names = %v, want %v", names, want)
	}
}

func TestUsageCommandOnlyAppearsForSupportedModels(t *testing.T) {
	agent := &stubAgent{}
	input := newInputTextarea()
	input.SetValue("/")
	composer := composer{
		textarea: input,
		commands: []SlashCommandInfo{
			{Name: "status"},
			{Name: "usage"},
		},
	}

	if got := composer.filteredCommands(agent); len(got) != 1 || got[0].Name != "status" {
		t.Fatalf("unsupported model commands = %+v", got)
	}

	agent.providerUsage = true
	if got := composer.filteredCommands(agent); len(got) != 2 {
		t.Fatalf("supported model commands = %+v", got)
	}
}

// aliasedCommands are the palette rows of the built-ins this package runs that take an alias.
var aliasedCommands = []SlashCommandInfo{
	{Name: "remote-control", Aliases: []string{"rc"}},
}

func TestPaletteFindsACommandByItsAlias(t *testing.T) {
	cmds := []SlashCommandInfo{{Name: "remote-control", Aliases: []string{"rc"}}, {Name: "help"}}
	for _, typed := range []string{"/rc", "/r", "/remote"} {
		got := filterCommands(cmds, typed)
		if len(got) != 1 || got[0].Name != "remote-control" {
			t.Errorf("filterCommands(%q) = %v, want remote-control", typed, got)
		}
	}
}

// A launch that waited for a model read its palette before the session existed.
func TestPaletteListsCommandsOnceTheyChange(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
	agent.paletteCommands = aliasedCommands
	next, _ := m.Update(CommandsChangedMsg{})
	m = next.(FSModel)

	for _, r := range "/r" {
		m = fsKey(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m.relayout()
	if v := m.View().Content; !strings.Contains(v, "/remote-control (rc)") {
		t.Fatalf("the palette does not list the reloaded commands:\n%s", v)
	}
}

// A resumed session can belong to another workspace, with its own skills and custom commands.
func TestResumeListsTheResumedSessionsCommands(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
	next, _ := m.resumeSelected(SessionInfo{Id: "20240101-000000-abcd", Workspace: "/elsewhere"}, false)
	m = next.(FSModel)
	switching := requireSurface[*switchSpinner](t, m)
	agent.paletteCommands = []SlashCommandInfo{{Name: "deploy"}}
	next, _ = m.Update(resumeSessionResultMsg{from: switching, sel: SessionInfo{Id: "20240101-000000-abcd", Workspace: "/elsewhere"}, resumed: ResumedSession{StartFeed: func() {}}})
	m = next.(FSModel)
	if _, ok := m.composer.knownCommand(m.agent, "deploy"); !ok {
		t.Fatalf("the palette lacks the resumed session's command: %v", m.composer.commands)
	}
}

func TestPaletteWrapsADescriptionThatDoesNotFit(t *testing.T) {
	desc := "Manually compact conversation history, optionally focusing the summary"
	view := ansi.Strip(renderPaletteList([]SlashCommandInfo{{Name: "compact", Usage: "/compact [focus]", Description: desc}}, &picker{}, 60))
	lines := strings.Split(strings.TrimSuffix(view, "\n"), "\n")
	column := lipgloss.Width(lines[0][:strings.Index(lines[0], "Manually")])
	for _, ln := range lines {
		if lipgloss.Width(ln) > 60 {
			t.Errorf("line wider than the terminal: %q", ln)
		}
	}
	for _, ln := range lines[1:] {
		if strings.TrimSpace(ln[:column]) != "" {
			t.Errorf("a wrapped line does not hang under the description: %q", ln)
		}
	}
	if got := strings.Join(strings.Fields(view), " "); len(lines) < 2 || !strings.HasSuffix(got, desc) {
		t.Errorf("the description was cut or not wrapped:\n%s", view)
	}
}

var permissionsCommand = SlashCommandInfo{Name: "permissions", Usage: "/permissions [add [user|project|local] <rule>|remove <rule|#>]", Description: "Manage tool permission rules"}

func TestPaletteAlignsTheDescriptionsInOneColumn(t *testing.T) {
	cmds := []SlashCommandInfo{
		{Name: "help", Description: "Show available commands"},
		{Name: "compact", Usage: "/compact [focus]", Description: "Manually compact conversation history"},
		permissionsCommand,
	}
	view := ansi.Strip(renderPaletteList(cmds, &picker{}, 80))
	lines := strings.Split(view, "\n")
	var starts []int
	for _, c := range cmds {
		for _, ln := range lines {
			if i := strings.Index(ln, c.Description); i >= 0 {
				starts = append(starts, lipgloss.Width(ln[:i]))
			}
		}
	}
	if len(starts) != len(cmds) || slices.Max(starts) != slices.Min(starts) {
		t.Errorf("the descriptions do not start in one column %v:\n%s", starts, view)
	}
}

// A label too wide for the column takes its own line rather than being cut.
func TestPaletteKeepsALongLabelWhole(t *testing.T) {
	lines := strings.Split(ansi.Strip(renderPaletteList([]SlashCommandInfo{{Name: "help", Description: "Show available commands"}, permissionsCommand}, &picker{}, 80)), "\n")
	if strings.TrimSpace(lines[1]) != permissionsCommand.Label() || !strings.Contains(lines[2], permissionsCommand.Description) {
		t.Errorf("the long label is cut or shares its line with the description:\n%s", strings.Join(lines, "\n"))
	}
}

func TestPaletteCutsADescriptionLongerThanHalfThePalette(t *testing.T) {
	skill := SlashCommandInfo{Name: "pr-review", Description: strings.Repeat("Explains what the PR solves and what to check. ", 20)}
	view := ansi.Strip(renderPaletteList([]SlashCommandInfo{skill}, &picker{}, 60))
	lines := strings.Split(strings.TrimSuffix(view, "\n"), "\n")
	if len(lines) != maxPaletteRows/2 {
		t.Errorf("the row takes %d lines, want %d:\n%s", len(lines), maxPaletteRows/2, view)
	}
	if last := strings.TrimRight(lines[len(lines)-1], " "); !strings.HasSuffix(last, "…") {
		t.Errorf("the cut description does not end in an ellipsis: %q", last)
	}
}

func TestPalettePageDownLandsOnTheFirstCommandOffScreen(t *testing.T) {
	desc := "Show or change the budget allocation for this run"
	var cmds []SlashCommandInfo
	for _, name := range []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot"} {
		cmds = append(cmds, SlashCommandInfo{Name: name, Description: desc})
	}
	m := sizedFS(t, NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}, Commands: cmds}), 50, 30)
	m = fsKey(t, m, tea.KeyPressMsg{Code: '/', Text: "/"})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyPgDown})
	m.relayout()
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "› /echo") {
		t.Fatalf("page down did not land on the first command past the screen:\n%s", v)
	}
}

func TestPaletteKeepsTheCursorOnScreenWhenRowsWrap(t *testing.T) {
	desc := "Keep working toward a condition, checked after every turn, until it is met"
	cmds := []SlashCommandInfo{{Name: "alpha", Description: desc}, {Name: "bravo", Description: desc}, {Name: "charlie", Description: desc}, {Name: "delta", Description: desc}}
	m := sizedFS(t, NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}, Commands: cmds}), 50, 30)
	m = fsKey(t, m, tea.KeyPressMsg{Code: '/', Text: "/"})
	for range len(cmds) - 1 {
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	m.relayout()
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "› /delta") {
		t.Fatalf("the selected command scrolled out of the palette:\n%s", v)
	}
}
