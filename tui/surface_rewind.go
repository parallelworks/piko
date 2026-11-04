package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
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

func (r *rewindSurface) actions() []struct {
	label string
	mode  RewindMode
} {
	if r.selected != nil && r.selected.Summarized {
		return []struct {
			label string
			mode  RewindMode
		}{{"Restore code", RewindCode}}
	}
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
	b.WriteString("\n")
	if r.selected == nil {
		b.WriteString(panelTitleStyle.Render("Rewind to an earlier prompt") + "\n\n")
		if len(r.checkpoints) == 0 {
			b.WriteString(dimStyle.Render("No earlier prompts to rewind to"))
			return b.String()
		}
		start := max(0, r.cursor-maxHeight+5)
		end := min(len(r.checkpoints), start+max(maxHeight-4, 1))
		for i := start; i < end; i++ {
			prompt := strings.Join(strings.Fields(r.checkpoints[i].Prompt), " ")
			b.WriteString(listRow(textutil.Clip(prompt, max(width-6, 10)), i == r.cursor) + "\n")
		}
		b.WriteString(dimStyle.Render("↑/↓ choose · enter continue · esc cancel"))
		return b.String()
	}
	b.WriteString(panelTitleStyle.Render("Rewind options") + "\n")
	b.WriteString(dimStyle.Render(textutil.Clip(strings.Join(strings.Fields(r.selected.Prompt), " "), max(width-4, 10))) + "\n")
	if r.selected.Summarized {
		b.WriteString(dimStyle.Render("The conversation from here was compacted, so only its code can be restored.") + "\n")
	}
	b.WriteString("\n")
	for i, action := range r.actions() {
		b.WriteString(listRow(action.label, i == r.action) + "\n")
	}
	b.WriteString(dimStyle.Render("↑/↓ choose · enter restore · esc back"))
	return b.String()
}
