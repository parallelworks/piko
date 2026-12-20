package tui

import (
	"errors"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/piko/serverapi"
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
		m = submitFS(t, m, "then run the tests")

		if len(stub.steered) != 0 {
			t.Errorf("steered past %q: %v", text, stub.steered)
		}
		if want := []string{text, "then run the tests"}; !slices.Equal(m.cur().queued, want) {
			t.Errorf("%q queued = %v, want %v", text, m.cur().queued, want)
		}
		m.takeBackPending(m.cur())
		submitFS(t, m, "check the docs")
		if !slices.Equal(stub.steered, []string{"check the docs"}) {
			t.Errorf("steered after taking back the queue = %v", stub.steered)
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

// pasteImageFS attaches one clipboard image to the composer, as pasting a screenshot does.
func pasteImageFS(t *testing.T, m FSModel) FSModel {
	t.Helper()
	img := previewFixture(t)
	next, _ := m.Update(clipboardImageMsg{data: img.Data, mime: img.Mime})
	return next.(FSModel)
}

// A screenshot sent while the agent works must reach the turn with the text that names it.
func TestSteerCarriesTheImagesItNames(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", steerDelivered: true}
	m := pasteImageFS(t, tailFS(t, stub))
	m = submitFS(t, m, "look at this [Image #1]")

	if len(stub.steeredImages) != 1 || len(stub.steeredImages[0]) != 1 || stub.steeredImages[0][0].Placeholder != "[Image #1]" {
		t.Fatalf("steered images = %#v, want the pasted image", stub.steeredImages)
	}
	if len(m.composer.images) != 0 {
		t.Errorf("a delivered image stayed attached to the composer: %v", m.composer.images)
	}
	img := previewFixture(t)
	u, _ := m.Update(agentUserNoteMsg{Content: "look at this [Image #1]", Session: rootSessionID, Images: []serverapi.ImageContent{img}})
	m = u.(FSModel)
	if _, ok := m.cur().items[len(m.cur().items)-1].(*imageItem); !ok {
		t.Errorf("the read steered message did not show its image: %#v", m.cur().items[len(m.cur().items)-1])
	}
}

// When no turn takes it, the message queues with its image still attached for the turn it becomes.
func TestSteerKeepsTheImagesOfAMessageItQueues(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := submitFS(t, pasteImageFS(t, tailFS(t, stub)), "look at this [Image #1]")

	if want := []string{"look at this [Image #1]"}; !slices.Equal(m.cur().queued, want) {
		t.Fatalf("queued = %v, want %v", m.cur().queued, want)
	}
	if _, ok := m.composer.images["[Image #1]"]; !ok {
		t.Error("the queued message lost its image")
	}
}

// A steered message the model already read when the turn stops shows as sent, image included.
func TestAStopShowsAReadSteeredImage(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", steerDelivered: true, notesTaken: []string{"look at this [Image #1]"}}
	m := submitFS(t, pasteImageFS(t, workingFS(t, stub)), "look at this [Image #1]")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})

	items := m.cur().items
	i := slices.IndexFunc(items, func(it transcriptItem) bool {
		u, ok := it.(*userItem)
		return ok && u.text == "look at this [Image #1]"
	})
	if i < 0 || i+1 >= len(items) {
		t.Fatalf("the read steered message is not shown as sent: %#v", items)
	}
	if _, ok := items[i+1].(*imageItem); !ok {
		t.Errorf("the read steered message did not show its image: %#v", items[i+1])
	}
}

// Stopping hands a steered message the model never read back to the composer, image included.
func TestAStopHandsBackASteeredImage(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", steerDelivered: true}
	m := submitFS(t, pasteImageFS(t, workingFS(t, stub)), "look at this [Image #1]")
	if len(m.composer.images) != 0 {
		t.Fatalf("a delivered image stayed attached to the composer: %v", m.composer.images)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})

	if _, ok := m.composer.images["[Image #1]"]; !ok {
		t.Error("the steered message came back without its image")
	}
}
