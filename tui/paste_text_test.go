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
	if len(m.composer.pastes) != 0 || len(stub.savedTexts) != 0 {
		t.Fatalf("a short paste was collapsed: pastes=%v saved=%d", m.composer.pastes, len(stub.savedTexts))
	}
}

func TestTallPasteCollapsesAndSendsInFull(t *testing.T) {
	m, stub := pasteModel(t)
	content := numberedLines(200)
	m = paste(t, m, content)
	if got := m.composer.textarea.Value(); got != "[Pasted text #1 +200 lines] " {
		t.Fatalf("textarea = %q, want the placeholder", got)
	}
	m.composer.textarea.InsertString("summarize this")
	m = submit(t, m)

	if len(stub.turnPrompts) != 1 {
		t.Fatalf("prompts = %d, want 1", len(stub.turnPrompts))
	}
	if want := content + " summarize this"; stub.turnPrompts[0] != want {
		t.Fatalf("the model did not get the paste inline:\n%q", stub.turnPrompts[0][:min(200, len(stub.turnPrompts[0]))])
	}
	if len(stub.savedTexts) != 0 {
		t.Fatal("an inline-sized paste was saved to a file")
	}
}

// Past the textarea's 10,000-line cap nothing may be dropped: the whole paste
// goes to a file the model reads, and the message only carries its path.
func TestHugePasteIsSavedToAFile(t *testing.T) {
	m, stub := pasteModel(t)
	content := numberedLines(12000)
	m = paste(t, m, content)
	if got := m.composer.textarea.Value(); got != "[Pasted text #1 +12000 lines] " {
		t.Fatalf("textarea = %q", got)
	}
	if len(stub.savedTexts) != 1 || stub.savedTexts[0] != content {
		t.Fatalf("the full paste was not saved: %d saves", len(stub.savedTexts))
	}
	m = submit(t, m)

	prompt := stub.turnPrompts[0]
	if !strings.Contains(prompt, "/tmp/stub/paste-1.txt") || !strings.Contains(prompt, "12000 lines") {
		t.Fatalf("prompt does not point at the saved file: %q", prompt)
	}
	if len(prompt) > pasteInlineMaxBytes {
		t.Fatalf("prompt carries %d bytes, want only the pointer", len(prompt))
	}
}

func TestSendWaitsForPasteUpload(t *testing.T) {
	m, stub := pasteModel(t)
	u, upload := m.Update(tea.PasteMsg{Content: numberedLines(12000)})
	m = submit(t, u.(FSModel))
	if len(stub.turnPrompts) != 0 {
		t.Fatal("the message was sent before its paste finished uploading")
	}
	if got := m.composer.textarea.Value(); got != "[Pasted text #1 +12000 lines] " {
		t.Fatalf("textarea = %q, want the message kept", got)
	}
	if !strings.Contains(m.View().Content, "waiting for [Pasted text #1 +12000 lines] to upload") {
		t.Fatal("no notice that the send is waiting on the upload")
	}

	for _, msg := range collectCmdMsgs(upload) {
		u, _ = m.Update(msg)
		m = u.(FSModel)
	}
	if !strings.Contains(m.View().Content, "uploaded; press Enter to send") {
		t.Fatal("no notice that the paste finished uploading")
	}
	m = submit(t, m)
	if len(stub.turnPrompts) != 1 || !strings.Contains(stub.turnPrompts[0], "/tmp/stub/paste-1.txt") {
		t.Fatalf("prompts after the upload = %q", stub.turnPrompts)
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
	if len(m.composer.pastes) != 0 {
		t.Fatalf("pastes = %v, want the failed paste dropped", m.composer.pastes)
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

func TestRecalledMessageStillSendsItsPaste(t *testing.T) {
	m, stub := pasteModel(t)
	m = paste(t, m, numberedLines(40))
	m = finishTurn(t, submit(t, m))
	m = paste(t, m, "a short follow-up")
	m = finishTurn(t, submit(t, m))

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	submit(t, m)
	if len(stub.turnPrompts) != 3 || stub.turnPrompts[2] != stub.turnPrompts[0] {
		t.Fatalf("recalled message lost its paste: %d prompts", len(stub.turnPrompts))
	}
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
