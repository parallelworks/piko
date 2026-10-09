package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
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
		multi  bool
		keys   []tea.KeyPressMsg
		answer AskAnswer
		noted  string
	}{
		{"option", false, []tea.KeyPressMsg{askDown, askEnter}, AskAnswer{Text: "JWT"}, "JWT"},
		{"digit", false, []tea.KeyPressMsg{{Code: '2', Text: "2"}, askEnter}, AskAnswer{Text: "JWT"}, "JWT"},
		{"chat", false, []tea.KeyPressMsg{askDown, askDown, askDown, askEnter}, AskAnswer{Chat: true}, askChatLabel},
		{"ticked", true, []tea.KeyPressMsg{askSpace, askDown, askSpace, askEnter}, AskAnswer{Text: "OAuth, JWT"}, "OAuth, JWT"},
		{"none ticked", true, []tea.KeyPressMsg{askDown, askEnter}, AskAnswer{Text: "JWT"}, "JWT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, resp := testAsk(AskUserRequestMsg{Question: "Which auth method?", Options: authOptions, MultiSelect: tc.multi})
			res := pressAsk(a, tc.keys...)
			requireAnswer(t, resp, tc.answer)
			want := askAnsweredMsg{question: "Which auth method?", answer: tc.noted}
			if !res.close || res.intent != want {
				t.Errorf("result = %+v, want the question closed with %+v for the root to record", res, want)
			}
		})
	}
}

// A question with no options is one typed row, and an empty one is an answer still being written.
func TestAskPromptWithoutOptionsTakesTypedText(t *testing.T) {
	a, resp := testAsk(AskUserRequestMsg{Question: "Which auth method?"})
	if view := ansi.Strip(a.view(80, 22)); !strings.Contains(view, "Type your answer…") {
		t.Fatalf("no typed row on the question:\n%s", view)
	}
	if res := pressAsk(a, askDown, askEnter); res.close {
		t.Fatal("enter on an empty row closed the question")
	}
	requireUnanswered(t, resp)
	a.paste("PASETO v4")
	pressAsk(a, askEnter)
	requireAnswer(t, resp, AskAnswer{Text: "PASETO v4"})
}

// A paste lands in the row being typed, so a stray one on an option answers nothing.
func TestAskPromptPastesIntoItsTypedRow(t *testing.T) {
	a, resp := testAsk(AskUserRequestMsg{Question: "Which auth method?", Options: authOptions})
	a.paste("PASETO")
	if a.answer.value() != "" || len(resp) != 0 {
		t.Fatalf("a paste on an option reached the own-answer row (%q) or answered", a.answer.value())
	}
	pressAsk(a, askDown, askDown)
	a.paste("PASETO\nv4")
	if got := a.answer.value(); got != "PASETO\nv4" {
		t.Errorf("own-answer row = %q, want the paste with its newline", got)
	}
}

// Esc and ctrl+c stop the main turn and send no answer: "dismissed" would invite a re-ask.
func TestAskPromptCancelStopsTheMainTurn(t *testing.T) {
	for name, cancel := range map[string]func(a *askPrompt) surfaceResult{
		"esc":    func(a *askPrompt) surfaceResult { return pressAsk(a, tea.KeyPressMsg{Code: tea.KeyEscape}) },
		"ctrl+c": func(a *askPrompt) surfaceResult { res, _ := a.interrupt(); return res },
	} {
		a, resp := testAsk(AskUserRequestMsg{Question: "Which auth method?", Options: authOptions})
		res := cancel(a)
		if stop, ok := res.intent.(stopPromptOwnerMsg); !res.close || !ok || stop.session != rootSessionID {
			t.Errorf("%s: result = %+v, want the question closed and the main turn stopped", name, res)
		}
		requireUnanswered(t, resp)
	}
}

func TestAskPromptLeavesPageKeysToTheTranscript(t *testing.T) {
	a, resp := testAsk(AskUserRequestMsg{Question: "Which auth method?", Options: authOptions})
	res := pressAsk(a, askDown, tea.KeyPressMsg{Code: tea.KeyPgUp})
	if res.page != "pgup" || a.picker.cursor != 1 || len(resp) != 0 {
		t.Errorf("pgup: page %q, cursor %d, answered %d; want the transcript paged and the question untouched", res.page, a.picker.cursor, len(resp))
	}
}

// Permission requests queue behind a question too, and it says how many wait.
func TestAskPromptCountsTheRequestsBehindIt(t *testing.T) {
	a, _ := testAsk(AskUserRequestMsg{Question: "Which auth method?", Options: authOptions})
	a.update(promptsWaitingMsg{n: 2})
	if view := ansi.Strip(a.view(80, 22)); !strings.Contains(view, "(2 more request(s) waiting)") {
		t.Errorf("view does not count the requests behind it:\n%s", view)
	}
}

// Wrapped labels and descriptions push the rows below them down; hover and clicks follow what is drawn.
func TestAskPromptMouseFollowsWrappedRows(t *testing.T) {
	a, resp := testAsk(AskUserRequestMsg{
		Question: "Which authentication strategy should we adopt for this deployment?",
		Options: []AskOption{
			{Label: "Delegate every request to the upstream identity provider over OAuth", Description: "Slower but avoids storing any long-lived credentials on our side"},
			{Label: "ZEBRA"},
		},
	})
	lines := strings.Split(ansi.Strip(a.view(40, 22)), "\n")
	row := func(text string) int {
		t.Helper()
		i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, text) })
		if i < 0 {
			t.Fatalf("%q is not drawn:\n%s", text, strings.Join(lines, "\n"))
		}
		return i
	}
	zebra := row("ZEBRA")
	if zebra <= row("Delegate")+2 {
		t.Fatalf("the first option did not wrap:\n%s", strings.Join(lines, "\n"))
	}

	a.mouse(tea.MouseMotionMsg{}, zebra)
	if a.picker.cursor != 1 {
		t.Fatalf("hover on ZEBRA set cursor %d, want 1", a.picker.cursor)
	}
	a.mouse(tea.MouseMotionMsg{}, row("credentials"))
	if a.picker.cursor != 0 {
		t.Errorf("hover on the first option's wrapped description set cursor %d, want 0", a.picker.cursor)
	}
	if _, _, took := a.mouse(tea.MouseWheelMsg{Button: tea.MouseWheelDown}, -1); took {
		t.Error("the question took a wheel over the transcript")
	}
	res, _, _ := a.mouse(tea.MouseClickMsg{Button: tea.MouseLeft}, zebra)
	requireAnswer(t, resp, AskAnswer{Text: "ZEBRA"})
	if !res.close {
		t.Error("the click answered but left the question up")
	}
}

// Questions and permission requests wait in one queue, first in, first out.
func TestFSQuestionsQueueWithPermissionRequests(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m = beginTurn(t, m, "deploy it")
	m = confirmOnScreen(t, m, ConfirmRequestMsg{Command: "make deploy", Session: rootSessionID})
	for _, msg := range []tea.Msg{
		ConfirmRequestMsg{Command: "go vet ./...", Agent: "audit", Session: "task-1", Result: make(chan ConfirmResult, 1)},
		AskUserRequestMsg{Question: "which?", Response: make(chan AskAnswer, 1)},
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
	m = askOnScreen(t, m, AskUserRequestMsg{Question: "Which auth method?", Options: authOptions, Response: resp})

	m = fsKey(t, m, askDown)
	m = fsKey(t, m, askEnter)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	requireUnanswered(t, resp)
	if askShown(m) == nil {
		t.Fatal("a key in flight closed the question")
	}

	advance(confirmKeyGrace)
	fsKey(t, m, askEnter)
	requireAnswer(t, resp, AskAnswer{Text: "JWT"})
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
		return askOnScreen(t, m, AskUserRequestMsg{Question: "Which auth method?", Options: authOptions, Done: done}), done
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
