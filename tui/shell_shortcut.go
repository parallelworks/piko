package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// isShellPrefix reports whether the (whitespace-trimmed) input is a `!` shell
// shortcut, gating the shell-mode prompt and hint. It trims so the UI agrees
// with submitMessage, which runs the trimmed value.
func isShellPrefix(value string) bool {
	return strings.HasPrefix(strings.TrimSpace(value), "!")
}

// parseShellCmd returns the command of a `!` shell shortcut with the leading `!`
// stripped. ok is false for a bare `!` (an empty command), which is a no-op.
func parseShellCmd(text string) (command string, ok bool) {
	if !strings.HasPrefix(text, "!") {
		return "", false
	}
	command = strings.TrimSpace(text[1:])
	return command, command != ""
}

// shellResultMsg carries the output of a finished `!` shell command. gen ties it
// to the startShell that launched it so a late result from an interrupted
// command isn't applied to a newer one.
type shellResultMsg struct {
	gen    int
	output string
}

func runShellCmd(agent AgentRunner, ctx context.Context, gen int, command string) tea.Cmd {
	return func() tea.Msg {
		out, _ := agent.RunShellCommand(ctx, command)
		return shellResultMsg{gen: gen, output: out}
	}
}
