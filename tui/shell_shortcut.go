package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// isShellPrefix trims so shell mode agrees with submitMessage, which runs the trimmed value.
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
	reply    *TurnStartedMsg
}

func runShellCmd(s *agentSession, ctx context.Context, run *shellRun) tea.Cmd {
	agent := s.agent
	updates := make(chan serverapi.ShellProgress, 1)
	result := func() tea.Msg {
		defer close(updates)
		res, err := agent.RunShellCommand(ctx, run.command, func(p serverapi.ShellProgress) {
			// The newest replaces one not yet drawn; its one sender never finds the slot taken.
			select {
			case <-updates:
			default:
			}
			updates <- p
		})
		return shellResultMsg{from: s, run: run, output: res.Output, recorded: err == nil, reply: res.Reply}
	}
	return tea.Batch(result, readShellProgress(run, updates))
}

// shellProgressMsg is a running `!` command's newest output; reading on from updates hears the next.
type shellProgressMsg struct {
	run      *shellRun
	progress serverapi.ShellProgress
	updates  <-chan serverapi.ShellProgress
}

func readShellProgress(run *shellRun, updates <-chan serverapi.ShellProgress) tea.Cmd {
	return func() tea.Msg {
		p, ok := <-updates
		if !ok {
			return nil
		}
		return shellProgressMsg{run: run, progress: p, updates: updates}
	}
}
