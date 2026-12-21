package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func askSelectionFS(t *testing.T, clicks bool, width int, questions ...AskQuestion) (FSModel, chan AskAnswer) {
	t.Helper()
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mouseClicks: clicks}}), width, 40)
	m = beginTurn(t, m, "apply the fix")
	resp := make(chan AskAnswer, 1)
	return askOnScreen(t, m, AskUserRequestMsg{Questions: questions, Response: resp}), resp
}

func askTextCell(t *testing.T, m FSModel, text string) cell {
	t.Helper()
	y := screenLineWith(t, m, text)
	line := strings.Split(ansi.Strip(m.View().Content), "\n")[y]
	return cell{row: y, col: ansi.StringWidth(line[:strings.Index(line, text)])}
}

func dragAskText(t *testing.T, m FSModel, start, end cell) (FSModel, tea.Cmd) {
	t.Helper()
	next, _ := m.Update(tea.MouseClickMsg{X: start.col, Y: start.row, Button: tea.MouseLeft})
	next, _ = next.(FSModel).Update(tea.MouseMotionMsg{X: end.col, Y: end.row, Button: tea.MouseLeft})
	m = next.(FSModel)
	if !strings.Contains(m.View().Content, reverseOn) {
		t.Fatal("question text is not highlighted during the drag")
	}
	next, cmd := m.Update(tea.MouseReleaseMsg{X: end.col, Y: end.row, Button: tea.MouseLeft})
	return next.(FSModel), cmd
}

func TestAskSelectionCopiesPromptText(t *testing.T) {
	question := AskQuestion{Header: "Safe checkout 安全检出", Question: "Where should I apply the lint fix?", Options: []AskOption{
		{Label: "Isolated worktree (Recommended)", Description: "Leave the feature branch untouched in a separate worktree."},
		{Label: "Switch to PR branch", Description: "Apply and push the fix here."},
	}}
	for _, test := range []struct {
		name     string
		text     string
		width    int
		question AskQuestion
	}{
		{"header", "Safe checkout", 100, question},
		{"unicode header", "安全检出", 100, question},
		{"question", "Where should I apply", 100, question},
		{"option", "Isolated worktree", 100, question},
		{"description", "feature branch untouched", 100, question},
		{"wrapped description", "separate worktree.", 44, question},
		{"preview", "charts", 100, previewQuestion()},
		{"stacked preview", "charts", 50, previewQuestion()},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, clicks := range []bool{true, false} {
				copied := stubClipboard(t)
				m, resp := askSelectionFS(t, clicks, test.width, test.question)
				start := askTextCell(t, m, test.text)
				end := cell{row: start.row, col: start.col + ansi.StringWidth(test.text)}
				m, cmd := dragAskText(t, m, start, end)
				requireUnanswered(t, resp)
				if cmd == nil {
					t.Fatal("release produced no copy command")
				}
				next, _ := m.Update(msgFrom[clipboardCopyMsg](t, cmd))
				m = next.(FSModel)
				if !slices.Equal(*copied, []string{test.text}) {
					t.Fatalf("copied %q, want %q (mouse clicks %v)", *copied, test.text, clicks)
				}
				if !strings.Contains(m.View().Content, reverseOn) {
					t.Fatal("selection highlight disappeared after copying")
				}
				if askShown(m).questions[0].picker.cursor != 0 {
					t.Fatal("drag moved the option cursor")
				}
			}
		})
	}
}

func TestAskSelectionCopiesBackwardsAcrossLines(t *testing.T) {
	copied := stubClipboard(t)
	q := AskQuestion{Question: "Pick a branch", Options: []AskOption{{Label: "First", Description: "Keep this branch"}, {Label: "Second", Description: "Use another checkout"}}}
	m, resp := askSelectionFS(t, true, 80, q)
	start := askTextCell(t, m, "Second")
	end := askTextCell(t, m, "Use another checkout")
	end.col += len("Use another checkout")
	_, cmd := dragAskText(t, m, end, start)
	if cmd == nil {
		t.Fatal("release produced no copy command")
	}
	msgFrom[clipboardCopyMsg](t, cmd)
	requireUnanswered(t, resp)
	if !slices.Equal(*copied, []string{"Second\n     Use another checkout"}) {
		t.Fatalf("copied %q", *copied)
	}
}

func TestAskSelectionDoubleAndTripleClick(t *testing.T) {
	fakeClickClock(t)
	copied := stubClipboard(t)
	m, resp := askSelectionFS(t, true, 80, AskQuestion{Header: "Safe checkout", Question: "Where?"})
	at := askTextCell(t, m, "checkout")
	for click := range 3 {
		next, _ := m.Update(tea.MouseClickMsg{X: at.col, Y: at.row, Button: tea.MouseLeft})
		next, cmd := next.(FSModel).Update(tea.MouseReleaseMsg{X: at.col, Y: at.row, Button: tea.MouseLeft})
		m = next.(FSModel)
		if click == 0 {
			if cmd != nil {
				t.Fatal("a bare header click copied text")
			}
		} else {
			if cmd == nil {
				t.Fatal("repeated click produced no copy command")
			}
			msgFrom[clipboardCopyMsg](t, cmd)
		}
	}
	requireUnanswered(t, resp)
	if !slices.Equal(*copied, []string{"checkout", "Safe checkout"}) {
		t.Fatalf("copied %q", *copied)
	}
}

func TestAskSelectionDefersOptionUntilRelease(t *testing.T) {
	for _, clicks := range []bool{true, false} {
		m, _, resp := askFS(t, authOptions)
		m.mouseClicks = clicks
		at := askTextCell(t, m, "JWT")
		next, _ := m.Update(tea.MouseClickMsg{X: at.col, Y: at.row, Button: tea.MouseLeft})
		m = next.(FSModel)
		requireUnanswered(t, resp)
		m.Update(tea.MouseReleaseMsg{X: at.col, Y: at.row, Button: tea.MouseLeft})
		if clicks {
			requireAnswer(t, resp, askPicked("Which auth method?", "JWT"))
		} else {
			requireUnanswered(t, resp)
			if askShown(m).questions[0].picker.cursor != 0 {
				t.Fatal("clicks-off selection activated an option")
			}
		}
	}
}

func TestAskSelectionCancelsPendingClickWhenLayoutChanges(t *testing.T) {
	for _, change := range []string{"resize", "page", "covered", "queued request"} {
		t.Run(change, func(t *testing.T) {
			m, resp := askSelectionFS(t, true, 100, previewQuestion(), previewQuestion())
			at := askTextCell(t, m, "Sidebar")
			next, _ := m.Update(tea.MouseClickMsg{X: at.col, Y: at.row, Button: tea.MouseLeft})
			m = next.(FSModel)
			switch change {
			case "resize":
				m = sizedFS(t, m, 50, 40)
			case "page":
				m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
			case "covered":
				next, _ = m.Update(openTasksMsg{})
				m = fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: tea.KeyEscape})
			case "queued request":
				next, _ = m.Update(ConfirmRequestMsg{Command: "go test ./...", Session: rootSessionID, Result: make(chan ConfirmResult, 1)})
				m = next.(FSModel)
			}
			next, cmd := m.Update(tea.MouseReleaseMsg{X: at.col, Y: at.row, Button: tea.MouseLeft})
			m = next.(FSModel)
			if cmd != nil || askShown(m).selection.sel.dragging || strings.Contains(m.View().Content, reverseOn) {
				t.Fatal("layout change left a pending selection or copied text")
			}
			requireUnanswered(t, resp)
			if askShown(m).active != 0 && change != "page" {
				t.Fatal("release activated an option after the layout changed")
			}
		})
	}
}
