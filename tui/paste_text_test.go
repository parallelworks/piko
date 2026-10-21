package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func numberedLines(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %05d of %05d\n", i, n)
	}
	return b.String()
}

func pasteModel(t *testing.T) (FSModel, *stubAgent) {
	t.Helper()
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	return m, stub
}

// paste delivers a paste and, for one that collapses, its upload's result.
func paste(t *testing.T, m FSModel, content string) FSModel {
	t.Helper()
	u, upload := m.Update(tea.PasteMsg{Content: content})
	m = u.(FSModel)
	if !shouldCollapsePaste(content) {
		return m
	}
	for _, msg := range collectCmdMsgs(upload) {
		u, _ = m.Update(msg)
		m = u.(FSModel)
	}
	return m
}

func submit(t *testing.T, m FSModel) FSModel {
	t.Helper()
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	collectCmdMsgs(cmd)
	return u.(FSModel)
}

func TestShortPasteStaysInTheInput(t *testing.T) {
	m, stub := pasteModel(t)
	m = paste(t, m, "just a few words")
	if got := m.composer.textarea.Value(); got != "just a few words" {
		t.Fatalf("textarea = %q", got)
	}
	if len(m.composer.uploads) != 0 || len(stub.savedTexts) != 0 {
		t.Fatalf("a short paste was collapsed: uploads=%v saved=%d", m.composer.uploads, len(stub.savedTexts))
	}
}

// The daemon saves every collapsed paste and expands it when the turn runs,
// so the message carries only the placeholder it numbered.
func TestCollapsedPasteIsSavedAndSentAsItsPlaceholder(t *testing.T) {
	for _, lines := range []int{200, 12000} {
		m, stub := pasteModel(t)
		content := numberedLines(lines)
		m = paste(t, m, content)
		placeholder := fmt.Sprintf("[Pasted text #1 +%d lines]", lines)
		if got := m.composer.textarea.Value(); got != placeholder+" " {
			t.Fatalf("textarea = %q, want the placeholder", got)
		}
		if len(stub.savedTexts) != 1 || stub.savedTexts[0] != content {
			t.Fatalf("the full %d-line paste was not saved: %d saves", lines, len(stub.savedTexts))
		}
		m.composer.textarea.InsertString("summarize this")
		submit(t, m)
		if len(stub.turnPrompts) != 1 || stub.turnPrompts[0] != placeholder+" summarize this" {
			t.Fatalf("prompts = %q, want the placeholder only", stub.turnPrompts)
		}
	}
}

func TestSendWaitsForPasteUpload(t *testing.T) {
	m, stub := pasteModel(t)
	u, upload := m.Update(tea.PasteMsg{Content: numberedLines(12000)})
	m = u.(FSModel)
	m.composer.textarea.InsertString("summarize")
	m = submit(t, m)
	if len(stub.turnPrompts) != 0 {
		t.Fatal("the message was sent before its paste finished uploading")
	}
	if got := m.composer.textarea.Value(); got != "[Uploading paste 1 +12000 lines] summarize" {
		t.Fatalf("textarea = %q, want the message kept with the paste's stand-in", got)
	}
	if !strings.Contains(m.View().Content, "waiting for [Uploading paste 1 +12000 lines] to finish") {
		t.Fatal("no notice that the send is waiting on the upload")
	}

	for _, msg := range collectCmdMsgs(upload) {
		u, _ = m.Update(msg)
		m = u.(FSModel)
	}
	if !strings.Contains(m.View().Content, "[Pasted text #1 +12000 lines] uploaded; press Enter to send") {
		t.Fatal("no notice that the paste finished uploading")
	}
	// The swap leaves the cursor after the text typed while the paste uploaded.
	m.composer.textarea.InsertString(" this")
	m = submit(t, m)
	if want := "[Pasted text #1 +12000 lines] summarize this"; len(stub.turnPrompts) != 1 || stub.turnPrompts[0] != want {
		t.Fatalf("prompts after the upload = %q, want %q", stub.turnPrompts, want)
	}
}

func TestFailedPasteUploadLeavesTheInput(t *testing.T) {
	m, stub := pasteModel(t)
	stub.saveTextErr = errors.New("connection reset")
	m.composer.textarea.InsertString("look at ")
	m = paste(t, m, numberedLines(12000))
	if got := m.composer.textarea.Value(); got != "look at " {
		t.Fatalf("textarea = %q, want the placeholder removed", got)
	}
	if len(m.composer.uploads) != 0 {
		t.Fatalf("uploads = %v, want the failed paste dropped", m.composer.uploads)
	}
	if !strings.Contains(m.View().Content, "Could not paste: connection reset") {
		t.Fatal("no notice for the failed upload")
	}
}

func TestCarriageReturnPasteCountsLines(t *testing.T) {
	m, stub := pasteModel(t)
	content := numberedLines(12000)
	m = paste(t, m, strings.ReplaceAll(content, "\n", "\r"))
	if got := m.composer.textarea.Value(); got != "[Pasted text #1 +12000 lines] " {
		t.Fatalf("textarea = %q", got)
	}
	if len(stub.savedTexts) != 1 || stub.savedTexts[0] != content {
		t.Fatal("the saved paste kept CR line endings")
	}

	m, _ = pasteModel(t)
	m = paste(t, m, strings.Repeat("short\r", 12))
	if got := m.composer.textarea.Value(); got != "[Pasted text #1 +12 lines] " {
		t.Fatalf("a short CR paste taller than the input stayed inline: %q", got)
	}
}

func finishTurn(t *testing.T, m FSModel) FSModel {
	t.Helper()
	m.cur().events = make(chan any)
	u, _ := m.Update(agentTurnDoneMsg{Session: rootSessionID})
	return u.(FSModel)
}

func TestOversizedPasteIsRefused(t *testing.T) {
	m, stub := pasteModel(t)
	m = paste(t, m, strings.Repeat("x", MaxPasteTextBytes+1))
	if m.composer.textarea.Value() != "" || len(stub.savedTexts) != 0 {
		t.Fatal("an over-limit paste was inserted")
	}
	if !strings.Contains(m.View().Content, "Could not paste") {
		t.Fatal("no notice for the refused paste")
	}
}

func TestSendRejectedBeforeReplyRestoresPaste(t *testing.T) {
	m, stub := pasteModel(t)
	content := numberedLines(50)
	m = paste(t, m, content)
	m = submit(t, m)
	m.cur().events = make(chan any)

	u, _ := m.Update(agentErrorMsg{Err: errors.New("request body is too large"), Session: rootSessionID})
	m = u.(FSModel)
	if got := m.composer.textarea.Value(); got != "[Pasted text #1 +50 lines]" {
		t.Fatalf("textarea after failed send = %q, want the message back", got)
	}
	m = submit(t, m)
	if len(stub.turnPrompts) != 2 || stub.turnPrompts[1] != stub.turnPrompts[0] {
		t.Fatalf("the resend lost the paste: %q", stub.turnPrompts[len(stub.turnPrompts)-1][:40])
	}
}

func TestErrorAfterReplyDoesNotRestore(t *testing.T) {
	m, _ := pasteModel(t)
	m.composer.textarea.SetValue("hello")
	m = submit(t, m)
	m.cur().events = make(chan any)
	m.cur().items = append(m.cur().items, &assistantItem{})

	u, _ := m.Update(agentErrorMsg{Err: errors.New("stream cut"), Session: rootSessionID})
	m = u.(FSModel)
	if got := m.composer.textarea.Value(); got != "" {
		t.Fatalf("textarea = %q, want empty after a turn that already replied", got)
	}
}

// A turn another window started failing before its reply must not refill this
// window's input with this window's own earlier, already-answered message.
func TestPeerTurnErrorDoesNotRestoreOwnMessage(t *testing.T) {
	m, _ := pasteModel(t)
	m.composer.textarea.SetValue("hello")
	m = finishTurn(t, submit(t, m))
	for _, msg := range []tea.Msg{
		ForeignMessageMsg{Session: rootSessionID, Text: "sent from the web"},
		TurnStartedMsg{Session: rootSessionID, Events: make(chan any)},
		agentErrorMsg{Err: errors.New("request body is too large"), Session: rootSessionID},
	} {
		u, _ := m.Update(msg)
		m = u.(FSModel)
	}
	if got := m.composer.textarea.Value(); got != "" {
		t.Fatalf("textarea = %q, want empty after a peer's turn failed", got)
	}
}
