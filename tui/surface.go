package tui

import (
	"slices"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// surface owns the footer and takes keys; implementations are pointers, found by identity.
type surface interface {
	update(msg tea.Msg) (surfaceResult, tea.Cmd)
	view(width, maxHeight int) string
	bindings() []key.Binding
}

// surfaceResult is what a surface asks for: the host applies close and push, the root the rest.
type surfaceResult struct {
	close  bool
	push   surface
	page   string  // a pgup or pgdown the surface leaves to the transcript behind it
	intent tea.Msg // applied by the root in place of handing input back
}

// noticeMsg is an intent for a transcript notice, which the root adds behind the surface.
type noticeMsg struct {
	text  string
	style lipgloss.Style
}

// settingMsg announces a model, effort or allocation pick, which waits out a running turn.
type settingMsg struct{ text string }

// identified surfaces come to the front when opened again instead of stacking twice.
type identified interface{ id() string }

// interrupter surfaces take ctrl+c before the root, which otherwise stops the turn or arms exit.
type interrupter interface {
	interrupt() (surfaceResult, tea.Cmd)
}

// clickable surfaces take the mouse at a row counted from the footer's top.
type clickable interface {
	mouse(msg tea.MouseMsg, row int) (res surfaceResult, cmd tea.Cmd, took bool)
}

// statusPainter surfaces restyle the status line drawn under them.
type statusPainter interface {
	paintStatus(line string, width int) string
}

// closer surfaces release what they hold, such as a feed, when they leave the stack.
type closer interface{ closed() }

func notifyClosed(s surface) {
	if c, ok := s.(closer); ok {
		c.closed()
	}
}

// fullScreener surfaces take the whole screen, transcript and status line included.
type fullScreener interface{ fullScreen() }

// loader surfaces show a spinner line until their work lands; while one waits the root is busy.
type loader interface{ loading() bool }

// holdsSession surfaces stand for a session switch, which the root's history must not be reseeded under.
type holdsSession interface{ holdsSession() }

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

// remove closes the open surface with this id, if any.
func (h *surfaceHost) remove(id string) {
	h.stack = slices.DeleteFunc(slices.Clone(h.stack), func(s surface) bool {
		i, ok := s.(identified)
		if ok && i.id() == id {
			notifyClosed(s)
			return true
		}
		return false
	})
}

func (h surfaceHost) isOpen(s surface) bool { return slices.Contains(h.stack, s) }

// close removes s and reports whether it was open, so a result for a closed surface is dropped.
func (h *surfaceHost) close(s surface) bool {
	if !h.isOpen(s) {
		return false
	}
	h.apply(s, surfaceResult{close: true})
	return true
}

func (h surfaceHost) holdingSession() bool {
	return slices.ContainsFunc(h.stack, func(s surface) bool {
		_, ok := s.(holdsSession)
		return ok
	})
}

func (h surfaceHost) loading() bool {
	return slices.ContainsFunc(h.stack, func(s surface) bool {
		l, ok := s.(loader)
		return ok && l.loading()
	})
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

func (h *surfaceHost) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	s := h.owner()
	c, ok := s.(clickable)
	if !ok {
		return surfaceResult{}, nil, false
	}
	res, cmd, took := c.mouse(msg, row)
	h.apply(s, res)
	return res, cmd, took
}

func (h *surfaceHost) interrupt() (surfaceResult, tea.Cmd, bool) {
	s := h.owner()
	i, ok := s.(interrupter)
	if !ok {
		return surfaceResult{}, nil, false
	}
	res, cmd := i.interrupt()
	h.apply(s, res)
	return res, cmd, true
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
		notifyClosed(s)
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

// footerState is the prompt that holds the footer, or stateReady when none does.
func (m FSModel) footerState() agentState {
	return m.state
}

// footerFree reports that no prompt holds the footer; a surface still may.
func (m FSModel) footerFree() bool { return m.footerState() == stateReady }
