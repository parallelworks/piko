package tui

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// askFS asks a question of main's running turn over a composer holding a draft.
func askFS(t *testing.T, options []AskOption) (FSModel, *stubAgent, chan AskAnswer) {
	t.Helper()
	stub := &stubAgent{mode: "accept-edits", mouseClicks: true}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 30)
	m = beginTurn(t, m, "pick an auth method")
	m.composer.textarea.SetValue("half-typed prompt")
	resp := make(chan AskAnswer, 1)
	next, _ := m.Update(AskUserRequestMsg{Questions: oneQuestion("Which auth method?", options...), Response: resp})
	return next.(FSModel), stub, resp
}

var authOptions = []AskOption{{Label: "OAuth"}, {Label: "JWT"}}

func requireAnswer(t *testing.T, resp chan AskAnswer, want AskAnswer) {
	t.Helper()
	select {
	case got := <-resp:
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("answer = %+v, want %+v", got, want)
		}
	default:
		t.Fatal("the question was not answered")
	}
}

func requireUnanswered(t *testing.T, resp chan AskAnswer) {
	t.Helper()
	select {
	case got := <-resp:
		t.Fatalf("the question was answered: %+v", got)
	default:
	}
}

// Digits pick an option on the list, and are text once the cursor is on a typed row.
func TestAskOwnAnswerIsTypedInPlace(t *testing.T) {
	m, _, resp := askFS(t, authOptions)
	m = fsKey(t, m, tea.KeyPressMsg{Code: '3', Text: "3"})
	m = typeFS(t, m, "PASETO v4")
	if !strings.Contains(footerText(m), "PASETO v4") {
		t.Fatalf("the typed answer is not on the question; footer:\n%s", footerText(m))
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireAnswer(t, resp, askTyped("Which auth method?", "PASETO v4"))
	if a := findAskAnswer(m.cur().items); a == nil || a.lines[0].answer != "PASETO v4" {
		t.Errorf("answer block = %+v", a)
	}
}

// The question types into its own rows, so the draft is neither drawn under it nor lost.
func TestAskKeepsTheDraft(t *testing.T) {
	m, _, resp := askFS(t, nil)
	if strings.Contains(footerText(m), "half-typed prompt") {
		t.Error("the composer's draft is drawn under the question")
	}
	m = answerFS(t, m, "OAuth")
	requireAnswer(t, resp, askTyped("Which auth method?", "OAuth"))
	if got := m.composer.textarea.Value(); got != "half-typed prompt" {
		t.Errorf("composer = %q, want the draft kept", got)
	}
}

// Esc on a typed row is the question's esc, so it interrupts rather than leaving the row.
func TestAskEscOnATypedRowInterrupts(t *testing.T) {
	m, stub, resp := askFS(t, authOptions)
	m = fsKey(t, m, tea.KeyPressMsg{Code: '3', Text: "3"})
	m = typeFS(t, m, "half an answer")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	requireUnanswered(t, resp)
	if strings.Contains(footerText(m), "Which auth method?") {
		t.Error("esc on the typed row left the question up")
	}
	if stub.turnCtxs[0].Err() == nil {
		t.Error("esc on the typed row did not interrupt the turn")
	}
}

func TestAskChatOptionReplaysAsChat(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m.seedHistory([]HistoryItem{
		{Kind: "tool_call", ToolName: "AskUserQuestion", ToolArgs: `{"question":"Which auth method?"}`},
		{Kind: "tool_result", Text: serverapi.AskChatResultPrefix + " these questions before answering. Ask them first what they want to go over."},
	})
	if a := findAskAnswer(m.cur().items); a == nil || a.lines[0].answer != "Chat about this" {
		t.Errorf("answer block = %+v", a)
	}
}

// A multi-line answer grows its row, and the option below it must still take the clicks aimed at it.
func TestAskClickFindsTheChatOptionBelowAGrownAnswer(t *testing.T) {
	m, _, resp := askFS(t, authOptions)
	m = fsKey(t, m, tea.KeyPressMsg{Code: '3', Text: "3"})
	next, _ := m.Update(tea.PasteMsg{Content: "first\nsecond\nthird"})
	m = next.(FSModel)
	y := screenLineWith(t, m, "Chat about this")
	next, _ = m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	next.(FSModel).Update(tea.MouseReleaseMsg{Y: y, Button: tea.MouseLeft})
	requireAnswer(t, resp, askChat("Which auth method?"))
}

func screenLineWith(t *testing.T, m FSModel, text string) int {
	t.Helper()
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	y := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, text) })
	if y < 0 {
		t.Fatalf("%q is not on screen:\n%s", text, strings.Join(lines, "\n"))
	}
	return y
}

// Keys on a typed row are text, so a pointer drifting over the options must not take them to the list.
func TestAskHoverLeavesTheTypedRowFocused(t *testing.T) {
	m, _, resp := askFS(t, authOptions)
	m = fsKey(t, m, tea.KeyPressMsg{Code: '3', Text: "3"})
	next, _ := m.Update(tea.MouseMotionMsg{Y: screenLineWith(t, m, "OAuth")})
	m = typeFS(t, next.(FSModel), "2fa")
	fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireAnswer(t, resp, askTyped("Which auth method?", "2fa"))
}

// A pointer resting on the typed row must not take the keys there, or a digit meant for the list becomes text.
func TestAskHoverNeverFocusesTheTypedRow(t *testing.T) {
	m, _, resp := askFS(t, authOptions)
	next, _ := m.Update(tea.MouseMotionMsg{Y: screenLineWith(t, m, "Write my own answer")})
	m = fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: '2', Text: "2"})
	fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	requireAnswer(t, resp, askPicked("Which auth method?", "JWT"))
}

func TestAskClickOnATypedRowKeepsItsText(t *testing.T) {
	m, _, resp := askFS(t, authOptions)
	m = fsKey(t, m, tea.KeyPressMsg{Code: '3', Text: "3"})
	m = typeFS(t, m, "PASETO")
	y := screenLineWith(t, m, "PASETO")
	next, _ := m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	next, _ = next.(FSModel).Update(tea.MouseReleaseMsg{Y: y, Button: tea.MouseLeft})
	m = next.(FSModel)
	requireUnanswered(t, resp)
	if a := askShown(m); a.questions[0].typedRow() != &a.questions[0].answer || a.questions[0].answer.value() != "PASETO" {
		t.Errorf("the click left row %d holding %q", a.questions[0].picker.cursor, a.questions[0].answer.value())
	}
}

// A hover or click aimed at what the question just covered waits out the key grace.
func TestAskPointerWaitsOutTheGrace(t *testing.T) {
	advance := holdGrace(t)
	m, _, resp := askFS(t, authOptions)
	y := screenLineWith(t, m, "JWT")

	next, _ := m.Update(tea.MouseMotionMsg{Y: y})
	next, _ = next.(FSModel).Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	m = next.(FSModel)
	requireUnanswered(t, resp)
	if a := askShown(m); a == nil || a.questions[0].picker.cursor != 0 {
		t.Fatal("the pointer moved the row Enter takes inside the grace window")
	}

	advance(time.Second)
	next, _ = m.Update(tea.MouseReleaseMsg{Y: y, Button: tea.MouseLeft})
	m = next.(FSModel)
	requireUnanswered(t, resp)
	next, _ = m.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
	next.(FSModel).Update(tea.MouseReleaseMsg{Y: y, Button: tea.MouseLeft})
	requireAnswer(t, resp, askPicked("Which auth method?", "JWT"))
}
