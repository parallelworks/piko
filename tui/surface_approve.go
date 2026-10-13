package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
)

type approveIntentMsg struct{ denial ReviewDenial }

type approveResultMsg struct{ err error }

// approveSurface lists recent auto-review denials for /approve.
type approveSurface struct {
	denials []ReviewDenial
	cursor  int
}

func newApproveSurface(denials []ReviewDenial) *approveSurface {
	return &approveSurface{denials: denials}
}

func (*approveSurface) id() string { return "approve" }

func (s *approveSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return surfaceResult{}, nil
	}
	switch {
	case key.Matches(keyMsg, rewindKeys.cancel):
		return surfaceResult{close: true}, nil
	case key.Matches(keyMsg, rewindKeys.up):
		s.cursor = max(s.cursor-1, 0)
	case key.Matches(keyMsg, rewindKeys.down):
		s.cursor = min(s.cursor+1, len(s.denials)-1)
	case key.Matches(keyMsg, rewindKeys.confirm):
		return surfaceResult{close: true, intent: approveIntentMsg{denial: s.denials[s.cursor]}}, nil
	}
	return surfaceResult{}, nil
}

func (s *approveSurface) view(width, maxHeight int) string {
	var b strings.Builder
	b.WriteString(panelRule(width) + "\n")
	b.WriteString(lipgloss.NewStyle().Bold(true).Render("Auto-review Denials") + "\n")
	b.WriteString(dimStyle.Render("Select a denied action to approve.") + "\n\n")
	actionWidth := max(min(40, width/2-4), 10)
	rationaleWidth := max(width-actionWidth-6, 10)
	b.WriteString(dimStyle.Render("  "+padRight("Action", actionWidth)+"  Rationale") + "\n")
	start := max(0, s.cursor-maxHeight+6)
	end := min(len(s.denials), start+max(maxHeight-5, 1))
	for i := start; i < end; i++ {
		marker := "  "
		style := lipgloss.NewStyle()
		if i == s.cursor {
			marker = pickerPointer
			style = lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Bold(true)
		}
		d := s.denials[i]
		action := padRight(textutil.Clip(strings.Join(strings.Fields(sanitizeLabel(d.Action)), " "), actionWidth), actionWidth)
		b.WriteString(marker + style.Render(action) + "  " + dimStyle.Render(textutil.Clip(sanitizeLabel(d.Rationale), rationaleWidth)) + "\n")
	}
	b.WriteString(dimStyle.Render("enter select · esc back"))
	return b.String()
}
