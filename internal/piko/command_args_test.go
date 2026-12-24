package piko

import (
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/stretchr/testify/require"
)

func TestSlashPromptPreservesFreeformArguments(t *testing.T) {
	for _, body := range []string{"Review the request.", "Review $ARGUMENTS", "Review $ARGS"} {
		for _, kind := range []string{"skill", "custom command"} {
			t.Run(kind+"/"+body, func(t *testing.T) {
				config := AgentConfig{Mode: permissions.ModeAcceptEdits}
				if kind == "skill" {
					config.Skills = map[string]skilldef.Skill{
						"impeccable": {Name: "impeccable", Body: body, UserInvocable: true, Source: skilldef.SourceUser},
					}
				} else {
					config.CustomCommands = map[string]skilldef.Command{
						"impeccable": {Name: "impeccable", Body: body, Source: skilldef.SourceUser},
					}
				}
				agent := NewAgent(config)
				ls := &liveSession{agent: agent}
				for _, args := range []string{
					"on a worktree, open a pr. I'm on the agents pages",
					"first line\nsecond line has an unmatched \"",
					`keep the trailing backslash\`,
				} {
					require.NoError(t, agent.ValidateSlashPrompt("impeccable", args))
					prompt, err := ls.resolveUserPrompt(t.Context(), "/impeccable "+args, false)
					require.NoError(t, err)
					require.Contains(t, prompt.value(t.Context()), args)
				}
			})
		}
	}
}

func TestValidateSlashPromptStructuredArguments(t *testing.T) {
	agent := NewAgent(AgentConfig{
		Skills: map[string]skilldef.Skill{
			"positional": {Name: "positional", UserInvocable: true, Body: "Review $0"},
			"indexed":    {Name: "indexed", UserInvocable: true, Body: "Review $ARGUMENTS[0]"},
			"named":      {Name: "named", UserInvocable: true, Body: "Review $target", Arguments: []string{"target"}},
		},
		CustomCommands: map[string]skilldef.Command{
			"custom": {Name: "custom", Body: "Review $0"},
		},
	})
	ls := &liveSession{agent: agent}
	for _, name := range []string{"positional", "indexed", "named", "custom"} {
		t.Run(name, func(t *testing.T) {
			for _, args := range []string{`"unterminated`, `'unterminated`, `trailing\`} {
				require.Error(t, agent.ValidateSlashPrompt(name, args))
				_, err := ls.resolveUserPrompt(t.Context(), "/"+name+" "+args, false)
				require.Error(t, err)
			}
			require.NoError(t, agent.ValidateSlashPrompt(name, `"search bar" React`))
		})
	}
}

func TestValidateSlashPromptBuiltInFreeformArguments(t *testing.T) {
	agent := NewAgent(AgentConfig{})
	require.NoError(t, agent.ValidateSlashPrompt("loop", "5m check that it's working"))
}
