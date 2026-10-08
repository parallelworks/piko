package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/internal/auth"
)

const testAuthorizeURL = "https://platform.test/api/oidc/authorize?client_id=pw-cli&redirect_uri=http%3A%2F%2F127.0.0.1%3A5000%2Fcallback&response_type=code&state=abcdefghijklmnop&code_challenge=0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"

// pumpSignIn runs the sign-in's commands as a program would, feeding each sign-in message back
// into the model until the sign-in ends, and returns the command the ending scheduled.
func pumpSignIn(t *testing.T, m FSModel, cmd tea.Cmd) (FSModel, tea.Cmd) {
	t.Helper()
	return pumpSignInUntil(t, m, cmd, func(msg signInMsg) bool { return msg.done })
}

// pumpSignInUntil feeds sign-in messages into the model until stop matches one.
func pumpSignInUntil(t *testing.T, m FSModel, cmd tea.Cmd, stop func(signInMsg) bool) (FSModel, tea.Cmd) {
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
			if stop(signIn) {
				return m, c
			}
			launch(c)
		case <-timeout:
			t.Fatal("the sign-in never reached the expected point")
		}
	}
}

// openWaitingSignIn opens /auth on a sign-in that shows its prompt and then waits for approval.
func openWaitingSignIn(t *testing.T, agent *stubAgent, width int) (FSModel, *signInSurface) {
	t.Helper()
	agent.mode = "accept-edits"
	agent.signInWait = true
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), width, 40)
	mm, cmd := m.submitMessage("/auth")
	m = mm.(FSModel)
	s := requireSurface[*signInSurface](t, m)
	m, _ = pumpSignInUntil(t, m, cmd, func(msg signInMsg) bool { return msg.browser != nil || msg.device != nil })
	t.Cleanup(s.cancel)
	return m, s
}

func panelText(s *signInSurface, width int) string {
	return ansi.Strip(s.view(width, 100))
}

// stubClipboard records what a copy writes to the clipboard.
func stubClipboard(t *testing.T) *[]string {
	t.Helper()
	for _, name := range []string{"SSH_CONNECTION", "SSH_TTY", "PWTTY"} {
		t.Setenv(name, "")
	}
	origWrite, origFor := clipboardWrite, signInCopiedFor
	var copied []string
	clipboardWrite = func(text string) error {
		copied = append(copied, text)
		return nil
	}
	signInCopiedFor = 0
	t.Cleanup(func() { clipboardWrite, signInCopiedFor = origWrite, origFor })
	return &copied
}

func TestFSAuthShowsTheBrowserLinkInItsOwnPanel(t *testing.T) {
	agent := &stubAgent{signInBrowser: &auth.BrowserPrompt{Host: "platform.test", URL: testAuthorizeURL}}
	m, s := openWaitingSignIn(t, agent, 80)

	shown := panelText(s, 80)
	for _, want := range []string{"Sign in to platform.test", "Browser didn't open? Use the URL below (c to copy)", "Waiting for you to approve in the browser", "esc to cancel"} {
		if !strings.Contains(shown, want) {
			t.Errorf("panel is missing %q:\n%s", want, shown)
		}
	}
	if transcriptHas(m.cur().items, "platform.test/api/oidc") {
		t.Error("the link went to the transcript as well as the panel")
	}
}

// The authorize URL is longer than a row, so each row it wraps onto has to open the whole URL.
func TestFSAuthPanelLinksTheWholeWrappedURL(t *testing.T) {
	for _, width := range []int{40, 80, 120} {
		copied := stubClipboard(t)
		agent := &stubAgent{signInBrowser: &auth.BrowserPrompt{Host: "platform.test", URL: testAuthorizeURL}}
		m, s := openWaitingSignIn(t, agent, width)
		pressCopy(t, m, 'c')
		if len(*copied) != 1 {
			t.Fatalf("width %d: nothing was copied", width)
		}

		var linked int
		var urlText strings.Builder
		for _, row := range s.rows(width) {
			if w := lipgloss.Width(row); w > width {
				t.Errorf("width %d: a row is %d columns wide: %q", width, w, ansi.Strip(row))
			}
			spans := extractLinkSpans(row)
			for _, span := range spans {
				if span.url != testAuthorizeURL {
					t.Errorf("width %d: a row links %q, want the whole URL", width, span.url)
				}
				linked++
			}
			if len(spans) > 0 {
				urlText.WriteString(strings.TrimSpace(ansi.Strip(row)))
			}
		}
		if linked < 2 {
			t.Errorf("width %d: %d rows link the URL, want every row it wraps onto", width, linked)
		}
		if urlText.String() != testAuthorizeURL {
			t.Errorf("width %d: the linked rows read %q, want the full URL", width, urlText.String())
		}
	}
}

// pressCopy presses k and feeds the copy's outcome back, as a program would.
func pressCopy(t *testing.T, m FSModel, k rune) FSModel {
	t.Helper()
	next, cmd := m.Update(tea.KeyPressMsg{Code: k, Text: string(k)})
	m = next.(FSModel)
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case signInCopyMsg:
		next, c := m.Update(msg)
		m = next.(FSModel)
		execCmds(c)
	case tea.BatchMsg:
		for _, c := range msg {
			execCmds(c)
		}
	}
	return m
}

// stubOSC52 records what a copy asks the terminal to put on the clipboard.
func stubOSC52(t *testing.T) *[]string {
	t.Helper()
	orig := setClipboard
	var requested []string
	setClipboard = func(text string) tea.Cmd {
		requested = append(requested, text)
		return nil
	}
	t.Cleanup(func() { setClipboard = orig })
	return &requested
}

func TestFSAuthCopiesTheBrowserLink(t *testing.T) {
	copied := stubClipboard(t)
	agent := &stubAgent{signInBrowser: &auth.BrowserPrompt{Host: "platform.test", URL: testAuthorizeURL}}
	m, s := openWaitingSignIn(t, agent, 80)

	m = pressCopy(t, m, 'c')
	if len(*copied) != 1 || (*copied)[0] != testAuthorizeURL {
		t.Fatalf("copied %q, want the authorize URL", *copied)
	}
	if !strings.Contains(panelText(s, 80), "Copied URL") {
		t.Error("the panel did not confirm the copy")
	}
	next, _ := m.Update(signInCopiedMsg{from: s, gen: s.copyGen})
	m = next.(FSModel)
	if strings.Contains(panelText(s, 80), "Copied URL") {
		t.Error("the copy confirmation stayed after it expired")
	}
	if m.host.owner() != s {
		t.Error("copying closed the panel")
	}
}

// An OSC 52 request may be ignored, so only a native write that landed says Copied.
func TestFSAuthCopyOnlyRequestedWithoutTheNativeClipboard(t *testing.T) {
	cases := map[string]func(t *testing.T){
		"over SSH": func(t *testing.T) { t.Setenv("SSH_TTY", "/dev/pts/0") },
		"native write failed": func(*testing.T) {
			clipboardWrite = func(string) error { return errors.New("no clipboard") }
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			stubClipboard(t)
			requested := stubOSC52(t)
			setup(t)
			agent := &stubAgent{signInBrowser: &auth.BrowserPrompt{Host: "platform.test", URL: testAuthorizeURL}}
			m, s := openWaitingSignIn(t, agent, 80)

			pressCopy(t, m, 'c')
			if len(*requested) != 1 || (*requested)[0] != testAuthorizeURL {
				t.Fatalf("OSC 52 requested %q, want the authorize URL", *requested)
			}
			shown := panelText(s, 80)
			if !strings.Contains(shown, "Copy requested for URL") || strings.Contains(shown, "Copied") {
				t.Errorf("the panel claims more than a copy request:\n%s", shown)
			}
		})
	}
}

func TestFSAuthShowsAndCopiesTheDeviceCode(t *testing.T) {
	copied := stubClipboard(t)
	agent := &stubAgent{
		signInLines:  []string{"Could not open a browser, so signing in with a code instead."},
		signInDevice: &auth.DeviceCodePrompt{Host: "platform.test", VerificationUri: "https://platform.test/device", UserCode: "BCDF-GHJK", DeviceName: "build-box"},
	}
	m, s := openWaitingSignIn(t, agent, 80)

	shown := panelText(s, 80)
	for _, want := range []string{"Sign in to platform.test", "https://platform.test/device", "Enter this code at the URL, then approve", "BCDF-GHJK", `"build-box"`, "Could not open a browser", "c to copy code · u to copy URL"} {
		if !strings.Contains(shown, want) {
			t.Errorf("panel is missing %q:\n%s", want, shown)
		}
	}
	linked := false
	for _, row := range s.rows(80) {
		for _, span := range extractLinkSpans(row) {
			linked = linked || span.url == "https://platform.test/device"
		}
	}
	if !linked {
		t.Error("the device page is not a link")
	}
	for _, row := range s.rows(40) {
		if w := lipgloss.Width(row); w > 40 {
			t.Errorf("at 40 columns a row is %d wide: %q", w, ansi.Strip(row))
		}
	}
	if short := ansi.Strip(s.view(80, m.host.budget(24))); !strings.Contains(short, "BCDF-GHJK") || !strings.Contains(short, "esc to cancel") {
		t.Errorf("an 80x24 terminal loses the code or the keys:\n%s", short)
	}

	for _, k := range []rune{'c', 'u'} {
		m = pressCopy(t, m, k)
	}
	if want := []string{"BCDF-GHJK", "https://platform.test/device"}; fmt.Sprint(*copied) != fmt.Sprint(want) {
		t.Errorf("copied %q, want %q", *copied, want)
	}
}

func TestFSAuthClickOpensTheLink(t *testing.T) {
	orig := openSignInLink
	opened := make(chan string, 1)
	openSignInLink = func(_ context.Context, url string) bool {
		opened <- url
		return true
	}
	t.Cleanup(func() { openSignInLink = orig })
	agent := &stubAgent{signInBrowser: &auth.BrowserPrompt{Host: "platform.test", URL: testAuthorizeURL}}
	_, s := openWaitingSignIn(t, agent, 80)

	s.view(80, 100)
	for row, line := range s.rows(80) {
		spans := extractLinkSpans(line)
		if len(spans) == 0 {
			continue
		}
		if _, _, took := s.mouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: spans[0].start - 1}, row); took {
			t.Error("a click beside the link opened it")
		}
		_, cmd, took := s.mouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: spans[0].start}, row)
		if !took || cmd == nil {
			t.Fatal("a click on the link was not taken")
		}
		cmd()
		if got := <-opened; got != testAuthorizeURL {
			t.Errorf("opened %q, want the authorize URL", got)
		}
		return
	}
	t.Fatal("no row holds the link")
}

// A device code means no browser here reaches the person, so a click leaves the link to their terminal.
func TestFSAuthDeviceLinkClickOpensNothingHere(t *testing.T) {
	orig := openSignInLink
	openSignInLink = func(context.Context, string) bool {
		t.Error("a click opened a browser on the machine pw code runs on")
		return true
	}
	t.Cleanup(func() { openSignInLink = orig })
	agent := &stubAgent{signInDevice: &auth.DeviceCodePrompt{Host: "platform.test", VerificationUri: "https://platform.test/device", UserCode: "BCDF-GHJK"}}
	_, s := openWaitingSignIn(t, agent, 80)

	s.view(80, 100)
	clicked := false
	for row, line := range s.shown {
		for _, span := range extractLinkSpans(line) {
			clicked = true
			if _, cmd, took := s.mouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: span.start}, row); took || cmd != nil {
				t.Error("a click on the device page's link was taken")
			}
		}
	}
	if !clicked {
		t.Fatal("no row holds the link")
	}
}

func TestFSAuthSignsInAndClosesThePanel(t *testing.T) {
	agent := &stubAgent{
		mode:          "accept-edits",
		signInLines:   []string{"No OS credential store is available, so the sign-in is saved in plain text in the credentials file."},
		signInBrowser: &auth.BrowserPrompt{Host: "platform.test", URL: testAuthorizeURL},
		signInResult:  "Re-authenticated as bob. You can continue chatting.",
	}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)

	mm, cmd := m.submitMessage("/auth")
	m = mm.(FSModel)
	requireSurface[*signInSurface](t, m)
	m, _ = pumpSignIn(t, m, cmd)

	for _, want := range []string{"Re-authenticated as bob", "saved in plain text"} {
		if !transcriptHas(m.cur().items, want) {
			t.Errorf("transcript is missing %q", want)
		}
	}
	if m.host.owner() != nil {
		t.Error("the sign-in's panel stayed open after it ended")
	}
	if agent.reauthCount != 1 || agent.reauthCred != "" {
		t.Errorf("sign-ins = %d with pasted credential %q, want one browser sign-in", agent.reauthCount, agent.reauthCred)
	}
	if len(agent.appended) != 0 {
		t.Errorf("/auth was saved to input history: %v", agent.appended)
	}
}

// A failure stays in the panel until it is closed, then lands in the transcript.
func TestFSAuthReportsAFailedSignIn(t *testing.T) {
	agent := &stubAgent{
		mode:         "accept-edits",
		signInLines:  []string{"Could not sign the unsaved login out on the platform"},
		signInDevice: &auth.DeviceCodePrompt{Host: "platform.test", VerificationUri: "https://platform.test/device", UserCode: "BCDF-GHJK"},
		signInErr:    errors.New("the sign-in was denied"),
	}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
	m.cur().queued = []string{"next prompt"}

	mm, cmd := m.submitMessage("/auth")
	m, _ = pumpSignIn(t, mm.(FSModel), cmd)
	s := requireSurface[*signInSurface](t, m)
	shown := panelText(s, 80)
	if !strings.Contains(shown, "Sign-in failed: the sign-in was denied") || !strings.Contains(shown, "esc to close") {
		t.Errorf("panel does not show the failure:\n%s", shown)
	}
	if strings.Contains(shown, "BCDF-GHJK") {
		t.Errorf("panel still offers the failed sign-in's code:\n%s", shown)
	}
	if s.loading() {
		t.Error("the failed sign-in still shows as loading")
	}
	if len(m.cur().queued) != 1 {
		t.Error("the queue went out while the failure was still showing")
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.host.owner() != nil {
		t.Fatal("esc did not close the failed sign-in")
	}
	for _, want := range []string{"Re-authentication failed: the sign-in was denied", "Could not sign the unsaved login out"} {
		if !transcriptHas(m.cur().items, want) {
			t.Errorf("transcript is missing %q after the failure closed", want)
		}
	}
	if transcriptHas(m.cur().items, signInCancelled) {
		t.Error("closing a failed sign-in said it was cancelled")
	}
	if len(m.cur().queued) != 0 {
		t.Errorf("queued = %v after the failure closed, want it sent", m.cur().queued)
	}
}

// internal/auth names pw auth for these; inside pw code the way to sign in again is /auth.
func TestFSAuthFailurePointsAtAuthAgain(t *testing.T) {
	for _, err := range []error{auth.ErrSignInCodeExpired, auth.ErrSignInExpired} {
		agent := &stubAgent{mode: "accept-edits", signInErr: err}
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)

		mm, cmd := m.submitMessage("/auth")
		m, _ = pumpSignIn(t, mm.(FSModel), cmd)
		var shown strings.Builder
		shown.WriteString(panelText(requireSurface[*signInSurface](t, m), 80))
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
		for _, it := range m.cur().items {
			if n, ok := it.(*noticeItem); ok {
				shown.WriteString(n.text + "\n")
			}
		}
		if !strings.Contains(shown.String(), "run /auth again") || strings.Contains(shown.String(), "pw auth") {
			t.Errorf("the failure for %q shows %q, want it to point at /auth", err, shown.String())
		}
	}
}

// FIXME(#21215): remove once every deployment ships the built-in pw-cli client.
func TestFSAuthFallsBackToPasteWithoutBrowserSignIn(t *testing.T) {
	withInlineAuthPrompt(t)
	agent := &stubAgent{mode: "accept-edits", signInErr: fmt.Errorf("%w: this platform does not support it yet", ErrPasteSignIn)}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)

	mm, cmd := m.submitMessage("/auth")
	m, paste := pumpSignIn(t, mm.(FSModel), cmd)
	if m.host.owner() != nil {
		t.Error("the panel stayed open over the paste prompt")
	}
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

// esc and ctrl+c both abandon the sign-in, which stops waiting on the browser or the code.
func TestFSAuthCancelAbandonsTheSignIn(t *testing.T) {
	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyEscape}, {Code: 'c', Mod: tea.ModCtrl}} {
		ended := make(chan struct{})
		agent := &stubAgent{signInEnded: ended, signInBrowser: &auth.BrowserPrompt{Host: "platform.test", URL: testAuthorizeURL}}
		m, s := openWaitingSignIn(t, agent, 80)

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

// What queued behind a /auth that ran when a turn ended goes out once the sign-in ends.
func TestFSAuthDrainsTheQueueWhenItEnds(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", signInResult: "Re-authenticated as bob. You can continue chatting."}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
	m.cur().queued = []string{"next prompt"}

	mm, cmd := m.submitMessage("/auth")
	m, _ = pumpSignIn(t, mm.(FSModel), cmd)
	if len(m.cur().queued) != 0 {
		t.Errorf("queued = %v after the sign-in ended, want it sent", m.cur().queued)
	}
}
