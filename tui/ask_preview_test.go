package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

const previewLayoutQuestion = "Which layout?"

func previewQuestion() AskQuestion {
	return AskQuestion{Header: "Layout", Question: previewLayoutQuestion, Options: []AskOption{
		{Label: "Sidebar", Preview: "| nav | charts |"},
		{Label: "Tabs", Preview: "tabs across the top"},
		{Label: "Single page"},
	}}
}

func askPreview(more ...AskQuestion) (*askPrompt, chan AskAnswer) {
	return testAsk(AskUserRequestMsg{Questions: append([]AskQuestion{previewQuestion()}, more...)})
}

var (
	askN   = tea.KeyPressMsg{Code: 'n', Text: "n"}
	askEsc = tea.KeyPressMsg{Code: tea.KeyEscape}
	askUp  = tea.KeyPressMsg{Code: tea.KeyUp}
)

func previewView(a *askPrompt, width int) string {
	return ansi.Strip(a.view(width, 30))
}

// previewAt finds the line and column a text is drawn at, for the mouse.
func previewAt(t *testing.T, a *askPrompt, width int, text string) (y, x int) {
	t.Helper()
	lines := strings.Split(previewView(a, width), "\n")
	y = slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, text) })
	if y < 0 {
		t.Fatalf("%q is not drawn:\n%s", text, strings.Join(lines, "\n"))
	}
	return y, ansi.StringWidth(lines[y][:strings.Index(lines[y], text)])
}

// The box shows the preview of the option under the cursor, and the last option's from the chat row.
func TestAskPreviewFollowsTheCursor(t *testing.T) {
	a, _ := testAsk(AskUserRequestMsg{Questions: []AskQuestion{{Question: previewLayoutQuestion, Options: []AskOption{
		{Label: "Sidebar", Preview: "| nav | charts |"},
		{Label: "Single page"},
		{Label: "Tabs", Preview: "tabs across the top"},
	}}}})
	for _, want := range []string{"| nav | charts |", askNoPreview, "tabs across the top", "tabs across the top"} {
		if view := previewView(a, 100); !strings.Contains(view, want) {
			t.Fatalf("cursor on row %d shows no %q:\n%s", a.questions[0].picker.cursor, want, view)
		}
		pressAsk(a, askDown)
	}
}

// Enter in the notes answers with the option the cursor moved to, else an earlier pick, else the notes alone.
func TestAskPreviewNotesAnswer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		keys  func(a *askPrompt) surfaceResult
		want  serverapi.AskQuestionAnswer
		shown string
	}{
		{"the notes alone with the cursor where it started", func(a *askPrompt) surfaceResult {
			pressAsk(a, askN)
			a.paste("something in between")
			return pressAsk(a, askEnter)
		}, serverapi.AskQuestionAnswer{Question: previewLayoutQuestion, Notes: "something in between"}, askNotesOnly},
		{"the option moved to, with the notes", func(a *askPrompt) surfaceResult {
			pressAsk(a, askDown, askN)
			a.paste("narrower")
			return pressAsk(a, askEnter)
		}, serverapi.AskQuestionAnswer{Question: previewLayoutQuestion, Picked: []string{"Tabs"}, Notes: "narrower"}, "Tabs"},
		{"esc keeps the notes for a pick", func(a *askPrompt) surfaceResult {
			pressAsk(a, askN)
			a.paste("narrower")
			return pressAsk(a, askEsc, askDown, askEnter)
		}, serverapi.AskQuestionAnswer{Question: previewLayoutQuestion, Picked: []string{"Tabs"}, Notes: "narrower"}, "Tabs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, resp := askPreview()
			res := tc.keys(a)
			requireAnswer(t, resp, AskAnswer{Answers: []serverapi.AskQuestionAnswer{tc.want}})
			if l := res.intent.(askAnsweredMsg).lines[0]; l.answer != tc.shown || l.notes != tc.want.Notes {
				t.Errorf("the transcript shows %q with notes %q, want %q with %q", l.answer, l.notes, tc.shown, tc.want.Notes)
			}
		})
	}
}

// The review shows a question's notes under its answer, which reads as notes only when they are all it has.
func TestAskReviewShowsTheNotes(t *testing.T) {
	a, _ := askPreview(AskQuestion{Question: "Anything else?"})
	pressAsk(a, askN)
	a.paste("narrower")
	pressAsk(a, askEnter, askTab)
	lines := strings.Split(previewView(a, 80), "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "→ "+askNotesOnly) })
	if i < 0 || i+1 == len(lines) || strings.TrimSpace(lines[i+1]) != "Notes: narrower" {
		t.Errorf("the review shows no notes under the answer:\n%s", strings.Join(lines, "\n"))
	}
}

// Notes a browser sent draw on one line, with no control characters.
func TestAskAnswerBlockFlattensTheNotes(t *testing.T) {
	block := strings.Join((&askAnswerItem{lines: askAnswerLines([]serverapi.AskQuestionAnswer{
		{Question: previewLayoutQuestion, Picked: []string{"Tabs"}, Notes: "narrower\x07\non phones\r"},
	}, false)}).render(80), "\n")
	if strings.ContainsAny(block, "\x07\r") || !strings.Contains(ansi.Strip(block), "Notes: narrower on phones") {
		t.Errorf("the notes draw as %q", block)
	}
}

// A narrow window wraps the whole question, answer and notes, each hanging under its own text.
func TestAskAnswerBlockWrapsToTheWindow(t *testing.T) {
	rows := (&askAnswerItem{lines: askAnswerLines([]serverapi.AskQuestionAnswer{{
		Question: "Which authentication strategy should the deployment adopt for its public API?",
		Picked:   []string{"OAuth with refresh tokens"},
		Notes:    "keep the existing session cookies working for the admin console",
	}}, false)}).render(40)
	for i := range rows {
		rows[i] = ansi.Strip(rows[i])
	}
	want := []string{
		"  ⎿ · Which authentication strategy",
		"      should the deployment adopt for",
		"      its public API? → OAuth with",
		"      refresh tokens",
		"      Notes: keep the existing session",
		"             cookies working for the",
		"             admin console",
	}
	if !slices.Equal(rows[1:], want) {
		t.Errorf("the answered block at 40 columns draws\n%s\nwant\n%s", strings.Join(rows[1:], "\n"), strings.Join(want, "\n"))
	}
}

// Enter in empty notes keeps an earlier pick, and with nothing picked only closes them.
func TestAskPreviewEmptyNotesKeepAnEarlierPick(t *testing.T) {
	a, resp := askPreview(AskQuestion{Question: "Anything else?"})
	pressAsk(a, askN, askEnter)
	if a.active != 0 || a.questions[0].editingNotes {
		t.Fatalf("enter in empty notes with nothing picked left page %d, notes open %v; want them closed on the question", a.active, a.questions[0].editingNotes)
	}
	pressAsk(a, tea.KeyPressMsg{Code: '2', Text: "2"}, askEnter, askShiftTab, askUp, askN, askEnter)
	if a.active != 1 || a.questions[0].editingNotes {
		t.Fatalf("enter in empty notes over a pick stayed on page %d, notes open %v", a.active, a.questions[0].editingNotes)
	}
	requireUnanswered(t, resp)
	if got := a.questions[0].reply(); !slices.Equal(got.Picked, []string{"Tabs"}) {
		t.Errorf("enter in empty notes after moving to another option made the pick %+v", got)
	}
}

// In the notes, letters and digits are text, ↑/↓ never move the option cursor, and esc only closes them.
func TestAskPreviewNotesKeepTheirKeys(t *testing.T) {
	a, resp := askPreview()
	q := a.questions[0]
	pressAsk(a, askDown, askN)
	for _, k := range []tea.KeyPressMsg{{Code: 'j', Text: "j"}, {Code: 'k', Text: "k"}, {Code: '3', Text: "3"}, askN, askUp, askDown, askUp} {
		if res := pressAsk(a, k); res.close || res.intent != nil {
			t.Fatalf("%s in the notes acted on the prompt: %+v", k, res)
		}
	}
	if q.picker.cursor != 1 || q.notes.value() != "jk3n" {
		t.Fatalf("cursor %d, notes %q, want the cursor kept and the keys typed", q.picker.cursor, q.notes.value())
	}
	if res := pressAsk(a, askEsc); res.close || q.editingNotes {
		t.Fatalf("esc in the notes interrupted, or left them open: %+v", res)
	}
	requireUnanswered(t, resp)
	if view := previewView(a, 100); !strings.Contains(view, "Notes: jk3n") {
		t.Errorf("closed notes don't show what was typed:\n%s", view)
	}
}

// The notes are an option's, so n on the chat row opens nothing.
func TestAskPreviewNotesOpenOnlyFromAnOption(t *testing.T) {
	a, _ := askPreview()
	pressAsk(a, tea.KeyPressMsg{Code: '4', Text: "4"}, askN)
	if q := a.questions[0]; q.editingNotes || q.picker.cursor != q.chatRow() {
		t.Fatalf("4 then n left the cursor on %d with notes open %v", q.picker.cursor, q.editingNotes)
	}
}

// With no own-answer row, the digit after the options names the chat row and the next names nothing.
func TestAskPreviewDigitsSkipTheOwnAnswerRow(t *testing.T) {
	a, resp := askPreview()
	pressAsk(a, tea.KeyPressMsg{Code: '5', Text: "5"})
	if q := a.questions[0]; q.picker.cursor != 0 {
		t.Fatalf("5 moved the cursor to %d past the chat row", q.picker.cursor)
	}
	pressAsk(a, tea.KeyPressMsg{Code: '4', Text: "4"}, askEnter)
	requireAnswer(t, resp, askChat(previewLayoutQuestion))
}

// Previews go with single-select questions; a multi-select one keeps its boxes and takes no notes.
func TestAskPreviewMultiSelectKeepsItsList(t *testing.T) {
	q := previewQuestion()
	q.MultiSelect = true
	a, _ := testAsk(AskUserRequestMsg{Questions: []AskQuestion{q}})
	pressAsk(a, askN)
	if view := previewView(a, 100); !strings.Contains(view, "1. [ ] Sidebar") || strings.Contains(view, "Notes:") || strings.Contains(view, "┌") {
		t.Errorf("a multi-select question drew previews:\n%s", view)
	}
}

// The pointer moves the cursor over the options only, a click on the notes opens them, from the chat row on the last option, and one on an option picks it with them.
func TestAskPreviewMouse(t *testing.T) {
	a, resp := askPreview()
	q := a.questions[0]
	tabsY, _ := previewAt(t, a, 100, "Tabs")
	_, boxX := previewAt(t, a, 100, "| nav")
	a.mouse(tea.MouseMotionMsg{X: boxX, Y: tabsY}, tabsY)
	if q.picker.cursor != 0 {
		t.Fatalf("a hover over the box moved the cursor to %d", q.picker.cursor)
	}
	a.mouse(tea.MouseMotionMsg{X: 4, Y: tabsY}, tabsY)
	if q.picker.cursor != 1 {
		t.Fatalf("a hover over Tabs set the cursor to %d", q.picker.cursor)
	}
	chatY, _ := previewAt(t, a, 100, askChatLabel)
	a.mouse(tea.MouseMotionMsg{X: 60, Y: chatY}, chatY)
	if q.picker.cursor != q.chatRow() {
		t.Fatalf("a hover over the chat row set the cursor to %d", q.picker.cursor)
	}
	notesY, notesX := previewAt(t, a, 100, "Notes:")
	a.mouse(tea.MouseClickMsg{X: notesX + 2, Y: notesY, Button: tea.MouseLeft}, notesY)
	if !q.editingNotes || q.picker.cursor != len(q.Options)-1 {
		t.Fatalf("a click on the notes from the chat row left them open %v with the cursor on %d", q.editingNotes, q.picker.cursor)
	}
	a.paste("narrower")
	sidebarY, _ := previewAt(t, a, 100, "Sidebar")
	a.mouse(tea.MouseMotionMsg{X: 4, Y: sidebarY}, sidebarY)
	if q.picker.cursor != len(q.Options)-1 {
		t.Fatalf("a hover while the notes are open moved the cursor to %d", q.picker.cursor)
	}
	res, _, _ := a.mouse(tea.MouseClickMsg{X: 4, Y: sidebarY, Button: tea.MouseLeft}, sidebarY)
	requireAnswer(t, resp, AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: previewLayoutQuestion, Picked: []string{"Sidebar"}, Notes: "narrower"}}})
	if !res.close {
		t.Error("the click answered but left the question up")
	}
}

// Narrow, the box goes under the options, and the mouse finds the rows there.
func TestAskPreviewStacksWhenNarrow(t *testing.T) {
	a, resp := askPreview()
	view := previewView(a, 50)
	if !strings.Contains(view, "\n┌") {
		t.Fatalf("the box sits beside the options at 50 columns:\n%s", view)
	}
	tabsY, _ := previewAt(t, a, 50, "Tabs")
	a.mouse(tea.MouseClickMsg{X: 40, Y: tabsY, Button: tea.MouseLeft}, tabsY)
	requireAnswer(t, resp, askPicked(previewLayoutQuestion, "Tabs"))
}

// A preview taller than the budget clips inside its box and says how much it hides.
func TestAskPreviewClipsToTheBudget(t *testing.T) {
	q := previewQuestion()
	var long strings.Builder
	for i := range 40 {
		fmt.Fprintf(&long, "line %d\n\n", i)
	}
	q.Options[0].Preview = long.String()
	a, _ := testAsk(AskUserRequestMsg{Questions: []AskQuestion{q}})
	view := ansi.Strip(a.view(100, 20))
	if lines := strings.Count(view, "\n") + 1; lines > 20 || !strings.Contains(view, "lines hidden") {
		t.Errorf("the view takes %d of 20 lines, or doesn't say what it hides:\n%s", lines, view)
	}
	if !strings.Contains(view, askChatLabel) {
		t.Errorf("the clipped preview pushed the chat row out:\n%s", view)
	}
}

// A word wider than the box breaks inside it rather than pushing the border out.
func TestAskPreviewBreaksALongWordInsideTheBox(t *testing.T) {
	q := previewQuestion()
	q.Options[0].Preview = strings.Repeat("x", 150)
	a, _ := testAsk(AskUserRequestMsg{Questions: []AskQuestion{q}})
	view := previewView(a, 100)
	_, right := previewAt(t, a, 100, "┐")
	for l := range strings.SplitSeq(view, "\n") {
		if before, _, found := strings.CutLast(l, "│"); found && ansi.StringWidth(before) != right {
			t.Fatalf("a row's border is at column %d, not %d:\n%s", ansi.StringWidth(before), right, view)
		}
	}
	if got := strings.Count(view, "x"); got != 150 {
		t.Errorf("the box shows %d of the word's 150 letters:\n%s", got, view)
	}
}

// The model writes the preview, so none of it reaches the terminal as a control sequence.
func TestAskPreviewDrawsNoEscapeSequences(t *testing.T) {
	q := previewQuestion()
	q.Options[0].Preview = "boom\x1b[2J\x1b]0;owned\x07\u009b31m"
	a, _ := testAsk(AskUserRequestMsg{Questions: []AskQuestion{q}})
	view := a.view(100, 30)
	for _, seq := range []string{"\x1b[2J", "\x1b]0;", "\x07", "\u009b"} {
		if strings.Contains(view, seq) {
			t.Errorf("%q from the preview is drawn:\n%q", seq, view)
		}
	}
}

// tab and shift+tab switch pages with the notes open, and they are still open on coming back.
func TestAskPreviewTabLeavesTheNotesOpen(t *testing.T) {
	a, _ := askPreview(AskQuestion{Question: "Anything else?"})
	pressAsk(a, askN, askTab)
	if a.active != 1 {
		t.Fatalf("tab in the notes stayed on page %d", a.active)
	}
	pressAsk(a, askShiftTab)
	if a.active != 0 || !a.questions[0].editingNotes {
		t.Fatalf("shift+tab came back to page %d with the notes open %v", a.active, a.questions[0].editingNotes)
	}
}

// A keystroke in flight when the prompt appears can't open the notes, and is text on a typed row.
func TestAskPreviewKeyGraceHoldsTheNotes(t *testing.T) {
	a, _ := askPreview()
	if !a.answerKey(askN) {
		t.Error("n isn't held back while a preview question has just appeared")
	}
	typed, _ := testAsk(AskUserRequestMsg{Questions: oneQuestion("Anything else?")})
	if typed.answerKey(askN) {
		t.Error("n is held back from a question's typed row")
	}
}

// The box is as large as the question's largest preview, so moving the cursor never shifts the rows under it.
func TestAskPreviewKeepsItsSize(t *testing.T) {
	a, _ := testAsk(AskUserRequestMsg{Questions: []AskQuestion{{Question: previewLayoutQuestion, Options: []AskOption{
		{Label: "Short", Preview: "one line"},
		{Label: "Tall", Preview: "a much wider line than the others\n\nb\n\nc\n\nd"},
		{Label: "None"},
	}}}})
	size := func() [3]int {
		_, right := previewAt(t, a, 100, "┐")
		bottom, _ := previewAt(t, a, 100, "┘")
		notes, _ := previewAt(t, a, 100, "Notes:")
		return [3]int{right, bottom, notes}
	}
	first := size()
	for range 2 {
		pressAsk(a, askDown)
		if got := size(); got != first {
			t.Fatalf("on row %d the box's right edge, bottom and notes are at %v, not %v:\n%s", a.questions[0].picker.cursor, got, first, previewView(a, 100))
		}
	}
}
