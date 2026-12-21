package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// beginTurn submits prompt in the viewed window and delivers the turn's start, as the runtime would.
func beginTurn(t *testing.T, m FSModel, prompt string) FSModel {
	t.Helper()
	m.composer.textarea.SetValue(prompt)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	return deliverStart(t, next.(FSModel), cmd)
}

// deliverStart runs cmd and delivers the turn start it produces, failing if it starts none.
func deliverStart(t *testing.T, m FSModel, cmd tea.Cmd) FSModel {
	t.Helper()
	for _, msg := range collectCmdMsgs(cmd) {
		if started, ok := msg.(agentStartedMsg); ok {
			next, _ := m.Update(started)
			return next.(FSModel)
		}
	}
	t.Fatal("no turn started")
	return m
}

// answerFS pastes text into the prompt row under the cursor and submits it.
func answerFS(t *testing.T, m FSModel, text string) FSModel {
	t.Helper()
	next, _ := m.Update(tea.PasteMsg{Content: text})
	return fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: tea.KeyEnter})
}

// holdGrace turns the prompt key grace on with its clock stopped, and returns a way to move the clock.
func holdGrace(t *testing.T) (advance func(time.Duration)) {
	t.Helper()
	now := time.Now()
	confirmKeyGrace, graceNow = 350*time.Millisecond, func() time.Time { return now }
	t.Cleanup(func() { confirmKeyGrace, graceNow = 0, time.Now })
	return func(d time.Duration) { now = now.Add(d) }
}

// footerText renders the footer now, not the frame cached at the last Update.
func footerText(m FSModel) string {
	f, _ := m.footerView()
	return ansi.Strip(f)
}

// statusRow is the key hint on screen: at the right of the mode row under the input box when one is drawn, else the status line's left.
func statusRow(m FSModel) string {
	rows := strings.Split(footerText(m), "\n")
	last := len(rows) - 1
	for i := last - 1; m.hintRowAbove() && i > 0; i-- {
		if strings.HasPrefix(rows[i-1], "─") {
			parts := strings.Split(strings.TrimSpace(rows[i]), "  ")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	hint, _, _ := strings.Cut(strings.TrimSpace(rows[last]), "  ")
	return hint
}

// promptField is the value the permission prompt on screen shows for label, "" when none is up.
func promptField(m FSModel, label string) string {
	f := footerText(m)
	if !strings.Contains(f, confirmTitle) {
		return ""
	}
	for row := range strings.SplitSeq(f, "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(row), label+" "); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// waitingRequests is how many requests the prompt on screen says are queued behind it.
func waitingRequests(m FSModel) int {
	for row := range strings.SplitSeq(footerText(m), "\n") {
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(row), "(%d more request(s) waiting)", &n); err == nil {
			return n
		}
	}
	return 0
}

func requireConfirm(t *testing.T, m FSModel, command string) {
	t.Helper()
	var got string
	for _, field := range []string{"Command", "Code", "Path", "Call"} {
		if got = promptField(m, field); got != "" {
			break
		}
	}
	if got != command {
		t.Fatalf("permission prompt on screen is for %q, want %q; footer:\n%s", got, command, footerText(m))
	}
}

// requireWorking fails unless the viewed window's own turn runs with nothing over it; enter queues behind a working delegated child instead.
func requireWorking(t *testing.T, m FSModel) {
	t.Helper()
	if s := m.host.owner(); s != nil || m.cur().phase() != phaseTurn || m.cur().command != nil {
		t.Fatalf("surface %T on screen, turn phase %d, command running %t; want none and the viewed window's own turn running", s, m.cur().phase(), m.cur().command != nil)
	}
}

// requireIdle fails unless the viewed window shows an empty, idle composer.
func requireIdle(t *testing.T, m FSModel) {
	t.Helper()
	if row := statusRow(m); !strings.HasPrefix(row, shortcutHint) {
		t.Fatalf("status line = %q, want the idle composer's %q; footer:\n%s", row, shortcutHint, footerText(m))
	}
}
