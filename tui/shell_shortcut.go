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

// recordedShellRun splits a `!` run as the conversation records it into its command and output.
func recordedShellRun(text string) (command, output string, ok bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(text), "<shell-input>")
	if !ok {
		return "", "", false
	}
	command, rest, ok = strings.Cut(rest, "</shell-input>")
	if !ok {
		return "", "", false
	}
	rest, ok = strings.CutPrefix(strings.TrimSpace(rest), "<shell-stdout>")
	if !ok {
		return "", "", false
	}
	output, ok = strings.CutSuffix(rest, "</shell-stdout>")
	return command, output, ok
}

// shellResultMsg is a finished `!` command's output, for the session that ran it.
type shellResultMsg struct {
	from     *agentSession
	run      *shellRun
	output   string
	recorded bool // a failed request may have left the run out of the conversation
}

func runShellCmd(s *agentSession, ctx context.Context, run *shellRun) tea.Cmd {
	agent := s.agent
	return func() tea.Msg {
		out, err := agent.RunShellCommand(ctx, run.command)
		return shellResultMsg{from: s, run: run, output: out, recorded: err == nil}
	}
}
