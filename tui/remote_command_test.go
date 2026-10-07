package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// /rc opens the session and says where the web app shows it, without leaving
// the composer; /rc off closes it again.
func TestFSRemoteCommand(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", remoteURL: "https://example.parallel.works/agents?session=abc"}
	m := NewFullscreenModel(Config{Agent: stub})
	m = sizedFS(t, m, 100, 40)

	mm, _ := m.submitMessage("/rc")
	m = mm.(FSModel)
	if m.state != stateReady {
		t.Fatalf("/rc should stay in the composer, got state %v", m.state)
	}
	if !stub.remoteControl {
		t.Fatal("/rc should connect the session")
	}
	m.relayout()
	if v := m.View().Content; !strings.Contains(v, "https://example.parallel.works/agents?session=abc") {
		t.Errorf("view missing the web app link:\n%s", v)
	}

	mm, _ = m.submitMessage("/remote-control off")
	m = mm.(FSModel)
	if m.state != stateReady || stub.remoteControl {
		t.Fatalf("/remote-control off should disconnect: state %v, remote %v", m.state, stub.remoteControl)
	}
	m.relayout()
	if v := m.View().Content; !strings.Contains(v, "Already accepted work can continue") {
		t.Errorf("view missing the off notice:\n%s", v)
	}

	stub.mode = "bypass-permissions"
	mm, _ = m.submitMessage("/rc")
	m = mm.(FSModel)
	m.relayout()
	if v := m.View().Content; !strings.Contains(v, "cannot send turns or approve actions") {
		t.Errorf("view missing the permission ceiling notice:\n%s", v)
	}
}

// Opening a session to the web app is most useful mid-turn, when the user is
// about to step away, so /rc must not queue behind the turn in flight.
func TestFSRemoteCommandRunsDuringATurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", remoteURL: "https://example.parallel.works/agents?session=abc"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 100, 40)
	m.sessions[0].events = make(chan any, 1)
	m.cur().events = m.sessions[0].events
	m.state = stateStreaming
	m.appendStreamTo(m.sessions[0], "working on it")

	m.textarea.SetValue("/rc")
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
