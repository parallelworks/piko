package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
)

type rewindIntentMsg struct {
	checkpoint RewindCheckpoint
	mode       RewindMode
}

type rewindResultMsg struct {
	from   *spinnerSurface
	result RewindResult
	err    error
}

type rewindSurface struct {
	checkpoints []RewindCheckpoint
	cursor      int
	selected    *RewindCheckpoint
	action      int
}

var rewindKeys = struct {
	up, down, confirm, cancel key.Binding
}{
	up:      key.NewBinding(key.WithKeys("up", "k")),
	down:    key.NewBinding(key.WithKeys("down", "j")),
	confirm: key.NewBinding(key.WithKeys("enter")),
	cancel:  key.NewBinding(key.WithKeys("esc")),
}

func newRewindSurface(checkpoints []RewindCheckpoint) *rewindSurface {
	return &rewindSurface{checkpoints: checkpoints}
}

func (*rewindSurface) id() string { return "rewind" }
func (*rewindSurface) bindings() []key.Binding {
	return []key.Binding{rewindKeys.up, rewindKeys.down, rewindKeys.confirm, rewindKeys.cancel}
}

func (r *rewindSurface) actions() []struct {
	label string
	mode  RewindMode
} {
	actions := []struct {
		label string
		mode  RewindMode
	}{{"Restore conversation", RewindConversation}}
	if r.selected != nil && r.selected.HasChanges {
		actions = append([]struct {
			label string
			mode  RewindMode
		}{{"Restore code and conversation", RewindCodeAndConversation}}, actions...)
		actions = append(actions, struct {
			label string
			mode  RewindMode
		}{"Restore code", RewindCode})
	}
	return actions
}

func (r *rewindSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return surfaceResult{}, nil
	}
	if key.Matches(keyMsg, rewindKeys.cancel) {
		if r.selected != nil {
			r.selected = nil
			r.action = 0
			return surfaceResult{}, nil
		}
		return surfaceResult{close: true}, nil
	}
	count := len(r.checkpoints)
	if r.selected != nil {
		count = len(r.actions())
	}
	if count == 0 {
		return surfaceResult{}, nil
	}
	switch {
	case key.Matches(keyMsg, rewindKeys.up):
		if r.selected == nil {
			r.cursor = max(r.cursor-1, 0)
		} else {
			r.action = max(r.action-1, 0)
		}
	case key.Matches(keyMsg, rewindKeys.down):
		if r.selected == nil {
			r.cursor = min(r.cursor+1, count-1)
		} else {
			r.action = min(r.action+1, count-1)
		}
	case key.Matches(keyMsg, rewindKeys.confirm):
		if r.selected == nil {
			cp := r.checkpoints[r.cursor]
			r.selected = &cp
			return surfaceResult{}, nil
		}
		action := r.actions()[r.action]
		return surfaceResult{close: true, intent: rewindIntentMsg{checkpoint: *r.selected, mode: action.mode}}, nil
	}
	return surfaceResult{}, nil
}

func (r *rewindSurface) view(width, maxHeight int) string {
	var b strings.Builder
	b.WriteString(panelRule(width) + "\n")
	if r.selected == nil {
		b.WriteString("Rewind to an earlier prompt\n\n")
		if len(r.checkpoints) == 0 {
			b.WriteString(dimStyle.Render("  No checkpoints yet"))
			return b.String()
		}
		start := max(0, r.cursor-maxHeight+4)
		end := min(len(r.checkpoints), start+max(maxHeight-3, 1))
		for i := start; i < end; i++ {
			marker := "  "
			style := lipgloss.NewStyle()
			if i == r.cursor {
				marker = pickerPointer
				style = lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Bold(true)
			}
			prompt := strings.Join(strings.Fields(r.checkpoints[i].Prompt), " ")
			b.WriteString(marker + style.Render(textutil.Clip(prompt, max(width-6, 10))) + "\n")
		}
		b.WriteString(dimStyle.Render("↑/↓ choose · enter continue · esc cancel"))
		return b.String()
	}
	b.WriteString("Rewind options\n")
	b.WriteString(dimStyle.Render(textutil.Clip(strings.Join(strings.Fields(r.selected.Prompt), " "), max(width-4, 10))) + "\n\n")
	for i, action := range r.actions() {
		marker := "  "
		style := lipgloss.NewStyle()
		if i == r.action {
			marker = pickerPointer
			style = lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Bold(true)
		}
		fmt.Fprintf(&b, "%s%s\n", marker, style.Render(action.label))
	}
	b.WriteString(dimStyle.Render("↑/↓ choose · enter restore · esc back"))
	return b.String()
}
