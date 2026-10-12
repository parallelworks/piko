package tui

import (
	"errors"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// submitFS puts text in the composer and sends it, skipping the per-rune
// palette handling a slash command would otherwise trigger.
func submitFS(t *testing.T, m FSModel, text string) FSModel {
	t.Helper()
	m.composer.textarea.SetValue(text)
	return fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
}

// Typing while the agent works is how a user corrects it, so the message has to
// reach the turn in flight instead of waiting for the next one.
func TestSteerDeliversPlainMessageIntoTheRunningTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", steerDelivered: true}
	m := submitFS(t, tailFS(t, stub), "stop, wrong file")

	if want := []string{"stop, wrong file"}; !slices.Equal(stub.steered, want) {
		t.Fatalf("steered = %v, want %v", stub.steered, want)
	}
	if len(m.cur().queued) != 0 {
		t.Errorf("delivered message also queued: %v", m.cur().queued)
	}
	if want := []string{"stop, wrong file"}; !slices.Equal(m.cur().pendingTexts(), want) {
		t.Errorf("pending = %v, want the steered message waiting for the model", m.cur().pendingTexts())
	}
	u, _ := m.Update(agentUserNoteMsg{Content: "stop, wrong file", Session: rootSessionID})
	m = u.(FSModel)
	items := m.cur().items
	sent, ok := items[len(items)-1].(*userItem)
	if !ok || sent.text != "stop, wrong file" || m.cur().pendingCount() != 0 {
		t.Errorf("steered message was not echoed as a sent message once read: %#v", items[len(items)-1])
	}
}

// The turn can end between the keypress and the delivery; the message is a
// normal queued prompt then, never dropped.
func TestSteerFallsBackToTheQueueWhenNothingTookIt(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := submitFS(t, tailFS(t, stub), "also check the defaults")

	if want := []string{"also check the defaults"}; !slices.Equal(m.cur().queued, want) {
		t.Fatalf("queued = %v, want %v", m.cur().queued, want)
	}
}

// A state-changing command applies to the next turn, not the one in flight, so
// it must keep queuing rather than steer.
func TestSteerLeavesCommandsQueued(t *testing.T) {
	for _, text := range []string{"/compact", "!ls -la"} {
		stub := &stubAgent{mode: "accept-edits", steerDelivered: true}
		m := submitFS(t, tailFS(t, stub), text)

		if len(stub.steered) != 0 {
			t.Errorf("%q steered the running turn: %v", text, stub.steered)
		}
		if want := []string{text}; !slices.Equal(m.cur().queued, want) {
			t.Errorf("%q queued = %v, want %v", text, m.cur().queued, want)
		}
	}
}

// A daemon that has no direction route, or any other failed delivery, must not
// be the one path where typing during a turn loses the text.
func TestSteerQueuesTheTextWhenDeliveryFails(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", steerErr: errors.New("404 page not found")}
	m := submitFS(t, tailFS(t, stub), "check the other file too")

	if want := []string{"check the other file too"}; !slices.Equal(m.cur().queued, want) {
		t.Fatalf("queued = %v, want %v", m.cur().queued, want)
	}
}
