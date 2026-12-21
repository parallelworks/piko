package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// /rc opens the session and says where the web app shows it, without leaving
// the composer; /rc off closes it again.
func TestFSRemoteCommand(t *testing.T) {
	const url = "https://example.parallel.works/code?session=abc"
	stub := &stubAgent{mode: "accept-edits", remoteURL: url}
	m := NewFullscreenModel(Config{Agent: stub, Commands: aliasedCommands})
	m = sizedFS(t, m, 100, 40)

	mm, _ := m.submitMessage("/rc")
	m = mm.(FSModel)
	requirePhase(t, m, phaseIdle)
	if !stub.remoteControl {
		t.Fatal("/rc should connect the session")
	}
	if got := m.transcript.linkAt(cell{row: rowOf(t, m, url), col: stepIndent}); got != url {
		t.Errorf("the web app link is not clickable, got %q", got)
	}

	mm, _ = m.submitMessage("/remote-control off")
	m = mm.(FSModel)
	requirePhase(t, m, phaseIdle)
	if stub.remoteControl {
		t.Fatal("/remote-control off should disconnect")
	}
	m.relayout()
	if v := m.View().Content; !strings.Contains(v, "Already accepted work can continue") {
		t.Errorf("view missing the off notice:\n%s", v)
	}

	stub.mode = "bypass-permissions"
	mm, _ = m.submitMessage("/rc")
	m = mm.(FSModel)
	m.relayout()
	if v := m.View().Content; !strings.Contains(v, "cannot send messages or approve actions") {
		t.Errorf("view missing the permission ceiling notice:\n%s", v)
	}
}

type webAgent struct {
	*stubAgent
	changes int
	refuse  bool
}

func (a *webAgent) SetRemoteControl(enabled bool) {
	a.changes++
	if !a.refuse {
		a.stubAgent.SetRemoteControl(enabled)
	}
}

func webModel(t *testing.T) (FSModel, *webAgent) {
	t.Helper()
	a := &webAgent{stubAgent: &stubAgent{mode: "accept-edits", sessionID: "abc"}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: a, Commands: []SlashCommandInfo{{Name: "web"}}})
	return sizedFS(t, m, 110, 32), a
}

const webURL = "https://example.parallel.works/code?session=abc"

func TestFSWebNeedsConsent(t *testing.T) {
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: tea.KeyEscape}} {
		m, a := webModel(t)
		for _, r := range "/we" {
			m = fsKey(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
		}
		if v := m.View().Content; !strings.Contains(v, "/web") {
			t.Fatalf("/we did not suggest /web:\n%s", v)
		}
		m.composer.textarea.SetValue("/web")
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
		if v := m.View().Content; a.changes != 0 || !strings.Contains(v, "Turn on remote control for this session?") || !strings.Contains(v, "approve actions") {
			t.Fatalf("/web should explain and ask before enabling remote control:\n%s", v)
		}
		m = fsKey(t, m, key)
		if a.changes != 0 || m.host.owner() != nil {
			t.Fatalf("%s should dismiss without enabling remote control", key)
		}
	}
}

func TestFSWebLinkDuringTurn(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		m, a := webModel(t)
		m.cur().beginTurn(func() {})
		m.appendStreamTo(m.cur(), "working")
		a.remoteControl = enabled
		if enabled {
			a.remoteURL = webURL
		}
		m.composer.textarea.SetValue("/web")
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
		if !enabled {
			a.remoteURL = webURL
			m = fsKey(t, m, tea.KeyPressMsg{Code: '2', Text: "2"})
		}
		if !a.remoteControl || enabled && a.changes != 0 || !enabled && a.changes != 1 {
			t.Fatalf("initially enabled=%v, got %d changes, enabled=%v", enabled, a.changes, a.remoteControl)
		}
		if m.host.owner() != nil || len(m.cur().queued) != 0 || m.cur().streaming != nil {
			t.Fatal("/web should show the link immediately during a turn")
		}
		if got := m.transcript.linkAt(cell{row: rowOf(t, m, webURL), col: stepIndent}); got != webURL {
			t.Fatalf("web link target = %q, want %q", got, webURL)
		}
	}
}

func TestFSWebRespectsCeiling(t *testing.T) {
	m, a := webModel(t)
	a.mode = "bypass-permissions"
	a.remoteManaged = true
	m.composer.textarea.SetValue("/web")
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: '2', Text: "2"}} {
		m = fsKey(t, m, key)
		v := strings.Join(strings.Fields(ansi.Strip(m.View().Content)), " ")
		if !strings.Contains(v, "cannot send messages or approve actions") {
			t.Fatalf("missing view-only warning:\n%s", v)
		}
		a.remoteURL = webURL
	}
	if !a.remoteControl || a.mode != "bypass-permissions" || !strings.Contains(m.View().Content, "/rc off") {
		t.Fatal("expected the original permission mode and disconnect instructions")
	}
}

func TestFSWebConsentDoesNotCarryOverToFullControl(t *testing.T) {
	m, a := webModel(t)
	a.mode = "bypass-permissions"
	m.composer.textarea.SetValue("/web")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	a.mode = "accept-edits"
	m = fsKey(t, m, tea.KeyPressMsg{Code: '2', Text: "2"})
	if a.changes != 0 || !strings.Contains(m.View().Content, "Run /web again") {
		t.Fatal("confirmed viewing only, not sending messages and approving actions")
	}
}

func TestFSWebUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name, session, command, want string
		confirm, refuse              bool
	}{
		{"deferred", "", "/web", "/model", false, false},
		{"arguments", "abc", "/web on", "usage: /web", false, false},
		{"session changed", "xyz", "/web", "The session changed", true, false},
		{"refused", "abc", "/web", "Remote control is still off", true, true},
		{"missing URL", "abc", "/web", "no web link is available", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, a := webModel(t)
			a.refuse = tc.refuse
			if !tc.confirm {
				a.sessionID = tc.session
			}
			m.composer.textarea.SetValue(tc.command)
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
			if tc.confirm {
				a.sessionID = tc.session
				m = fsKey(t, m, tea.KeyPressMsg{Code: '2', Text: "2"})
			}
			if v := m.View().Content; !strings.Contains(v, tc.want) || m.host.owner() != nil {
				t.Fatalf("expected %q:\n%s", tc.want, v)
			}
			if (!tc.confirm || tc.session != "abc") && a.changes != 0 {
				t.Fatal("enabled remote control without consent for this session")
			}
		})
	}
}

// Opening a session to the web app is most useful mid-turn, when the user is
// about to step away, so /rc must not queue behind the turn in flight.
func TestFSRemoteCommandRunsDuringATurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", remoteURL: "https://example.parallel.works/code?session=abc"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub, Commands: aliasedCommands}), 100, 40)
	m.sessions[0].events = make(chan any, 1)
	m.cur().events = m.sessions[0].events
	m.cur().beginTurn(func() {})
	m.appendStreamTo(m.sessions[0], "working on it")

	m.composer.textarea.SetValue("/rc")
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)

	if !stub.remoteControl {
		t.Fatal("/rc waited for the turn instead of connecting the session")
	}
	if len(m.cur().queued) != 0 {
		t.Errorf("/rc was also queued: %v", m.cur().queued)
	}
	if m.sessions[0].streaming != nil {
		t.Error("the streaming block is still open behind the notice")
	}
	items := m.cur().items
	if _, ok := items[len(items)-1].(*noticeItem); !ok {
		t.Fatalf("the notice is not last: %#v", items[len(items)-1])
	}
}
