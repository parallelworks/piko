package tui

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func askOnScreen(t *testing.T, m FSModel, req AskUserRequestMsg) FSModel {
	t.Helper()
	if req.Response == nil {
		req.Response = make(chan AskAnswer, 1)
	}
	next, _ := m.Update(req)
	m = next.(FSModel)
	requireSurface[*askPrompt](t, m)
	return m
}

func oneQuestion(question string, options ...AskOption) []AskQuestion {
	return []AskQuestion{{Question: question, Options: options}}
}

func askPicked(question string, labels ...string) AskAnswer {
	return AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: question, Picked: labels}}}
}

func askTyped(question, text string) AskAnswer {
	return AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: question, Text: text}}}
}

func askChat(question string) AskAnswer {
	return AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: question}}, Chat: true}
}

func askShown(m FSModel) *askPrompt {
	a, _ := m.host.owner().(*askPrompt)
	return a
}

func testAsk(req AskUserRequestMsg) (*askPrompt, chan AskAnswer) {
	resp := make(chan AskAnswer, 1)
	req.Response = resp
	return newAskPrompt(req), resp
}

func pressAsk(a *askPrompt, keys ...tea.KeyPressMsg) surfaceResult {
	var res surfaceResult
	for _, k := range keys {
		res, _ = a.update(k)
	}
	return res
}

var (
	askDown  = tea.KeyPressMsg{Code: tea.KeyDown}
	askEnter = tea.KeyPressMsg{Code: tea.KeyEnter}
	askSpace = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
)

func TestAskPromptAnswersWithTheRowUnderTheCursor(t *testing.T) {
	for _, tc := range []struct {
		name   string
		keys   []tea.KeyPressMsg
		answer AskAnswer
		noted  string
	}{
		{"option", []tea.KeyPressMsg{askDown, askEnter}, askPicked("Which auth method?", "JWT"), "JWT"},
		{"digit", []tea.KeyPressMsg{{Code: '2', Text: "2"}, askEnter}, askPicked("Which auth method?", "JWT"), "JWT"},
		{"chat", []tea.KeyPressMsg{askDown, askDown, askDown, askEnter}, askChat("Which auth method?"), askChatLabel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, resp := testAsk(AskUserRequestMsg{Questions: oneQuestion("Which auth method?", authOptions...)})
			res := pressAsk(a, tc.keys...)
			requireAnswer(t, resp, tc.answer)
			want := askAnsweredMsg{lines: []askAnswerLine{{question: "Which auth method?", answer: tc.noted}}}
			if !res.close || !reflect.DeepEqual(res.intent, want) {
				t.Errorf("result = %+v, want the question closed with %+v for the root to record", res, want)
			}
		})
	}
}

func multiSelectQuestion() AskUserRequestMsg {
	return AskUserRequestMsg{Questions: []AskQuestion{{Question: "Which auth method?", Options: authOptions, MultiSelect: true}}}
}

// Enter and space tick and untick a multi-select option, and only the row under the own answer sends the ticks.
func TestAskPromptMultiSelectSendsFromItsConfirmRow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		keys   []tea.KeyPressMsg
		answer AskAnswer
		noted  string
	}{
		{"ticked", []tea.KeyPressMsg{askEnter, askDown, askEnter, askEnter, askSpace, askDown, askDown, askEnter}, askPicked("Which auth method?", "OAuth", "JWT"), "OAuth, JWT"},
		{"none ticked", []tea.KeyPressMsg{askDown, askDown, askDown, askEnter}, askPicked("Which auth method?"), ""},
		{"chat keeps its number", []tea.KeyPressMsg{{Code: '4', Text: "4"}, askEnter}, askChat("Which auth method?"), askChatLabel},
		{"a digit past chat names no row", []tea.KeyPressMsg{{Code: '5', Text: "5"}, askEnter, askDown, askDown, askDown, askEnter}, askPicked("Which auth method?", "OAuth"), "OAuth"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, resp := testAsk(multiSelectQuestion())
			pressAsk(a, tc.keys[:len(tc.keys)-1]...)
			requireUnanswered(t, resp)
			res := pressAsk(a, tc.keys[len(tc.keys)-1])
			requireAnswer(t, resp, tc.answer)
			want := askAnsweredMsg{lines: []askAnswerLine{{question: "Which auth method?", answer: tc.noted}}}
			if !res.close || !reflect.DeepEqual(res.intent, want) {
				t.Errorf("result = %+v, want the question closed with %+v for the root to record", res, want)
			}
		})
	}
}

// A multi-select question's typed row is ticked while it holds text, and enter there goes on to the confirm row.
func TestAskPromptMultiSelectTicksItsTypedRow(t *testing.T) {
	a, resp := testAsk(multiSelectQuestion())
	pressAsk(a, askEnter, askDown, askDown)
	a.paste("PASETO")
	pressAsk(a, askEnter)
	requireUnanswered(t, resp)
	q := a.questions[0]
	if view := ansi.Strip(a.view(80, 22)); !strings.Contains(view, "3. [x] PASETO") || q.picker.cursor != q.confirmRow() {
		t.Fatalf("enter on the typed row left the cursor on row %d:\n%s", q.picker.cursor, view)
	}
	pressAsk(a, askEnter)
	requireAnswer(t, resp, AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: "Which auth method?", Picked: []string{"OAuth"}, Text: "PASETO"}}})
}

func TestAskPromptMultiSelectClickTicksAndConfirms(t *testing.T) {
	a, resp := testAsk(multiSelectQuestion())
	a.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, askLine(t, a, "JWT"))
	requireUnanswered(t, resp)
	a.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, askLine(t, a, "Submit"))
	requireAnswer(t, resp, askPicked("Which auth method?", "JWT"))
}

// askLine is the row of the prompt's view, at 40 columns, that shows text.
func askLine(t *testing.T, a *askPrompt, text string) int {
	t.Helper()
	lines := strings.Split(ansi.Strip(a.view(40, 22)), "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, text) })
	if i < 0 {
		t.Fatalf("%q is not drawn:\n%s", text, strings.Join(lines, "\n"))
	}
	return i
}

// A question with no options is one typed row, and an empty one is an answer still being written.
func TestAskPromptWithoutOptionsTakesTypedText(t *testing.T) {
	a, resp := testAsk(AskUserRequestMsg{Questions: oneQuestion("Which auth method?")})
	if view := ansi.Strip(a.view(80, 22)); !strings.Contains(view, "Type your answer…") {
		t.Fatalf("no typed row on the question:\n%s", view)
	}
	if res := pressAsk(a, askDown, askEnter); res.close {
		t.Fatal("enter on an empty row closed the question")
	}
	requireUnanswered(t, resp)
	a.paste("PASETO v4")
	pressAsk(a, askEnter)
	requireAnswer(t, resp, askTyped("Which auth method?", "PASETO v4"))
}

// A paste lands in the row being typed, so a stray one on an option answers nothing.
func TestAskPromptPastesIntoItsTypedRow(t *testing.T) {
	a, resp := testAsk(AskUserRequestMsg{Questions: oneQuestion("Which auth method?", authOptions...)})
	a.paste("PASETO")
	if a.questions[0].answer.value() != "" || len(resp) != 0 {
		t.Fatalf("a paste on an option reached the own-answer row (%q) or answered", a.questions[0].answer.value())
	}
	pressAsk(a, askDown, askDown)
	a.paste("PASETO\nv4")
	if got := a.questions[0].answer.value(); got != "PASETO\nv4" {
		t.Errorf("own-answer row = %q, want the paste with its newline", got)
	}
}

// Esc and ctrl+c stop the main turn and send no answer: "dismissed" would invite a re-ask.
func TestAskPromptCancelStopsTheMainTurn(t *testing.T) {
	for name, cancel := range map[string]func(a *askPrompt) surfaceResult{
		"esc":    func(a *askPrompt) surfaceResult { return pressAsk(a, tea.KeyPressMsg{Code: tea.KeyEscape}) },
		"ctrl+c": func(a *askPrompt) surfaceResult { res, _ := a.interrupt(); return res },
	} {
		a, resp := testAsk(AskUserRequestMsg{Questions: oneQuestion("Which auth method?", authOptions...)})
		res := cancel(a)
		if stop, ok := res.intent.(stopPromptOwnerMsg); !res.close || !ok || stop.session != rootSessionID {
			t.Errorf("%s: result = %+v, want the question closed and the main turn stopped", name, res)
		}
		requireUnanswered(t, resp)
	}
}

func TestAskPromptLeavesPageKeysToTheTranscript(t *testing.T) {
	a, resp := testAsk(AskUserRequestMsg{Questions: oneQuestion("Which auth method?", authOptions...)})
	res := pressAsk(a, askDown, tea.KeyPressMsg{Code: tea.KeyPgUp})
	if res.page != "pgup" || a.questions[0].picker.cursor != 1 || len(resp) != 0 {
		t.Errorf("pgup: page %q, cursor %d, answered %d; want the transcript paged and the question untouched", res.page, a.questions[0].picker.cursor, len(resp))
	}
}

// Permission requests queue behind a question too, and it says how many wait.
func TestAskPromptCountsTheRequestsBehindIt(t *testing.T) {
	a, _ := testAsk(AskUserRequestMsg{Questions: oneQuestion("Which auth method?", authOptions...)})
	a.update(promptsWaitingMsg{n: 2})
	if view := ansi.Strip(a.view(80, 22)); !strings.Contains(view, "(2 more request(s) waiting)") {
		t.Errorf("view does not count the requests behind it:\n%s", view)
	}
}

// Wrapped labels and descriptions push the rows below them down; hover and clicks follow what is drawn.
func TestAskPromptMouseFollowsWrappedRows(t *testing.T) {
	a, resp := testAsk(AskUserRequestMsg{Questions: oneQuestion("Which authentication strategy should we adopt for this deployment?",
		AskOption{Label: "Delegate every request to the upstream identity provider over OAuth", Description: "Slower but avoids storing any long-lived credentials on our side"},
		AskOption{Label: "ZEBRA"},
	)})
	zebra := askLine(t, a, "ZEBRA")
	if zebra <= askLine(t, a, "Delegate")+2 {
		t.Fatalf("the first option did not wrap:\n%s", ansi.Strip(a.view(40, 22)))
	}

	a.mouse(tea.MouseMotionMsg{}, zebra)
	if a.questions[0].picker.cursor != 1 {
		t.Fatalf("hover on ZEBRA set cursor %d, want 1", a.questions[0].picker.cursor)
	}
	a.mouse(tea.MouseMotionMsg{}, askLine(t, a, "credentials"))
	if a.questions[0].picker.cursor != 0 {
		t.Errorf("hover on the first option's wrapped description set cursor %d, want 0", a.questions[0].picker.cursor)
	}
	if _, _, took := a.mouse(tea.MouseWheelMsg{Button: tea.MouseWheelDown}, -1); took {
		t.Error("the question took a wheel over the transcript")
	}
	res, _, _ := a.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, zebra)
	requireAnswer(t, resp, askPicked("Which authentication strategy should we adopt for this deployment?", "ZEBRA"))
	if !res.close {
		t.Error("the click answered but left the question up")
	}
}

// The model writes the question, so none of it reaches the terminal as a control sequence; the answer still names the label as asked.
func TestAskPromptDrawsNoEscapeSequencesFromTheModel(t *testing.T) {
	question, label := "Which\x1b[2J auth\r method?", "OAuth\x1b]0;owned\x07"
	a, resp := testAsk(AskUserRequestMsg{Questions: []AskQuestion{{
		Question: question,
		Header:   "Auth\u009b31m",
		Options:  []AskOption{{Label: label, Description: "Delegated\x1b[1A login"}, {Label: "JWT"}},
	}}})
	pressAsk(a, askDown, askDown)
	drawn := []string{a.view(80, 22)}
	pressAsk(a, tea.KeyPressMsg{Code: tea.KeyUp}, tea.KeyPressMsg{Code: tea.KeyUp}, askEnter)
	want := askPicked(question, label)
	requireAnswer(t, resp, want)
	drawn = append(drawn, (&askAnswerItem{lines: askAnswerLines(want.Answers, false)}).render(80)...)
	for _, seq := range []string{"\x1b[2J", "\x1b]0;", "\x07", "\r", "\u009b", "\x1b[1A"} {
		for _, d := range drawn {
			if strings.Contains(d, seq) {
				t.Errorf("%q from the model is drawn:\n%q", seq, d)
			}
		}
	}
}

// Stripped of ESC, a label's sequences draw as text and wrap, and the mouse counts the rows as drawn.
func TestAskPromptMouseCountsTheRowsItDraws(t *testing.T) {
	a, resp := testAsk(AskUserRequestMsg{Questions: oneQuestion("Which auth method?",
		AskOption{Label: "OAuth" + strings.Repeat("\x1b[0m", 12)},
		AskOption{Label: "ZEBRA"},
	)})
	zebra := askLine(t, a, "ZEBRA")
	if zebra <= askLine(t, a, "OAuth")+1 {
		t.Fatalf("the stripped label did not wrap:\n%s", ansi.Strip(a.view(40, 22)))
	}
	a.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, zebra)
	requireAnswer(t, resp, askPicked("Which auth method?", "ZEBRA"))
}

// A single-select question without previews takes notes under its own answer, where n is still text; a multi-select one takes none.
func TestAskPromptNotesOnAPlainQuestion(t *testing.T) {
	a, resp := testAsk(AskUserRequestMsg{Questions: oneQuestion("Which auth method?", authOptions...)})
	if view := ansi.Strip(a.view(80, 22)); !strings.Contains(view, "  Notes: press n to add notes") || !strings.Contains(view, "n add notes ·") {
		t.Fatalf("a plain question offers no notes:\n%s", view)
	}
	q := a.questions[0]
	pressAsk(a, askDown, askDown, askN)
	if q.editingNotes || q.answer.value() != "n" {
		t.Fatalf("n on the own-answer row opened the notes %v, typed %q", q.editingNotes, q.answer.value())
	}
	pressAsk(a, askUp, askN)
	a.paste("with refresh tokens")
	res := pressAsk(a, askEnter)
	requireAnswer(t, resp, AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: "Which auth method?", Picked: []string{"JWT"}, Notes: "with refresh tokens"}}})
	if l := res.intent.(askAnsweredMsg).lines[0]; l.answer != "JWT" || l.notes != "with refresh tokens" {
		t.Errorf("the transcript shows %q with notes %q", l.answer, l.notes)
	}

	multi, _ := testAsk(multiSelectQuestion())
	pressAsk(multi, askN)
	if view := ansi.Strip(multi.view(80, 22)); multi.questions[0].editingNotes || strings.Contains(view, "Notes:") {
		t.Errorf("a multi-select question took notes:\n%s", view)
	}
}

// A click on a plain question's notes opens them, and the rows under them follow their height while they are open.
func TestAskPromptNotesMouse(t *testing.T) {
	for _, tc := range []struct {
		name, click string
		want        AskAnswer
	}{
		{"an option picks it with the notes", "OAuth", AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: "Which auth method?", Picked: []string{"OAuth"}, Notes: "one\ntwo\nthree"}}}},
		{"chat sends the notes too", askChatLabel, AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: "Which auth method?", Notes: "one\ntwo\nthree"}}, Chat: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, resp := testAsk(AskUserRequestMsg{Questions: oneQuestion("Which auth method?", authOptions...)})
			q := a.questions[0]
			pressAsk(a, askDown, askDown, askDown)
			a.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, askLine(t, a, "Notes:"))
			if !q.editingNotes || q.picker.cursor != len(q.Options)-1 {
				t.Fatalf("a click on the notes from the chat row left them open %v with the cursor on %d", q.editingNotes, q.picker.cursor)
			}
			a.paste("one\ntwo\nthree")
			a.mouse(tea.MouseMotionMsg{}, askLine(t, a, "OAuth"))
			if q.picker.cursor != len(q.Options)-1 {
				t.Fatalf("a hover while the notes are open moved the cursor to %d", q.picker.cursor)
			}
			a.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, askLine(t, a, tc.click))
			requireAnswer(t, resp, tc.want)
		})
	}
}

// Questions and permission requests wait in one queue, first in, first out.
func TestFSQuestionsQueueWithPermissionRequests(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m = beginTurn(t, m, "deploy it")
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "make deploy", Session: rootSessionID})
	for _, msg := range []tea.Msg{
		ConfirmRequestMsg{Command: "go vet ./...", Agent: "audit", Session: "task-1", Result: make(chan ConfirmResult, 1)},
		AskUserRequestMsg{Questions: oneQuestion("which?"), Response: make(chan AskAnswer, 1)},
		ConfirmRequestMsg{Command: "go build ./...", Agent: "build", Session: "task-2", Result: make(chan ConfirmResult, 1)},
	} {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}

	m = fsKey(t, m, askEnter)
	requireConfirm(t, m, "go vet ./...")
	m = fsKey(t, m, askEnter)
	if askShown(m) == nil {
		t.Fatalf("the question did not follow the request ahead of it; footer:\n%s", footerText(m))
	}
	if !strings.Contains(footerText(m), "(1 more request(s) waiting)") {
		t.Errorf("the question does not count the request behind it; footer:\n%s", footerText(m))
	}
	m = answerFS(t, m, "the first one")
	requireConfirm(t, m, "go build ./...")
}

// A keystroke already in flight when the question appears doesn't answer it; navigation still moves.
func TestFSQuestionIgnoresInFlightAnswerKeys(t *testing.T) {
	advance := holdGrace(t)
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m = beginTurn(t, m, "pick an auth method")
	resp := make(chan AskAnswer, 1)
	m = askOnScreen(t, m, AskUserRequestMsg{Questions: oneQuestion("Which auth method?", authOptions...), Response: resp})

	m = fsKey(t, m, askDown)
	m = fsKey(t, m, askEnter)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	requireUnanswered(t, resp)
	if askShown(m) == nil {
		t.Fatal("a key in flight closed the question")
	}

	advance(confirmKeyGrace)
	fsKey(t, m, askEnter)
	requireAnswer(t, resp, askPicked("Which auth method?", "JWT"))
}

// The question is the main turn's, so its outcome goes there even when shown over a child's window.
func TestFSQuestionRecordsInTheMainTranscript(t *testing.T) {
	overChild := func(t *testing.T) (FSModel, chan struct{}) {
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
		m = beginTurn(t, m, "pick an auth method")
		child := &agentSession{id: "task-1", name: "audit", agent: &stubAgent{mode: "accept-edits"}, fromHistory: true}
		m.sessions = append(m.sessions, child)
		m.sessionByID["task-1"] = child
		m.switchSession(1)
		done := make(chan struct{})
		return askOnScreen(t, m, AskUserRequestMsg{Questions: oneQuestion("Which auth method?", authOptions...), Done: done}), done
	}
	inMainOnly := func(t *testing.T, m FSModel, what string, has func(*agentSession) bool) {
		t.Helper()
		if !has(m.sessions[0]) || has(m.cur()) {
			t.Errorf("%s: in the main transcript %v, in the child's %v; want only the main one", what, has(m.sessions[0]), has(m.cur()))
		}
	}

	t.Run("answered here", func(t *testing.T) {
		m, _ := overChild(t)
		inMainOnly(t, fsKey(t, m, askEnter), "the answer", func(s *agentSession) bool { return findAskAnswer(s.items) != nil })
	})
	t.Run("answered elsewhere", func(t *testing.T) {
		m, done := overChild(t)
		close(done)
		next, _ := m.Update(approvalResolvedMsg{done: done})
		inMainOnly(t, next.(FSModel), "the note", func(s *agentSession) bool {
			return slices.ContainsFunc(s.items, func(it transcriptItem) bool {
				n, ok := it.(*noticeItem)
				return ok && strings.Contains(n.text, "Resolved somewhere else.")
			})
		})
	})
}

// twoQuestions asks a single-select question, then a multi-select one.
func twoQuestions() AskUserRequestMsg {
	return AskUserRequestMsg{Questions: []AskQuestion{
		{Question: "Which auth method?", Header: "Auth", Options: authOptions},
		{Question: "Which regions?", Header: "Regions", MultiSelect: true, Options: []AskOption{{Label: "us"}, {Label: "eu"}}},
	}}
}

var (
	askTab      = tea.KeyPressMsg{Code: tea.KeyTab}
	askShiftTab = tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
)

func TestAskQuestionsSwitchWithTabOnly(t *testing.T) {
	a, _ := testAsk(twoQuestions())
	for _, step := range []struct {
		key  tea.KeyPressMsg
		want int
	}{
		{askTab, 1}, {askTab, 2}, {askTab, 0}, {askShiftTab, 2}, {askShiftTab, 1},
		{tea.KeyPressMsg{Code: tea.KeyRight}, 1}, {tea.KeyPressMsg{Code: tea.KeyLeft}, 1},
	} {
		pressAsk(a, step.key)
		if a.active != step.want {
			t.Fatalf("after %s the prompt shows page %d, want %d", step.key, a.active, step.want)
		}
	}
	// On a typed row ← and → move the caret, and tab still switches.
	pressAsk(a, askDown, askDown)
	a.paste("apac")
	pressAsk(a, tea.KeyPressMsg{Code: tea.KeyLeft}, tea.KeyPressMsg{Code: 'x', Text: "x"})
	if got := a.questions[1].answer.value(); got != "apaxc" || a.active != 1 {
		t.Fatalf("typed row = %q on page %d, want the caret moved and the page kept", got, a.active)
	}
	pressAsk(a, askTab)
	if a.active != 2 {
		t.Errorf("tab on a typed row shows page %d, want the review", a.active)
	}
}

func TestAskQuestionsMoveOnAndSubmitEveryAnswer(t *testing.T) {
	a, resp := testAsk(twoQuestions())
	pressAsk(a, askDown, askEnter)
	if a.active != 1 {
		t.Fatalf("picking an answer shows page %d, want the next question", a.active)
	}
	pressAsk(a, askEnter, askDown, askEnter, askDown, askDown, askEnter)
	if !a.onReview() {
		t.Fatalf("the last answer shows page %d, want the review", a.active)
	}
	res := pressAsk(a, askEnter)
	requireAnswer(t, resp, AskAnswer{Answers: []serverapi.AskQuestionAnswer{
		{Question: "Which auth method?", Picked: []string{"JWT"}},
		{Question: "Which regions?", Picked: []string{"us", "eu"}},
	}})
	want := askAnsweredMsg{lines: []askAnswerLine{{question: "Which auth method?", answer: "JWT"}, {question: "Which regions?", answer: "us, eu"}}}
	if !res.close || !reflect.DeepEqual(res.intent, want) {
		t.Errorf("result = %+v, want the prompt closed with %+v", res, want)
	}
}

func TestAskQuestionsKeepTheirOwnRows(t *testing.T) {
	a, _ := testAsk(twoQuestions())
	pressAsk(a, askDown, askTab, askSpace, askShiftTab)
	if a.questions[0].picker.cursor != 1 || a.questions[1].picker.cursor != 0 || !a.questions[1].selected[0] {
		t.Errorf("cursors %d and %d, ticks %v; want each question's own", a.questions[0].picker.cursor, a.questions[1].picker.cursor, a.questions[1].selected)
	}
}

func TestAskReviewSubmitsAnUnansweredQuestionBlank(t *testing.T) {
	a, resp := testAsk(twoQuestions())
	pressAsk(a, askEnter, askTab, askEnter)
	requireAnswer(t, resp, AskAnswer{Answers: []serverapi.AskQuestionAnswer{
		{Question: "Which auth method?", Picked: []string{"OAuth"}},
		{Question: "Which regions?"},
	}})
}

func TestAskReviewCancelInterrupts(t *testing.T) {
	for _, keys := range [][]tea.KeyPressMsg{{askDown, askEnter}, {{Code: tea.KeyEscape}}} {
		a, resp := testAsk(twoQuestions())
		pressAsk(a, askShiftTab)
		res := pressAsk(a, keys...)
		if res.intent != (stopPromptOwnerMsg{session: rootSessionID}) || len(resp) != 0 {
			t.Errorf("%v on the review: result %+v, answered %d; want the turn stopped unanswered", keys, res, len(resp))
		}
	}
}

func TestAskChatSendsTheAnswersSoFar(t *testing.T) {
	a, resp := testAsk(twoQuestions())
	pressAsk(a, askEnter, askDown, askDown, askDown, askDown, askEnter)
	requireAnswer(t, resp, AskAnswer{Chat: true, Answers: []serverapi.AskQuestionAnswer{
		{Question: "Which auth method?", Picked: []string{"OAuth"}},
		{Question: "Which regions?"},
	}})
}

func TestAskPillsSwitchOnAClick(t *testing.T) {
	a, _ := testAsk(twoQuestions())
	strip := strings.Split(ansi.Strip(a.view(80, 30)), "\n")[1]
	col := ansi.StringWidth(strip[:strings.Index(strip, "Regions")])
	if _, _, took := a.mouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: col}, 1); !took || a.active != 1 {
		t.Errorf("a click on the Regions pill in %q: taken %v, page %d; want the second question", strip, took, a.active)
	}
}

// Pages pad to the tallest, so switching holds the rows under the prompt still, but never past its budget.
func TestAskPagesPadToTheTallestWithinTheBudget(t *testing.T) {
	req := twoQuestions()
	req.Questions[0].Options = []AskOption{{Label: "a"}, {Label: "b"}, {Label: "c"}, {Label: "d"}, {Label: "e"}, {Label: "f"}}
	a, _ := testAsk(req)
	first := strings.Count(a.view(80, 40), "\n")
	pressAsk(a, askTab)
	if got := strings.Count(a.view(80, 40), "\n"); got != first {
		t.Errorf("the second page is %d lines, want the first's %d", got+1, first+1)
	}
	if got := strings.Count(a.view(80, 13), "\n") + 1; got > 13 {
		t.Errorf("the second page is %d lines in a budget of 13", got)
	}
}
