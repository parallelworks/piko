package tui

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"

	tea "charm.land/bubbletea/v2"
)

type authResultMsg struct {
	result string
	err    error
}

var authPromptCmd = func(ctx context.Context, agent AgentRunner) tea.Cmd {
	var credential bytes.Buffer
	cmd := exec.Command(os.Args[0], "__prompt-secret")
	cmd.Stdout = &credential
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		if promptWasCancelled(err) {
			return authResultMsg{result: "Re-authentication cancelled."}
		}
		if err != nil {
			return authResultMsg{err: err}
		}
		secret := strings.TrimSpace(credential.String())
		if secret == "" {
			return authResultMsg{result: "Re-authentication cancelled."}
		}
		result, err := agent.ReauthenticateWithCredential(ctx, secret)
		return authResultMsg{result: result, err: err}
	})
}

func promptWasCancelled(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "interrupt")
}
