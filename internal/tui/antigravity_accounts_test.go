package tui

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type antigravityAccountAgent struct {
	*accountTestAgent
	selected, removed []string
	refusal           error
}

func (s *antigravityAccountAgent) SelectAntigravityAccount(_ context.Context, name string) error {
	s.selected = append(s.selected, name)
	return s.refusal
}

func (s *antigravityAccountAgent) RemoveAntigravityAccount(_ context.Context, name string) error {
	s.removed = append(s.removed, name)
	return s.refusal
}

func (s *antigravityAccountAgent) AntigravityLoginCommand(string) (*exec.Cmd, func(), error) {
	return nil, nil, s.refusal
}

func antigravityAccountModel(t *testing.T) (FSModel, *antigravityAccountAgent) {
	t.Helper()
	agent := &antigravityAccountAgent{accountTestAgent: accountFixture()}
	return sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Banner: Banner{Note: "piko"}}), 100, 24), agent
}

func accountScreen(m FSModel) string {
	return strings.Join(strings.Fields(ansi.Strip(m.View().Content)), " ")
}

func TestAntigravityRemoveSaysWhatTheDaemonAnswered(t *testing.T) {
	m, agent := antigravityAccountModel(t)
	remove := func() string {
		t.Helper()
		m.composer.textarea.SetValue("/antigravity remove work")
		next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = landAccountCommands(t, next.(FSModel), cmd)
		return accountScreen(m)
	}
	if view := remove(); !strings.Contains(view, "Removed Antigravity account work") {
		t.Fatalf("the removal went unreported:\n%s", view)
	}
	agent.refusal = errors.New("a session on this computer uses it")
	if view := remove(); !strings.Contains(view, "a session on this computer uses it") {
		t.Fatalf("a refused removal went unreported:\n%s", view)
	}
	if !slices.Equal(agent.removed, []string{"work", "work"}) {
		t.Fatalf("removed = %v", agent.removed)
	}
}

func TestAntigravitySignInSwitchesTheSessionToTheAccount(t *testing.T) {
	m, agent := antigravityAccountModel(t)
	finish := func(msg antigravityLoginDoneMsg) string {
		t.Helper()
		next, cmd := m.Update(msg)
		m = landAccountCommands(t, next.(FSModel), cmd)
		return accountScreen(m)
	}
	if view := finish(antigravityLoginDoneMsg{name: "home", err: errors.New("exit status 1")}); !strings.Contains(view, "Sign-in did not complete: exit status 1") {
		t.Fatalf("a failed sign-in went unreported:\n%s", view)
	}
	if len(agent.selected) != 0 {
		t.Fatalf("a failed sign-in switched to %v", agent.selected)
	}
	if view := finish(antigravityLoginDoneMsg{name: "work"}); !strings.Contains(view, "Signed in to Antigravity account work") {
		t.Fatalf("the sign-in went unreported:\n%s", view)
	}
	if !slices.Equal(agent.selected, []string{"work"}) {
		t.Fatalf("selected = %v", agent.selected)
	}
}

func TestAntigravityLoginThatCantStartSaysWhy(t *testing.T) {
	m, agent := antigravityAccountModel(t)
	agent.refusal = errors.New("the Antigravity CLI isn't installed")
	m.composer.textarea.SetValue("/antigravity login work")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAccountCommands(t, next.(FSModel), cmd)
	if view := accountScreen(m); !strings.Contains(view, "the Antigravity CLI isn't installed") {
		t.Fatalf("the refusal went unreported:\n%s", view)
	}
}
