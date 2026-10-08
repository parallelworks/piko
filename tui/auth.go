package tui

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/internal/browser"
	"github.com/parallelworks/core/internal/auth"
)

// ErrPasteSignIn means the session cannot sign in through the browser, so /auth asks for a pasted credential.
var ErrPasteSignIn = errors.New("browser sign-in is unavailable")

const signInCancelled = "Sign-in cancelled."

var (
	// signInCopiedFor is how long the panel says what it just copied.
	signInCopiedFor = 2 * time.Second
	openSignInLink  = browser.Open
)

var (
	signInKeys = struct {
		copy, copyURL key.Binding
	}{
		copy:    key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "copy")),
		copyURL: key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "copy URL")),
	}
	signInCodeStyle = searchBoxStyle.Inherit(accentStyle).Bold(true).Padding(0, 2)
)

type authResultMsg struct {
	result string
	err    error
	// notes are the sign-in's other lines, such as warnings, posted ahead of how it ended.
	notes []string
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

// signInEvent is one thing the sign-in reports: a line it prints, the page or code it waits on, or how it ended.
type signInEvent struct {
	note    string
	browser *auth.BrowserPrompt
	device  *auth.DeviceCodePrompt
	done    bool
	result  string
	err     error
}

// signInMsg carries a sign-in event; from drops a cancelled sign-in's late events.
type signInMsg struct {
	from *signInSurface
	signInEvent
}

// signInCopiedMsg clears the copy confirmation unless a later copy replaced it.
type signInCopiedMsg struct {
	from *signInSurface
	gen  int
}

// signInCopyMsg is how a copy's native clipboard write went.
type signInCopyMsg struct {
	from *signInSurface
	gen  int
	what string
	text string
	err  error
}

// signInSurface shows a browser or device-code sign-in until it ends; esc or ctrl+c abandons it.
type signInSurface struct {
	fetch   listFetch
	ctx     context.Context
	cancel  context.CancelFunc
	events  chan signInEvent
	notes   []string
	browser *auth.BrowserPrompt
	device  *auth.DeviceCodePrompt
	failed  error
	// copied names what the last copy took; copyLanded says the system clipboard has it, not just an OSC 52 request.
	copied     string
	copyLanded bool
	copyGen    int
	// shown is what the last view drew, which a click is matched against.
	shown []string
}

func newSignInSurface(ctx context.Context) *signInSurface {
	ctx, cancel := context.WithCancel(ctx)
	return &signInSurface{
		fetch:  newListFetch("Starting sign-in…"),
		ctx:    ctx,
		cancel: cancel,
		events: make(chan signInEvent),
	}
}

// Write takes the other lines the sign-in prints, such as a fallback to a code or a warning.
func (s *signInSurface) Write(p []byte) (int, error) {
	if text := sanitizePanelText(strings.Trim(string(p), "\n")); text != "" {
		s.send(signInEvent{note: text})
	}
	return len(p), nil
}

func (s *signInSurface) BrowserURL(p auth.BrowserPrompt) { s.send(signInEvent{browser: &p}) }

// DeviceCode strips control characters from the platform's code and page, which the panel draws inside a link.
func (s *signInSurface) DeviceCode(p auth.DeviceCodePrompt) {
	p.VerificationUri, p.UserCode = sanitizeLabel(p.VerificationUri), sanitizeLabel(p.UserCode)
	s.send(signInEvent{device: &p})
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
	return s.fetch.start(tea.Batch(run, s.next()))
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

// apply records what the sign-in reported, before it ends.
func (s *signInSurface) apply(ev signInEvent) {
	switch {
	case ev.browser != nil:
		s.browser, s.device = ev.browser, nil
		s.fetch.label = "Waiting for you to approve in the browser…"
	case ev.device != nil:
		s.device, s.browser = ev.device, nil
		s.fetch.label = "Waiting for you to approve…"
	case ev.note != "":
		s.notes = append(s.notes, ev.note)
	}
}

// fail keeps the panel open on the error until the person closes it.
func (s *signInSurface) fail(err error) {
	s.failed = err
	s.fetch.pending = false
	s.cancel()
}

func (*signInSurface) bindings() []key.Binding {
	return []key.Binding{signInKeys.copy, signInKeys.copyURL, globalKeys.escape}
}

func (s *signInSurface) loading() bool { return s.fetch.loading() }

func (s *signInSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		return surfaceResult{}, s.fetch.tick(msg)
	case signInCopiedMsg:
		if msg.from == s && msg.gen == s.copyGen {
			s.copied = ""
		}
	case signInCopyMsg:
		if msg.from != s || msg.gen != s.copyGen {
			return surfaceResult{}, nil
		}
		expire := s.copyNote(msg.what, msg.err == nil)
		if msg.err != nil {
			return surfaceResult{}, tea.Batch(setClipboard(msg.text), expire)
		}
		return surfaceResult{}, expire
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, globalKeys.escape):
			return s.interrupt()
		case s.failed != nil:
		case key.Matches(msg, signInKeys.copy):
			if s.device != nil {
				return surfaceResult{}, s.copy("code", s.device.UserCode)
			}
			if s.browser != nil {
				return surfaceResult{}, s.copy("URL", s.browser.URL)
			}
		case key.Matches(msg, signInKeys.copyURL):
			if url := s.url(); url != "" {
				return surfaceResult{}, s.copy("URL", url)
			}
		}
	}
	return surfaceResult{}, nil
}

func (s *signInSurface) url() string {
	switch {
	case s.device != nil:
		return s.device.VerificationUri
	case s.browser != nil:
		return s.browser.URL
	}
	return ""
}

// copy writes the clipboard the way a transcript selection does: natively, else an OSC 52 request it can't confirm.
func (s *signInSurface) copy(what, text string) tea.Cmd {
	s.copyGen++
	s.copied = ""
	gen := s.copyGen
	if osc52Only() {
		return tea.Batch(setClipboard(text), s.copyNote(what, false))
	}
	return func() tea.Msg {
		return signInCopyMsg{from: s, gen: gen, what: what, text: text, err: clipboardWrite(text)}
	}
}

// copyNote shows what the copy did until signInCopiedFor passes.
func (s *signInSurface) copyNote(what string, landed bool) tea.Cmd {
	s.copied, s.copyLanded = what, landed
	gen := s.copyGen
	return tea.Tick(signInCopiedFor, func(time.Time) tea.Msg { return signInCopiedMsg{from: s, gen: gen} })
}

func (s *signInSurface) interrupt() (surfaceResult, tea.Cmd) {
	if s.failed != nil {
		return surfaceResult{close: true, intent: authResultMsg{err: s.failed, notes: s.notes}}, nil
	}
	return surfaceResult{close: true, intent: noticeMsg{text: signInCancelled, style: dimStyle}}, nil
}

func (s *signInSurface) closed() { s.cancel() }

// mouse opens the link under a click, which a terminal capturing the mouse would not.
// A device-code sign-in means no browser here reaches the person, so its link is left to their terminal.
func (s *signInSurface) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	click, ok := msg.(tea.MouseClickMsg)
	if !ok || click.Button != tea.MouseLeft || s.device != nil || row < 0 || row >= len(s.shown) {
		return surfaceResult{}, nil, false
	}
	for _, span := range extractLinkSpans(s.shown[row]) {
		if click.X < span.start || click.X >= span.end {
			continue
		}
		url, ctx := span.url, s.ctx
		return surfaceResult{}, func() tea.Msg {
			openSignInLink(context.WithoutCancel(ctx), url)
			return nil
		}, true
	}
	return surfaceResult{}, nil, false
}

func (s *signInSurface) view(width, maxHeight int) string {
	rows := s.rows(width)
	// Dropping the spacing keeps the spinner and keys in sight on a short terminal.
	if len(rows) > maxHeight {
		rows = slices.DeleteFunc(rows, func(row string) bool { return row == "" })
	}
	s.shown = strings.Split(clampLines(strings.Join(rows, "\n"), maxHeight), "\n")
	return strings.Join(s.shown, "\n")
}

func (s *signInSurface) rows(width int) []string {
	inner := max(width-4, 10)
	var b strings.Builder
	title := "Sign in"
	if host := s.host(); host != "" {
		title = "Sign in to " + host
	}
	b.WriteString(panelHeader(title, width) + "\n\n")
	para := func(text string, style lipgloss.Style) {
		for line := range strings.SplitSeq(ansi.Wrap(text, inner, ""), "\n") {
			b.WriteString("  " + style.Render(line) + "\n")
		}
	}
	for _, note := range s.notes {
		para(note, dimStyle)
	}
	if len(s.notes) > 0 {
		b.WriteString("\n")
	}
	switch {
	case s.failed != nil:
		// A failed sign-in's link and code no longer work.
	case s.device != nil:
		para("Open this URL on any device (u to copy)", plainStyle)
		b.WriteString(signInLink(s.device.VerificationUri, inner) + "\n\n")
		para("Enter this code at the URL, then approve (c to copy)", plainStyle)
		b.WriteString(indentLines(signInCodeStyle.Render(s.device.UserCode), "  ") + "\n")
		if s.device.DeviceName != "" {
			b.WriteString("\n")
			para(`The page should name this device "`+s.device.DeviceName+`". If it doesn't, choose Deny.`, dimStyle)
		}
		b.WriteString("\n")
	case s.browser != nil:
		para("Browser didn't open? Use the URL below (c to copy)", plainStyle)
		b.WriteString("\n" + signInLink(s.browser.URL, inner) + "\n\n")
	}
	if s.failed != nil {
		para("Sign-in failed: "+sanitizePanelText(authFailureText(s.failed)), errorStyle)
	} else {
		label := strings.ReplaceAll(ansi.Wrap(s.fetch.label, max(inner-2, 1), ""), "\n", "\n    ")
		b.WriteString("  " + s.fetch.spinner.View() + " " + label + "\n")
	}
	b.WriteString("\n")
	for line := range strings.SplitSeq(ansi.Wrap(s.hint(), inner, ""), "\n") {
		b.WriteString("  " + line + "\n")
	}
	return strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
}

func (s *signInSurface) host() string {
	switch {
	case s.device != nil:
		return s.device.Host
	case s.browser != nil:
		return s.browser.Host
	}
	return ""
}

func (s *signInSurface) hint() string {
	var hint string
	switch {
	case s.failed != nil:
		hint = "esc to close"
	case s.device != nil:
		hint = "c to copy code · u to copy URL · esc to cancel"
	case s.browser != nil:
		hint = "c to copy URL · esc to cancel"
	default:
		hint = "esc to cancel"
	}
	line := dimStyle.Render(hint)
	switch {
	case s.copied == "":
	case s.copyLanded:
		line += "  " + successStyle.Render("Copied "+s.copied)
	default:
		line += "  " + dimStyle.Render("Copy requested for "+s.copied)
	}
	return line
}

// signInLink underlines the whole URL and links it from every row it wraps onto.
func signInLink(url string, width int) string {
	rows := strings.Split(ansi.Hardwrap(url, width, false), "\n")
	for i, row := range rows {
		rows[i] = linkStyle.Render(row)
	}
	rows = strings.Split(hyperlink(url, strings.Join(rows, "\n")), "\n")
	closeRowLinks(rows)
	return indentLines(strings.Join(rows, "\n"), "  ")
}

// handleSignIn shows what the sign-in reports as it comes, then applies how it ended.
func (m FSModel) handleSignIn(msg signInMsg) (tea.Model, tea.Cmd) {
	s := msg.from
	if !m.host.isOpen(s) {
		return m, nil
	}
	if !msg.done {
		s.apply(msg.signInEvent)
		return m, s.next()
	}
	if errors.Is(msg.err, ErrPasteSignIn) {
		m.host.close(s)
		reason := msg.err.Error()
		m.addNotice(strings.ToUpper(reason[:1])+reason[1:]+". Paste an API key or token instead.", dimStyle)
		m.follow = true
		m.rebuild()
		return m, authPromptCmd(m.ctx, m.agent)
	}
	if msg.err != nil {
		s.fail(msg.err)
		return m, nil
	}
	m.host.close(s)
	return m.applyAuthResult(authResultMsg{result: msg.result, notes: s.notes})
}

func (m FSModel) applyAuthResult(msg authResultMsg) (tea.Model, tea.Cmd) {
	if m.footerFree() && m.host.owner() == nil {
		m.textarea.Focus()
	}
	for _, note := range msg.notes {
		m.addNotice(note, dimStyle)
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
