package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// feedbackRowFS raises req's permission prompt over main and puts the cursor on its feedback row.
func feedbackRowFS(t *testing.T, req ConfirmRequestMsg) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	child := &agentSession{id: "task-3", name: "audit", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true, taskRunning: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID[child.id] = child
	m.composer.textarea.SetValue("half-typed prompt")
	next, _ := m.Update(req)
	m = next.(FSModel)
	requireConfirm(t, m, req.Command)
	for range 2 {
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if c := confirmShown(m); c == nil || c.typedRow() == nil {
		t.Fatal("the cursor is not on the feedback row")
	}
	return m
}

// userEchoes reports whether any session's transcript shows text as something the user sent.
func userEchoes(m FSModel, text string) bool {
	for _, s := range m.sessions {
		for _, item := range s.items {
			if u, ok := item.(*userItem); ok && strings.Contains(u.text, text) {
				return true
			}
		}
	}
	return false
}

func TestConfirmFeedbackReachesDenyMessage(t *testing.T) {
	result := make(chan ConfirmResult, 1)
	m := feedbackRowFS(t, ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Result: result})
	m = typeFS(t, m, "keep build/, 2 jobs read it")
	if !strings.Contains(footerText(m), "keep build/, 2 jobs read it") {
		t.Fatalf("the typed feedback is not on the prompt; footer:\n%s", footerText(m))
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	select {
	case r := <-result:
		if r.Allowed || r.DenyMessage != "keep build/, 2 jobs read it" {
			t.Fatalf("result = %+v, want a denial carrying the feedback", r)
		}
	default:
		t.Fatal("submitting feedback did not answer the prompt")
	}
	if got := promptField(m, "Command"); got != "" {
		t.Errorf("the prompt is still up for %q", got)
	}
	if userEchoes(m, "keep build/") {
		t.Error("the feedback was echoed as a user message")
	}
	if !strings.Contains(itemTexts(m, m.cur()), "You denied") {
		t.Errorf("no decision line where the prompt was answered:\n%s", itemTexts(m, m.cur()))
	}
}

func TestConfirmFeedbackIgnoresEmptyEnter(t *testing.T) {
	result := make(chan ConfirmResult, 1)
	m := feedbackRowFS(t, ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Result: result})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	select {
	case r := <-result:
		t.Fatalf("an empty feedback row answered the prompt: %+v", r)
	default:
	}
	requireConfirm(t, m, "rm -rf build")
}

// Esc still denies from the row, without the half-typed note.
func TestConfirmEscOnTheFeedbackRowDenies(t *testing.T) {
	result := make(chan ConfirmResult, 1)
	m := feedbackRowFS(t, ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Result: result})
	m = typeFS(t, m, "half a thought")
	fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	select {
	case r := <-result:
		if r.Allowed || r.DenyMessage != "" {
			t.Errorf("result = %+v, want a plain denial", r)
		}
	default:
		t.Fatal("esc on the feedback row did not deny")
	}
}

// A note of several lines is edited in place: ↑ and ↓ move between its lines before they leave the row.
func TestConfirmFeedbackArrowsMoveBetweenItsLines(t *testing.T) {
	result := make(chan ConfirmResult, 1)
	m := feedbackRowFS(t, ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Result: result})
	next, _ := m.Update(tea.PasteMsg{Content: "first\nsecond"})
	m = fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: tea.KeyUp})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyHome})
	m = typeFS(t, m, "1. ")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnd})
	m = typeFS(t, m, "!")
	fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if r := <-result; r.DenyMessage != "1. first\nsecond!" {
		t.Fatalf("result = %+v, want both lines edited", r)
	}
}

// A child's feedback reaches the child, and the decision line names it rather than the viewed window.
func TestChildConfirmFeedbackReachesTheChild(t *testing.T) {
	result := make(chan ConfirmResult, 1)
	m := feedbackRowFS(t, ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Agent: "audit", Session: "task-3", Result: result})
	m = typeFS(t, m, "use make clean")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if r := <-result; r.DenyMessage != "use make clean" {
		t.Fatalf("the child's request got %+v", r)
	}
	if userEchoes(m, "use make clean") {
		t.Error("the child's feedback was echoed as a user message")
	}
	if line := itemTexts(m, m.cur()); !strings.Contains(line, "denied for audit") {
		t.Errorf("the decision line does not name the child:\n%s", line)
	}
}

// The prompt types into its own row, so the composer's draft is still there afterwards.
func TestConfirmFeedbackKeepsTheDraft(t *testing.T) {
	m := feedbackRowFS(t, ConfirmRequestMsg{Command: "rm -rf build", Reason: "shell", Result: make(chan ConfirmResult, 1)})
	m = typeFS(t, m, "no")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := m.composer.textarea.Value(); got != "half-typed prompt" {
		t.Errorf("composer = %q, want the draft kept", got)
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "half-typed prompt") {
		t.Error("the draft is not back on screen")
	}
}
