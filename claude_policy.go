package code

import (
	"context"
	"errors"
	"slices"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func claudeCodeLocallyDisabled() bool {
	disabled := settings.LoadCode().DisableClaudeCode
	return disabled != nil && *disabled
}

func requireClaudeCode(ctx context.Context, client *parallelworks.Client) error {
	if err := requireClaudeCodePolicy(ctx, client); err != nil {
		return err
	}
	if !claudecode.Installed() {
		return claudecode.ErrNotInstalled
	}
	return nil
}

func requireClaudeCodePolicy(ctx context.Context, client *parallelworks.Client) error {
	if claudeCodeLocallyDisabled() {
		return problems.ClaudeDisabled.New("Claude Code is disabled in managed settings.")
	}
	if client == nil {
		return errors.New("connect to the platform to check the organization's Claude Code policy")
	}
	ctx, cancel := context.WithTimeout(ctx, orgSettingsTimeout)
	defer cancel()
	config, err := client.GetCodeSettings(ctx)
	if err != nil {
		return err
	}
	if disabled := config.Settings.DisableClaudeCode; disabled != nil && *disabled {
		return problems.ClaudeDisabled.New("Claude Code is disabled by your organization.")
	}
	return nil
}

func claudeCodeCommands(ctx context.Context, client *parallelworks.Client, commands []serverapi.SlashCommand) []serverapi.SlashCommand {
	isClaude := func(c serverapi.SlashCommand) bool { return c.Name == "claude-code" }
	if !slices.ContainsFunc(commands, isClaude) || requireClaudeCodePolicy(ctx, client) == nil {
		return commands
	}
	return slices.DeleteFunc(slices.Clone(commands), isClaude)
}
