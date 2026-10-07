package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestCopySelectionFallsBackToOSC52(t *testing.T) {
	origWrite := clipboardWrite
	origSet := setClipboard
	clipboardWrite = func(string) error { return errors.New("clipboard unavailable") }
	var fallback string
	setClipboard = func(text string) tea.Cmd {
		fallback = text
		return func() tea.Msg { return nil }
	}
	defer func() {
		clipboardWrite = origWrite
		setClipboard = origSet
	}()

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	cmd := m.copySelection("hello")
	if cmd == nil {
		t.Fatal("copy returned no command")
	}
	next, fallbackCmd := m.Update(cmd())
	m = next.(FSModel)
	if fallbackCmd == nil {
		t.Fatal("failed local copy did not return an OSC 52 fallback")
	}
	fallbackCmd()
	if fallback != "hello" {
		t.Fatalf("fallback text = %q", fallback)
	}
	if !strings.Contains(m.copyNote, "terminal fallback") || strings.HasPrefix(m.copyNote, "copied") {
		t.Fatalf("copy note = %q", m.copyNote)
	}
}
