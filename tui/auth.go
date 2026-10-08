package tui

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/internal/auth"
)

// ErrPasteSignIn means the session cannot sign in through the browser, so /auth asks for a pasted credential.
var ErrPasteSignIn = errors.New("browser sign-in is unavailable")

const signInCancelled = "Sign-in cancelled."

// signInURL is linked whole, or a terminal opens just the first row of a wrapped authorize URL.
var signInURL = regexp.MustCompile(`https?://\S+`)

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

// signInEvent is one line the sign-in prints, or, with done set, how it ended.
type signInEvent struct {
	text   string
	done   bool
	result string
	err    error
}

// signInMsg carries a sign-in event; from drops a cancelled sign-in's late events.
type signInMsg struct {
	from *signInSurface
	signInEvent
}

// signInSurface waits on a browser or device-code sign-in; esc or ctrl+c abandons it.
type signInSurface struct {
	spinnerSurface
	ctx    context.Context
	cancel context.CancelFunc
	events chan signInEvent
}

func newSignInSurface(ctx context.Context) *signInSurface {
	ctx, cancel := context.WithCancel(ctx)
	return &signInSurface{
		fetch:  newListFetch("Waiting for sign-in (esc to cancel)..."),
		ctx:    ctx,
		cancel: cancel,
		events: make(chan signInEvent),
	}
}

// Write hands what the sign-in prints to the transcript, in order with how it ends.
func (s *signInSurface) Write(p []byte) (int, error) {
	if text := strings.Trim(string(p), "\n"); text != "" {
		s.send(signInEvent{text: text})
	}
	return len(p), nil
}

func (s *signInSurface) send(ev signInEvent) {
	select {
	case s.events <- ev:
	case <-s.ctx.Done():
	}
}

// begin runs the sign-in off the UI goroutine; next delivers what it reports.
func (s *signInSurface) begin(agent AgentRunner) tea.Cmd {
	run := func() tea.Msg {
		result, err := agent.SignIn(s.ctx, s)
		s.send(signInEvent{done: true, result: result, err: err})
		return nil
	}
	return s.start(tea.Batch(run, s.next()))
}

func (s *signInSurface) next() tea.Cmd {
	return func() tea.Msg {
		select {
		case ev := <-s.events:
			return signInMsg{from: s, signInEvent: ev}
		case <-s.ctx.Done():
			return nil
		}
	}
}

func (s *signInSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	if k, ok := msg.(tea.KeyPressMsg); ok && key.Matches(k, globalKeys.escape) {
		return s.interrupt()
	}
	return s.spinnerSurface.update(msg)
}

func (*signInSurface) interrupt() (surfaceResult, tea.Cmd) {
	return surfaceResult{close: true, intent: noticeMsg{text: signInCancelled, style: dimStyle}}, nil
}

func (s *signInSurface) closed() { s.cancel() }

// handleSignIn shows the sign-in's instructions as they come, then applies how it ended.
func (m FSModel) handleSignIn(msg signInMsg) (tea.Model, tea.Cmd) {
	if !m.host.isOpen(msg.from) {
		return m, nil
	}
	if !msg.done {
		m.addNotice(signInURL.ReplaceAllStringFunc(msg.text, func(u string) string { return hyperlink(u, u) }), plainStyle)
		m.follow = true
		m.rebuild()
		return m, msg.from.next()
	}
	m.host.close(msg.from)
	if errors.Is(msg.err, ErrPasteSignIn) {
		reason := msg.err.Error()
		m.addNotice(strings.ToUpper(reason[:1])+reason[1:]+". Paste an API key or token instead.", dimStyle)
		m.follow = true
		m.rebuild()
		return m, authPromptCmd(m.ctx, m.agent)
	}
	return m.applyAuthResult(authResultMsg{result: msg.result, err: msg.err})
}

func (m FSModel) applyAuthResult(msg authResultMsg) (tea.Model, tea.Cmd) {
	if m.footerFree() && m.host.owner() == nil {
		m.textarea.Focus()
	}
	if msg.err != nil {
		m.addNotice("Re-authentication failed: "+authFailureText(msg.err), errorStyle)
	} else if msg.result == "Re-authentication cancelled." {
		m.addNotice(msg.result, dimStyle)
	} else {
		m.addNotice(msg.result, successStyle)
		m.client = m.agent.CurrentClient()
		m.catalog.models = nil
	}
	m.follow = true
	m.rebuild()
	return m.drainQueue(nil)
}

// authFailureText points at /auth where internal/auth's message names the pw auth command.
func authFailureText(err error) string {
	switch {
	case errors.Is(err, auth.ErrSignInCodeExpired):
		return "the sign-in code expired before it was approved; run /auth again"
	case errors.Is(err, auth.ErrSignInExpired):
		return "your sign-in has expired or was signed out; run /auth again"
	}
	return err.Error()
}

// startSignIn opens the sign-in; inline credentials are ignored so secrets never reach chat history or recall.
func (m FSModel) startSignIn(inline bool) (tea.Model, tea.Cmd) {
	if inline {
		m.addNotice("Inline credentials are not supported; signing in through the browser.", dimStyle)
	}
	s := newSignInSurface(m.ctx)
	m.openSurface(s)
	m.follow = true
	m.rebuild()
	return m, s.begin(m.agent)
}
