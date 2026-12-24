package tui

import (
	"context"
	"os/exec"

	tea "charm.land/bubbletea/v2"
)

type antigravityAccountService interface {
	SelectAntigravityAccount(context.Context, string) error
	RemoveAntigravityAccount(context.Context, string) error
	AntigravityLoginCommand(string) (*exec.Cmd, func(), error)
}

type antigravityLoginDoneMsg struct {
	name string
	err  error
}

// antigravityOverlay runs the forms of /antigravity that need this terminal or no session, reporting false for those the daemon answers.
func (m FSModel) antigravityOverlay(words []string) (tea.Cmd, bool) {
	svc, ok := m.sessions[0].agent.(antigravityAccountService)
	if !ok || len(words) == 0 || len(words) > 2 {
		return nil, false
	}
	name := "default"
	if len(words) == 2 {
		name = words[1]
	}
	switch {
	case words[0] == "login":
		return loginAntigravityAccount(svc, name), true
	case words[0] == "remove" && len(words) == 2:
		ctx, dim := m.ctx, dimStyle
		return func() tea.Msg {
			if err := svc.RemoveAntigravityAccount(ctx, name); err != nil {
				return noticeMsg{text: err.Error(), style: errorStyle}
			}
			return noticeMsg{text: "Removed Antigravity account " + name, style: dim}
		}, true
	}
	return nil, false
}

func loginAntigravityAccount(svc antigravityAccountService, name string) tea.Cmd {
	cmd, release, err := svc.AntigravityLoginCommand(name)
	if err != nil {
		notice := noticeMsg{text: err.Error(), style: errorStyle}
		return func() tea.Msg { return notice }
	}
	return execProcess(cmd, func(err error) tea.Msg {
		release()
		return antigravityLoginDoneMsg{name: name, err: err}
	})
}

// antigravitySignedIn switches the session to the account a sign-in here just finished for, as a Claude Code sign-in does.
func (m FSModel) antigravitySignedIn(msg antigravityLoginDoneMsg) tea.Cmd {
	if msg.err != nil {
		notice := noticeMsg{text: "Sign-in did not complete: " + msg.err.Error(), style: errorStyle}
		return func() tea.Msg { return notice }
	}
	svc, ok := m.sessions[0].agent.(antigravityAccountService)
	if !ok {
		return nil
	}
	ctx, dim := m.ctx, dimStyle
	return func() tea.Msg {
		if err := svc.SelectAntigravityAccount(ctx, msg.name); err != nil {
			return noticeMsg{text: "Signed in to " + msg.name + ", but this session couldn't switch to it: " + err.Error(), style: errorStyle}
		}
		return noticeMsg{text: "Signed in to Antigravity account " + msg.name, style: dim}
	}
}
