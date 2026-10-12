package tui

import "testing"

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

func TestPaletteFindsACommandByItsAlias(t *testing.T) {
	cmds := []SlashCommandInfo{{Name: "remote-control", Aliases: []string{"rc"}}, {Name: "help"}}
	for _, typed := range []string{"/rc", "/r", "/remote"} {
		got := filterCommands(cmds, typed)
		if len(got) != 1 || got[0].Name != "remote-control" {
			t.Errorf("filterCommands(%q) = %v, want remote-control", typed, got)
		}
	}
}
