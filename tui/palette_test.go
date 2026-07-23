package tui

import "testing"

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
		agent:    agent,
		textarea: input,
		commands: []SlashCommandInfo{
			{Name: "status"},
			{Name: "usage"},
		},
	}

	if got := composer.filteredCommands(); len(got) != 1 || got[0].Name != "status" {
		t.Fatalf("unsupported model commands = %+v", got)
	}

	agent.providerUsage = true
	if got := composer.filteredCommands(); len(got) != 2 {
		t.Fatalf("supported model commands = %+v", got)
	}
}
