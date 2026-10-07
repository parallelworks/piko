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

// shellResultMsg is a finished `!` command's output, for the session that ran it.
type shellResultMsg struct {
	from   *agentSession
	run    *shellRun
	output string
}

func runShellCmd(s *agentSession, ctx context.Context, run *shellRun) tea.Cmd {
	agent := s.agent
	return func() tea.Msg {
		out, _ := agent.RunShellCommand(ctx, run.command)
		return shellResultMsg{from: s, run: run, output: out}
	}
}
