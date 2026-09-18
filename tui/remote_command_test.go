package tui

import (
	"strings"
	"testing"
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
