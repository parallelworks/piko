package code

import (
	"context"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// commandBackend decides which built-in slash commands a session on it runs, and adds its own to every session's.
type commandBackend interface {
	// refuseCommand is why a session on this backend can't run the built-in /name, or nil when it can.
	refuseCommand(name string) error
	// slashCommands are the built-ins this backend adds, whichever backend a session runs on.
	slashCommands() []SlashCommand
	// filterPalette drops the commands it adds that its policy turns off for this caller.
	filterPalette(ctx context.Context, client *parallelworks.Client, remote bool, commands []serverapi.SlashCommand) []serverapi.SlashCommand
	// statusLines follow the model in /status.
	statusLines(a *Agent) []string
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

func registeredCommandBackends() []commandBackend {
	var all []commandBackend
	for _, name := range backends.Names() {
		if b, ok := backends.ForName(name); ok {
			if c, ok := b.(commandBackend); ok {
				all = append(all, c)
			}
		}
	}
	return all
}

func backendRunsCommand(model, name string) bool {
	return commandBackendFor(model).refuseCommand(name) == nil
}

func backendPalette(ctx context.Context, client *parallelworks.Client, remote bool, commands []serverapi.SlashCommand) []serverapi.SlashCommand {
	for _, b := range registeredCommandBackends() {
		commands = b.filterPalette(ctx, client, remote, commands)
	}
	return commands
}

func (nativeBackend) refuseCommand(string) error { return nil }

func (nativeBackend) slashCommands() []SlashCommand { return nil }

func (nativeBackend) filterPalette(_ context.Context, _ *parallelworks.Client, _ bool, commands []serverapi.SlashCommand) []serverapi.SlashCommand {
	return commands
}

func (nativeBackend) statusLines(*Agent) []string { return nil }
