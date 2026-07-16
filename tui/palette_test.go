package tui

import "testing"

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
