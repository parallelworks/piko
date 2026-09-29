package tui

import (
	"slices"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// surface owns the footer and takes keys; implementations are pointers, found by identity.
type surface interface {
	update(msg tea.Msg) (surfaceResult, tea.Cmd)
	view(width, maxHeight int) string
	bindings() []key.Binding
}

// surfaceResult is what a surface asks for: the host applies close and push, the root page.
type surfaceResult struct {
	close bool
	push  surface
	page  string // a pgup or pgdown the surface leaves to the transcript behind it
}

// identified surfaces come to the front when opened again instead of stacking twice.
type identified interface{ id() string }

// surfaceHost holds the open surfaces and decides which one owns the footer.
type surfaceHost struct {
	stack []surface // replaced, never edited in place: FSModel copies share the array
}

func (h surfaceHost) owner() surface {
	if len(h.stack) == 0 {
		return nil
	}
	return h.stack[len(h.stack)-1]
}

func (h *surfaceHost) open(s surface) {
	stack := slices.Clone(h.stack)
	if i := slices.IndexFunc(stack, func(o surface) bool { return sameID(o, s) }); i >= 0 {
		s = stack[i]
		stack = slices.Delete(stack, i, i+1)
	}
	h.stack = append(stack, s)
}

// budget is the body height every surface gets, leaving the transcript room above.
func (h surfaceHost) budget(height int) int {
	return max(3, height-7)
}

func (h *surfaceHost) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	s := h.owner()
	res, cmd := s.update(msg)
	h.apply(s, res)
	return res, cmd
}

func (h *surfaceHost) broadcast(msg tea.Msg) tea.Cmd {
	var cmds []tea.Cmd
	for _, s := range h.stack {
		res, cmd := s.update(msg)
		h.apply(s, res)
		cmds = append(cmds, cmd)
	}
	return tea.Batch(cmds...)
}

func (h *surfaceHost) apply(s surface, res surfaceResult) {
	if res.close {
		h.stack = slices.DeleteFunc(slices.Clone(h.stack), func(o surface) bool { return o == s })
	}
	if res.push != nil {
		h.open(res.push)
	}
}

func sameID(a, b surface) bool {
	ai, ok := a.(identified)
	if !ok {
		return false
	}
	bi, ok := b.(identified)
	return ok && ai.id() == bi.id()
}

// footerState is the legacy agentState of the footer's owner, which the derived checks read.
func (m FSModel) footerState() agentState {
	return m.state
}
