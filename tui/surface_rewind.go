package tui

import (
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/piko/internal/textutil"
)

type rewindIntentMsg struct {
	checkpoint RewindCheckpoint
	mode       RewindMode
}

type rewindResultMsg struct {
	from     *spinnerSurface
	timeline bool
	gen      int
	result   RewindResult
	err      error
}

func (m FSModel) canUndoRewind() bool {
	return m.rewindUndo != nil && m.active == 0 && m.composerFocused() && !m.composer.shell && !m.cur().working() && !m.archived
}

func (m *FSModel) forgetRewind() {
	m.rewindUndo = nil
	// A peer can change history while this window still awaits the rewind response.
	m.rewindGen++
}

type rewindSurface struct {
	checkpoints []RewindCheckpoint
	firstSaved  int
	cursor      int
	selected    *RewindCheckpoint
	action      int
}

var rewindKeys = struct {
	up, down, jump, confirm, cancel key.Binding
}{
	up:      key.NewBinding(key.WithKeys("up", "k")),
	down:    key.NewBinding(key.WithKeys("down", "j")),
	jump:    key.NewBinding(key.WithKeys("tab", "shift+tab")),
	confirm: key.NewBinding(key.WithKeys("enter")),
	cancel:  key.NewBinding(key.WithKeys("esc")),
}

func newRewindSurface(checkpoints []RewindCheckpoint) *rewindSurface {
	firstSaved := slices.IndexFunc(checkpoints, func(cp RewindCheckpoint) bool { return cp.Timeline })
	return &rewindSurface{checkpoints: checkpoints, firstSaved: firstSaved}
}

func (*rewindSurface) id() string { return "rewind" }

type rewindAction struct {
	label string
	mode  RewindMode
}

func timelineMode(files bool) RewindMode {
	if files {
		return RewindCodeAndConversation
	}
	return RewindConversation
}

func (r *rewindSurface) actions() []rewindAction {
	cp := r.selected
	if cp.Timeline {
		label := "Switch timeline (conversation only)"
		if cp.HasChanges {
			label = "Switch timeline (code and conversation)"
		}
		return []rewindAction{{label, timelineMode(cp.HasChanges)}}
	}
	code := rewindAction{"Restore code", RewindCode}
	conversation := rewindAction{"Restore conversation", RewindConversation}
	switch {
	case cp.Summarized:
		return []rewindAction{code}
	case cp.HasChanges:
		return []rewindAction{{"Restore code and conversation", RewindCodeAndConversation}, conversation, code}
	default:
		return []rewindAction{conversation}
	}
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
	case key.Matches(keyMsg, rewindKeys.jump) && r.selected == nil && r.firstSaved > 0:
		if r.cursor < r.firstSaved {
			r.cursor = r.firstSaved
		} else {
			r.cursor = 0
		}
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

func rewindLabel(cp RewindCheckpoint, width int) string {
	prompt := strings.Join(strings.Fields(sanitizeLabel(cp.Prompt)), " ")
	if cp.Timeline {
		if prompt == "" {
			prompt = "Empty conversation"
		}
		if !cp.CreatedAt.IsZero() && width >= 42 {
			prompt = cp.CreatedAt.Local().Format("Jan 2 15:04") + " · " + prompt
		}
		prompt = "Saved · " + prompt
	}
	return textutil.Clip(prompt, max(width, 1))
}

func (r *rewindSurface) view(width, maxHeight int) string {
	var b strings.Builder
	b.WriteString("\n")
	if r.selected == nil {
		title := panelTitleStyle.Render("Rewind")
		if r.firstSaved > 0 {
			jump := "tab to saved timelines"
			if r.cursor >= r.firstSaved {
				jump = "tab to earlier prompts"
			}
			title += dimStyle.Render("  " + jump)
		}
		b.WriteString(truncateLine(title, width) + "\n\n")
		if len(r.checkpoints) == 0 {
			b.WriteString(dimStyle.Render("No earlier prompts or saved timelines"))
			return b.String()
		}
		rows := max(maxHeight-4, 1)
		start := max(0, r.cursor-rows+1)
		end := min(len(r.checkpoints), start+rows)
		for i := start; i < end; i++ {
			b.WriteString(listRow(rewindLabel(r.checkpoints[i], width-4), i == r.cursor) + "\n")
		}
		b.WriteString(truncateLine(dimStyle.Render("↑/↓ choose · enter continue · esc cancel"), width))
		return b.String()
	}
	title, hint := "Rewind options", "↑/↓ choose · enter restore · esc back"
	if r.selected.Timeline {
		title, hint = "Saved timeline", "enter switch · esc back"
	}
	b.WriteString(panelTitleStyle.Render(title) + "\n")
	b.WriteString(dimStyle.Render(rewindLabel(*r.selected, width-4)) + "\n")
	if r.selected.Summarized && !r.selected.Timeline {
		b.WriteString(dimStyle.Render("The conversation from here was compacted, so only its code can be restored.") + "\n")
	}
	b.WriteString("\n")
	for i, action := range r.actions() {
		b.WriteString(listRow(action.label, i == r.action) + "\n")
	}
	b.WriteString(truncateLine(dimStyle.Render(hint), width))
	return b.String()
}
