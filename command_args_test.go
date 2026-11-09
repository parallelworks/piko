package code

import (
	"path/filepath"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/stretchr/testify/require"
)

func TestValidateCommandTemplateArgs(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		names      []string
		structured bool
	}{
		{name: "implicit append", body: "Review the request."},
		{name: "raw arguments", body: "Review $ARGUMENTS"},
		{name: "raw args", body: "Review $ARGS"},
		{name: "prose number", body: "Budget is $100."},
		{name: "undeclared name", body: "Read $HOME."},
		{name: "unused named argument", body: "Review $ARGS", names: []string{"target"}},
		{name: "escaped positional", body: `Price is \$1.`},
		{name: "escaped indexed", body: `Literal \$ARGUMENTS[0].`},
		{name: "escaped named", body: `Literal \$target.`, names: []string{"target"}},
		{name: "odd backslashes", body: `Literal \\\$0.`},
		{name: "raw after escaped positional", body: `Literal \$0, review $ARGS`},
		{name: "malformed index", body: "Review $ARGUMENTS[foo]"},
		{name: "unclosed index", body: "Review $ARGUMENTS[0"},
		{name: "raw beside a shell command", body: "!`git status`\n\nReview $ARGUMENTS"},
		{name: "raw beside a shell block", body: "```!\ngit status\n```\n\nReview $ARGS"},
		{name: "escaped raw in a shell command", body: `!` + "`" + `echo \$ARGS` + "`"},
		{name: "raw in an unclosed shell block", body: "```!\necho $ARGS"},
		{name: "positional", body: "Review $0", structured: true},
		{name: "indexed", body: "Review $ARGUMENTS[0]", structured: true},
		{name: "named", body: "Review $target", names: []string{"target"}, structured: true},
		{name: "even backslashes", body: `Review \\$0`, structured: true},
		{name: "raw and positional", body: "Review $ARGS and $0", structured: true},
		{name: "escaped and positional", body: `Literal \$0, review $1`, structured: true},
		{name: "raw in a shell command", body: "Log: !`git log --grep=\"$ARGUMENTS\"`", structured: true},
		{name: "raw in a shell block", body: "```!\ngit add -A\ngit commit -m \"$ARGS\"\n```", structured: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, args := range []string{"I'm on the agents pages", `an unmatched "`, "first line\nsecond isn't quoted", `ends with\`} {
				err := validateCommandTemplateArgs(tt.body, args, tt.names)
				if tt.structured {
					require.Error(t, err, "args: %q", args)
				} else {
					require.NoError(t, err, "args: %q", args)
				}
			}
			require.NoError(t, validateCommandTemplateArgs(tt.body, `"search bar" React`, tt.names))
		})
	}
}

func TestValidateCommandTemplateArgsRunsNoShellCommand(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	for _, body := range []string{
		"!`touch " + ran + " $ARGS`",
		"```!\ntouch " + ran + " $ARGS\n```",
	} {
		require.Error(t, validateCommandTemplateArgs(body, "I'm here", nil))
		require.NoError(t, validateCommandTemplateArgs(body, "fine", nil))
	}
	require.NoFileExists(t, ran)
}

func TestSlashPromptPreservesFreeformArguments(t *testing.T) {
	for _, body := range []string{"Review the request.", "Review $ARGUMENTS", "Review $ARGS"} {
		for _, kind := range []string{"skill", "custom command"} {
			t.Run(kind+"/"+body, func(t *testing.T) {
				config := AgentConfig{Mode: permissions.ModeAcceptEdits}
				if kind == "skill" {
					config.Skills = map[string]Skill{
						"impeccable": {Name: "impeccable", Body: body, UserInvocable: true, Source: SkillSourceUser},
					}
				} else {
					config.CustomCommands = map[string]CustomCommand{
						"impeccable": {Name: "impeccable", Body: body, Source: SkillSourceUser},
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
		Skills: map[string]Skill{
			"positional": {Name: "positional", UserInvocable: true, Body: "Review $0"},
			"indexed":    {Name: "indexed", UserInvocable: true, Body: "Review $ARGUMENTS[0]"},
			"named":      {Name: "named", UserInvocable: true, Body: "Review $target", Arguments: []string{"target"}},
		},
		CustomCommands: map[string]CustomCommand{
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
