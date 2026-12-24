package piko

import (
	"context"

	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// commandBackend decides which built-in slash commands a session on it runs, and adds its own to every session's.
type commandBackend interface {
	// refuseCommand is why a session on this backend can't run the built-in /name, or nil when it can.
	refuseCommand(name string) error
	// slashCommands are the built-ins this backend adds, whichever backend a session runs on.
	slashCommands() []SlashCommand
	// filterPalette drops the commands it adds that its policy turns off for this caller.
	filterPalette(ctx context.Context, client *parallelworks.Client, remote bool, commands []serverapi.SlashCommand) []serverapi.SlashCommand
	// addStatus sets the fields of /status this backend reports.
	addStatus(a *Agent, r *serverapi.StatusReport)
	// statusLines follow the model in /status, printed from what addStatus set.
	statusLines(r serverapi.StatusReport) []string
	usage(ctx context.Context, a *Agent, refresh bool) (string, error)
}

var (
	_ commandBackend = nativeBackend{}
	_ commandBackend = claudeCodeBackend{}
)

func commandBackendFor(model string) commandBackend {
	if b, ok := backends.ForModel(model).(commandBackend); ok {
		return b
	}
	return nativeBackend{}
}

func backendRunsCommand(model, name string) bool {
	return commandBackendFor(model).refuseCommand(name) == nil
}

func backendPalette(ctx context.Context, client *parallelworks.Client, remote bool, commands []serverapi.SlashCommand) []serverapi.SlashCommand {
	for _, b := range registeredBackends[commandBackend]() {
		commands = b.filterPalette(ctx, client, remote, commands)
	}
	return commands
}

// externalLoopRunsCommand reports a built-in a session runs when another program runs its agent loop over piko's history and tools, as Claude Code and Antigravity do.
func externalLoopRunsCommand(name string) bool {
	switch name {
	case "claude-code", antigravityCommand, "help", "status", "recap", "diff", "version", "upgrade", "settings", "agents", "hooks", "mcp", "tasks", "skills", "cost", "usage", "retry", "context", "model", "effort", "permissions", "add-dir", "plan", "approve", "clear", "compact", "autocompact", "goal", "loop", "resume", "archive", "rename", "rewind", "branch", "fork", "subtask", "rc", "remote-control", "web", "auth", "quit", "exit":
		return true
	}
	return false
}

func (nativeBackend) refuseCommand(string) error { return nil }

func (nativeBackend) slashCommands() []SlashCommand { return nil }

func (nativeBackend) filterPalette(_ context.Context, _ *parallelworks.Client, _ bool, commands []serverapi.SlashCommand) []serverapi.SlashCommand {
	return commands
}

func (nativeBackend) addStatus(*Agent, *serverapi.StatusReport) {}

func (nativeBackend) statusLines(serverapi.StatusReport) []string { return nil }
