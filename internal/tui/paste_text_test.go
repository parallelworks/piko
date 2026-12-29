package tui

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/piko/serverapi"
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
		if want := []serverapi.PasteRef{{Placeholder: placeholder, Id: 1, Session: "stub"}}; !reflect.DeepEqual(stub.turnPastes[0], want) {
			t.Fatalf("pastes sent = %v, want %v", stub.turnPastes[0], want)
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
	if len(stub.turnPrompts) != 2 || stub.turnPrompts[1] != stub.turnPrompts[0] || len(stub.turnPastes[1]) != 1 || !reflect.DeepEqual(stub.turnPastes[1], stub.turnPastes[0]) {
		t.Fatalf("the resend lost the paste: %q with %v", stub.turnPrompts[len(stub.turnPrompts)-1][:40], stub.turnPastes)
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

// ↑ sends the paste a prompt was written with, even where its label already names another paste.
func TestRecalledPasteSendsItsOwnPaste(t *testing.T) {
	m, stub := pasteModel(t)
	m = paste(t, m, numberedLines(40))
	earlier := serverapi.PasteRef{Placeholder: "[Pasted text #1 +40 lines]", Id: 1, Session: "earlier"}
	m.composer.inputHistory = []InputEntry{{Text: earlier.Placeholder + " again", Pastes: []serverapi.PasteRef{earlier}}}
	m.composer.historyIdx = 1

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if got := m.composer.textarea.Value(); got != "[Pasted text #2 +40 lines] again" {
		t.Fatalf("recalled input = %q, want it renumbered past the pasted #1", got)
	}
	submit(t, m)
	if want := []serverapi.PasteRef{{Placeholder: "[Pasted text #2 +40 lines]", Id: 1, Session: "earlier"}}; !reflect.DeepEqual(stub.turnPastes[0], want) {
		t.Fatalf("pastes sent = %v, want %v", stub.turnPastes[0], want)
	}
}

// A rewound prompt comes back as it was typed and sends its own paste, whatever this window's labels name; an older daemon's answer is text alone.
func TestRewoundPasteIsSentByReference(t *testing.T) {
	label := "[Pasted text #1 +40 lines]"
	result := RewindResult{Mode: RewindConversation, Prompt: "/review the pasted text", Typed: "/review " + label, Pastes: []PasteView{{Placeholder: label, Id: 1, Lines: 40, Bytes: 400}}}
	older := result
	older.Typed, older.Pastes = "", nil
	for _, tc := range []struct {
		name   string
		held   serverapi.PasteRef
		result RewindResult
		shown  string
		sends  []serverapi.PasteRef
	}{
		{"nothing held", serverapi.PasteRef{}, result, "/review " + label, []serverapi.PasteRef{{Placeholder: label, Id: 1, Session: "stub"}}},
		{"held here", serverapi.PasteRef{Placeholder: label, Id: 1, Session: "stub"}, result, "/review " + label, []serverapi.PasteRef{{Placeholder: label, Id: 1, Session: "stub"}}},
		{"label names another paste", serverapi.PasteRef{Placeholder: label, Id: 1, Session: "earlier"}, result, "/review [Pasted text #2 +40 lines]", []serverapi.PasteRef{{Placeholder: "[Pasted text #2 +40 lines]", Id: 1, Session: "stub"}}},
		{"older daemon", serverapi.PasteRef{}, older, "/review the pasted text", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, stub := pasteModel(t)
			stub.sessionID, stub.rewindResult = "stub", tc.result
			if tc.held.Id > 0 {
				m.composer.pastes = map[string]serverapi.PasteRef{tc.held.Placeholder: tc.held}
			}
			next, cmd := m.Update(rewindIntentMsg{checkpoint: RewindCheckpoint{ID: "one"}, mode: RewindConversation})
			m = landRewind(t, next.(FSModel), cmd)
			if got := m.composer.value(); got != tc.shown {
				t.Fatalf("composer = %q, want %q", got, tc.shown)
			}
			if got := m.composer.pasteRefs(m.composer.value()); !reflect.DeepEqual(got, tc.sends) {
				t.Fatalf("pastes sent = %v, want %v", got, tc.sends)
			}
			if len(stub.turnPrompts) != 0 {
				t.Fatalf("the rewind sent %q", stub.turnPrompts)
			}
		})
	}
}

// The answer names only the pastes the message recorded. This window's own stand for the other labels, unless they are another session's or the answer says they are gone.
func TestRewoundLabelTheAnswerLeavesOutKeepsThisWindowsPaste(t *testing.T) {
	one, two := "[Pasted text #1 4 chars]", "[Pasted text #2 5 chars]"
	first := serverapi.PasteRef{Placeholder: one, Id: 1, Session: "stub"}
	for _, tc := range []struct {
		name  string
		held  serverapi.PasteRef
		typed string
		shown string
		sends []serverapi.PasteRef
	}{
		{"held for this session", serverapi.PasteRef{Placeholder: two, Id: 2, Session: "stub"}, `/both "` + one + `" "` + two + `"`, `/both "` + one + `" "` + two + `"`, []serverapi.PasteRef{first, {Placeholder: two, Id: 2, Session: "stub"}}},
		{"held for another session", serverapi.PasteRef{Placeholder: two, Id: 2, Session: "earlier"}, "/both " + one + " " + two, "/both " + one + " [Pasted text #3 5 chars]", []serverapi.PasteRef{first}},
		{"gone", serverapi.PasteRef{Placeholder: two, Id: 2, Session: "stub"}, "/both " + one + " " + two + serverapi.PasteGone, "/both " + one + " [Pasted text #3 5 chars]" + serverapi.PasteGone, []serverapi.PasteRef{first}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, stub := pasteModel(t)
			stub.sessionID = "stub"
			stub.rewindResult = RewindResult{Mode: RewindConversation, Prompt: "text", Typed: tc.typed, Pastes: []PasteView{{Placeholder: one, Id: 1, Lines: 1, Bytes: 4}}}
			m.composer.pastes = map[string]serverapi.PasteRef{one: first, two: tc.held}
			next, cmd := m.Update(rewindIntentMsg{checkpoint: RewindCheckpoint{ID: "one"}, mode: RewindConversation})
			m = landRewind(t, next.(FSModel), cmd)
			if got := m.composer.value(); got != tc.shown {
				t.Fatalf("composer = %q, want %q", got, tc.shown)
			}
			if got := m.composer.pasteRefs(m.composer.value()); !reflect.DeepEqual(got, tc.sends) {
				t.Fatalf("pastes sent = %v, want %v", got, tc.sends)
			}
		})
	}
}

// A recalled or shared entry sends only its own pastes, and recalling it again shows it the same way.
func TestBindEntryNeverLetsALabelNameTwoPastes(t *testing.T) {
	own := serverapi.PasteRef{Placeholder: "[Pasted text #1 +40 lines]", Id: 1, Session: "now"}
	short := "[Pasted text #1 +9 lines]"
	cases := []struct {
		name  string
		entry InputEntry
		shown string
		sends []serverapi.PasteRef
	}{
		{"its label is free", InputEntry{Text: short + " fix", Pastes: []serverapi.PasteRef{{Placeholder: short, Id: 3, Session: "earlier"}}},
			short + " fix", []serverapi.PasteRef{{Placeholder: short, Id: 3, Session: "earlier"}}},
		{"its label names another paste", InputEntry{Text: own.Placeholder + " again", Pastes: []serverapi.PasteRef{{Placeholder: own.Placeholder, Id: 1, Session: "earlier"}}},
			"[Pasted text #2 +40 lines] again", []serverapi.PasteRef{{Placeholder: "[Pasted text #2 +40 lines]", Id: 1, Session: "earlier"}}},
		{"it names no paste for a label in use", InputEntry{Text: own.Placeholder + " typed"}, "[Pasted text #2 +40 lines] typed", nil},
		{"its paste is untagged", InputEntry{Text: short + " old", Pastes: []serverapi.PasteRef{{Placeholder: short, Id: 1}}}, short + " old", nil},
	}
	for _, tc := range cases {
		c := composer{pastes: map[string]serverapi.PasteRef{own.Placeholder: own}}
		shown := c.bindEntry(tc.entry)
		if shown != tc.shown || !reflect.DeepEqual(c.pasteRefs(shown), tc.sends) {
			t.Errorf("%s: shown %q sending %v, want %q sending %v", tc.name, shown, c.pasteRefs(shown), tc.shown, tc.sends)
		}
		if again := c.bindEntry(tc.entry); again != shown {
			t.Errorf("%s: recalled again as %q, want %q", tc.name, again, shown)
		}
		if got := c.pasteRefs(own.Placeholder); !reflect.DeepEqual(got, []serverapi.PasteRef{own}) {
			t.Errorf("%s: this window's own paste now sends %v", tc.name, got)
		}
	}
}

// A new paste whose label the input already shows as text takes a new number, so the text stays text.
func TestPasteRenumberedPastALabelShownAsText(t *testing.T) {
	m, stub := pasteModel(t)
	m.composer.setValue("[Pasted text #1 +40 lines] typed ")
	m = paste(t, m, numberedLines(40))
	if got := m.composer.textarea.Value(); got != "[Pasted text #1 +40 lines] typed [Pasted text #2 +40 lines] " {
		t.Fatalf("input = %q, want the new paste as #2", got)
	}
	submit(t, m)
	if want := []serverapi.PasteRef{{Placeholder: "[Pasted text #2 +40 lines]", Id: 1, Session: "stub"}}; !reflect.DeepEqual(stub.turnPastes[0], want) {
		t.Fatalf("pastes sent = %v, want %v", stub.turnPastes[0], want)
	}
}

// A shared draft sends the pastes it was written with, and this window shares only pastes it has bound.
func TestSharedDraftCarriesItsPastes(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	var mirrored []InputEntry
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub, OnDraft: func(e InputEntry) { mirrored = append(mirrored, e) }}), 80, 24)
	ref := serverapi.PasteRef{Placeholder: "[Pasted text #4 +40 lines]", Id: 4, Session: "peer"}

	u, _ := m.Update(PeerDraftMsg{Text: ref.Placeholder + " explain", Pastes: []serverapi.PasteRef{ref}})
	m = submit(t, u.(FSModel))
	if !reflect.DeepEqual(stub.turnPastes[0], []serverapi.PasteRef{ref}) {
		t.Fatalf("pastes sent = %v, want the peer's %v", stub.turnPastes[0], ref)
	}

	mirrored = nil
	fsKey(t, m, tea.KeyPressMsg{Code: 'x', Text: "[Pasted text #9 +2 lines] typed"})
	if len(mirrored) != 1 || mirrored[0].Pastes != nil {
		t.Fatalf("mirrored %v, want the typed placeholder shared as text", mirrored)
	}
}

// A clear keeps only the pastes its queue still sends, so the next session's pastes show as the daemon numbers them.
func TestResetPastesKeepsOnlyPastesStillShown(t *testing.T) {
	kept := serverapi.PasteRef{Placeholder: "[Pasted text #2 +40 lines]", Id: 2, Session: "old"}
	c := composer{pastes: map[string]serverapi.PasteRef{
		"[Pasted text #1 +40 lines]": {Placeholder: "[Pasted text #1 +40 lines]", Id: 1, Session: "old"},
		kept.Placeholder:             kept,
	}}
	c.resetPastes(kept.Placeholder + " queued")
	if !reflect.DeepEqual(c.pastes, map[string]serverapi.PasteRef{kept.Placeholder: kept}) {
		t.Fatalf("bindings after a reset = %v, want only the queued paste", c.pastes)
	}
}

// A resumed prompt keeps its pastes' session, and one already loaded takes them instead of showing twice.
func TestSeedFromConversationTagsPastesWithTheirSession(t *testing.T) {
	placeholder := "[Pasted text #2 +9 lines]"
	items := []HistoryItem{{Kind: "user", Text: placeholder + " fix", Pastes: []PasteView{{Placeholder: placeholder, Id: 2, Lines: 9}}}}
	want := []InputEntry{{Text: placeholder + " fix", Pastes: []serverapi.PasteRef{{Placeholder: placeholder, Id: 2, Session: "resumed"}}}}
	for _, loaded := range [][]InputEntry{nil, {{Text: placeholder + " fix"}}} {
		if got := seedFromConversation(loaded, items, "resumed"); !reflect.DeepEqual(got, want) {
			t.Errorf("seeded %v onto %v, want %v", got, loaded, want)
		}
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

func TestShiftEnterAddsALinePastTheInputHeight(t *testing.T) {
	m, _ := pasteModel(t)
	content := strings.TrimSuffix(strings.Repeat("line\n", maxInputHeight), "\n")
	m = paste(t, m, content)
	u, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	m = u.(FSModel)
	m = paste(t, m, "after\nmore")
	if got, want := m.composer.textarea.Value(), content+"\nafter\nmore"; got != want {
		t.Fatalf("textarea = %q, want %q", got, want)
	}
}
