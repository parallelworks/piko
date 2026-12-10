package code

import (
	"context"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func claudeCommandSupported(name string) bool {
	switch name {
	case "claude-code", "help", "status", "recap", "diff", "version", "upgrade", "settings", "agents", "hooks", "mcp", "tasks", "skills", "cost", "usage", "context", "model", "effort", "permissions", "add-dir", "plan", "approve", "clear", "compact", "autocompact", "goal", "loop", "resume", "archive", "rename", "rewind", "fork", "subtask", "rc", "remote-control", "auth", "quit", "exit":
		return true
	}
	return false
}

func (claudeCodeBackend) refuseCommand(name string) error {
	if claudeCommandSupported(name) {
		return nil
	}
	return claudeUnsupported("/" + name)
}

func (claudeCodeBackend) slashCommands() []SlashCommand {
	return []SlashCommand{{
		Name:        "claude-code",
		Description: "Manage local Claude Code accounts and subscription usage",
		Usage:       "/claude-code [login <name>|use [--all] <name>|remove <name>]",
		Handler:     handleClaudeCode,
		Available:   func() bool { return !claudeCodeLocallyDisabled() },
		remote: func(ctx context.Context, a *Agent, args string) (string, error) {
			return claudeAccountCommand(ctx, a, args, false)
		},
	}}
}

func (claudeCodeBackend) filterPalette(ctx context.Context, client *parallelworks.Client, remote bool, commands []serverapi.SlashCommand) []serverapi.SlashCommand {
	policy := claudePolicy(client)
	// Ingress drops /claude-code from a remote palette by the organization's
	// policy itself, which spares this read a round trip to the platform.
	if remote {
		policy = managedClaudePolicy
	}
	return claudeCodeCommands(ctx, policy, commands)
}

func (claudeCodeBackend) statusLines(a *Agent) []string {
	return []string{"Account:     " + a.ClaudeAccount()}
}

func (claudeCodeBackend) usage(ctx context.Context, a *Agent, refresh bool) (string, error) {
	if err := requireClaudeCode(ctx, a.currentClient()); err != nil {
		return "", err
	}
	return handleClaudeUsage(ctx, a, refresh)
}
