package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
)

type approveIntentMsg struct{ denial ReviewDenial }

type approveResultMsg struct{ err error }

// denialList is the auto-reviewer's recent denials under a cursor.
type denialList struct {
	denials []ReviewDenial
	cursor  int
}

func (l *denialList) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return surfaceResult{}, nil
	}
	switch {
	case key.Matches(k, rewindKeys.cancel):
		return surfaceResult{close: true}, nil
	case len(l.denials) == 0:
	case key.Matches(k, rewindKeys.up):
		l.cursor = max(l.cursor-1, 0)
	case key.Matches(k, rewindKeys.down):
		l.cursor = min(l.cursor+1, len(l.denials)-1)
	case key.Matches(k, rewindKeys.confirm):
		return surfaceResult{close: true, intent: approveIntentMsg{denial: l.denials[l.cursor]}}, nil
	}
	return surfaceResult{}, nil
}

func (l *denialList) view(width, rows int) string {
	actionWidth := max(min(40, width/2-4), 10)
	rationaleWidth := width - actionWidth - 6
	header := "  " + padRight("Action", actionWidth) + "  Rationale"
	// Too narrow for both columns, the list shows the actions alone.
	if rationaleWidth < 10 {
		actionWidth, rationaleWidth, header = max(width-4, 1), 0, "  Action"
	}
	var b strings.Builder
	b.WriteString(truncateLine(dimStyle.Render("Select a denied action to approve."), width) + "\n\n")
	b.WriteString(dimStyle.Render(header) + "\n")
	rows = max(rows, 1)
	start := max(0, l.cursor-rows+1)
	end := min(len(l.denials), start+rows)
	for i := start; i < end; i++ {
		d := l.denials[i]
		action, rationale := textutil.Clip(strings.Join(strings.Fields(sanitizeLabel(d.Action)), " "), actionWidth), ""
		if rationaleWidth > 0 {
			action = padRight(action, actionWidth)
			rationale = "  " + dimStyle.Render(textutil.Clip(sanitizeLabel(d.Rationale), rationaleWidth))
		}
		b.WriteString(listRow(action, i == l.cursor) + rationale + "\n")
	}
	return b.String()
}

// approveSurface lists recent auto-review denials for /approve.
type approveSurface struct{ denialList }

func newApproveSurface(denials []ReviewDenial) *approveSurface {
	return &approveSurface{denials: denials}
}

func (*approveSurface) id() string { return "approve" }

func (s *approveSurface) view(width, maxHeight int) string {
	return "\n" + panelTitleStyle.Render("Auto-review Denials") + "\n" +
		s.denialList.view(width, maxHeight-6) +
		dimStyle.Render("enter select · esc back")
}

type deniedTab struct {
	denialList
	away bool // a child's window, which can't approve the main session's denials
}

func (*deniedTab) title() string { return "Recently denied" }

func (t *deniedTab) hint() string {
	if len(t.denials) == 0 {
		return "esc close"
	}
	return "↑/↓ move · enter approve · esc close"
}

func (t *deniedTab) body(width, height int) string {
	switch {
	case t.away:
		return dimStyle.Render("Recent denials are only available from the main session.")
	case len(t.denials) == 0:
		return dimStyle.Render("No recent denials. Actions the auto-reviewer denies appear here.")
	}
	return t.denialList.view(width, height-3)
}
