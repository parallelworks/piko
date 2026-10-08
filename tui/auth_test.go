package tui

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// pumpSignIn runs the sign-in's commands as a program would, feeding each sign-in message back
// into the model until the sign-in ends, and returns the command the ending scheduled.
func pumpSignIn(t *testing.T, m FSModel, cmd tea.Cmd) (FSModel, tea.Cmd) {
	t.Helper()
	msgs := make(chan tea.Msg, 64)
	var launch func(tea.Cmd)
	launch = func(c tea.Cmd) {
		if c == nil {
			return
		}
		go func() {
			msg := c()
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, cc := range batch {
					launch(cc)
				}
				return
			}
			select {
			case msgs <- msg:
			default:
			}
		}()
	}
	launch(cmd)
	timeout := time.After(5 * time.Second)
	for {
		select {
		case msg := <-msgs:
			signIn, ok := msg.(signInMsg)
			if !ok {
				continue
			}
			next, c := m.Update(signIn)
			m = next.(FSModel)
			if signIn.done {
				return m, c
			}
			launch(c)
		case <-timeout:
			t.Fatal("the sign-in never ended")
		}
	}
}

func withInlineAuthPrompt(t *testing.T) {
	t.Helper()
	orig := authPromptCmd
	authPromptCmd = func(ctx context.Context, agent AgentRunner) tea.Cmd {
		return func() tea.Msg {
			result, err := agent.ReauthenticateWithCredential(ctx, "stub-secret")
			return authResultMsg{result: result, err: err}
		}
	}
	t.Cleanup(func() { authPromptCmd = orig })
}

// The device code is what the person types on another device, so it has to land in the transcript.
func TestFSAuthSignsInThroughTheBrowser(t *testing.T) {
	agent := &stubAgent{
		mode:         "accept-edits",
		signInLines:  []string{"To sign in, open this page on any device:", "  https://platform.test/device", "and enter the code:", "  WDJB-MJHT"},
		signInResult: "Re-authenticated as bob. You can continue chatting.",
	}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)

	mm, cmd := m.submitMessage("/auth")
	m = mm.(FSModel)
	requireSurface[*signInSurface](t, m)
	m, _ = pumpSignIn(t, m, cmd)

	for _, want := range []string{"https://platform.test/device", "WDJB-MJHT", "Re-authenticated as bob"} {
		if !transcriptHas(m.cur().items, want) {
			t.Errorf("transcript is missing %q", want)
		}
	}
	if m.host.owner() != nil {
		t.Error("the sign-in's surface stayed open after it ended")
	}
	if agent.reauthCount != 1 || agent.reauthCred != "" {
		t.Errorf("sign-ins = %d with pasted credential %q, want one browser sign-in", agent.reauthCount, agent.reauthCred)
	}
	if len(agent.appended) != 0 {
		t.Errorf("/auth was saved to input history: %v", agent.appended)
	}
}

func TestFSAuthReportsAFailedSignIn(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", signInErr: errors.New("the sign-in was denied")}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)

	mm, cmd := m.submitMessage("/auth")
	m, _ = pumpSignIn(t, mm.(FSModel), cmd)
	if !transcriptHas(m.cur().items, "Re-authentication failed: the sign-in was denied") {
		t.Error("the failure was not shown")
	}
}

// FIXME(#21215): remove once every deployment ships the built-in pw-cli client.
func TestFSAuthFallsBackToPasteWithoutBrowserSignIn(t *testing.T) {
	withInlineAuthPrompt(t)
	agent := &stubAgent{mode: "accept-edits", signInErr: fmt.Errorf("%w: this platform does not support it yet", ErrPasteSignIn)}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)

	mm, cmd := m.submitMessage("/auth")
	m, paste := pumpSignIn(t, mm.(FSModel), cmd)
	if !transcriptHas(m.cur().items, "Browser sign-in is unavailable: this platform does not support it yet.") {
		t.Error("the fallback did not say why it asks for a credential")
	}
	if paste == nil {
		t.Fatal("no paste prompt followed")
	}
	next, _ := m.Update(paste())
	m = next.(FSModel)
	if agent.reauthCred != "stub-secret" {
		t.Errorf("pasted credential = %q, want the prompt's", agent.reauthCred)
	}
	if !transcriptHas(m.cur().items, "stub reauth") {
		t.Error("the pasted sign-in's result was not shown")
	}
}

// esc and ctrl+c both abandon the sign-in, which stops waiting on the browser or the code.
func TestFSAuthCancelAbandonsTheSignIn(t *testing.T) {
	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyEscape}, {Code: 'c', Mod: tea.ModCtrl}} {
		ended := make(chan struct{})
		agent := &stubAgent{mode: "accept-edits", signInWait: true, signInEnded: ended}
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)

		mm, cmd := m.submitMessage("/auth")
		m = mm.(FSModel)
		s := requireSurface[*signInSurface](t, m)
		go execCmds(cmd)
		m = fsKey(t, m, k)

		if m.host.owner() != nil {
			t.Fatalf("%s: the sign-in is still open", k)
		}
		if !transcriptHas(m.cur().items, signInCancelled) {
			t.Errorf("%s: no cancel notice", k)
		}
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the sign-in kept waiting after it was cancelled", k)
		}
		next, _ := m.Update(signInMsg{from: s, done: true, result: "Re-authenticated as bob."})
		m = next.(FSModel)
		if transcriptHas(m.cur().items, "Re-authenticated as bob") {
			t.Errorf("%s: the abandoned sign-in's late result was applied", k)
		}
	}
}
