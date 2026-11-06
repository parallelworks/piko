package tui

import (
	"fmt"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// surface owns the footer and takes keys; implementations are pointers, found by identity.
type surface interface {
	update(msg tea.Msg) (surfaceResult, tea.Cmd)
	view(width, maxHeight int) string
}

// surfaceResult is what a surface asks for: the host applies close and push, the root the rest.
type surfaceResult struct {
	close  bool
	push   surface
	page   string  // a pgup or pgdown the surface leaves to the transcript behind it
	intent tea.Msg // a message the root runs instead of draining the queue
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

// interrupter surfaces take ctrl+c before the root, which otherwise asks about a running turn or arms exit.
type interrupter interface {
	interrupt() (surfaceResult, tea.Cmd)
}

// clickable surfaces take the mouse at a row and column counted from their own view's top left, past the host's rule and margin.
type clickable interface {
	mouse(msg tea.MouseMsg, row int) (res surfaceResult, cmd tea.Cmd, took bool)
}

// mouseSelector surfaces defer clicks until release so a drag can select text instead of acting.
type mouseSelector interface {
	selectMouse(msg tea.MouseMsg, row int) (next tea.MouseMsg, text string)
	clearMouseSelection()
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

// edgeToEdge surfaces paint the footer's full width under the rule while they report true, keeping their own text at the margin.
type edgeToEdge interface{ edgeToEdge() bool }

// fullScreener surfaces take the whole screen, transcript and status line included.
type fullScreener interface{ fullScreen() }

// loader surfaces show a spinner line until their work lands; while one waits the root is busy.
type loader interface{ loading() bool }

// holdsSession surfaces stand for a session switch, which the root's history must not be reseeded under.
type holdsSession interface{ holdsSession() }

// liveTranscript surfaces keep the transcript following the turn under them.
type liveTranscript interface{ keepsTranscriptLive() }

// paster surfaces take a paste, which never reaches the composer behind them.
type paster interface {
	paste(text string) (surfaceResult, tea.Cmd)
}

// notesToRoot prompts belong to the root's turn wherever they show, so their notes go to its transcript.
type notesToRoot interface{ notesToRoot() }

// prompt is a surface the agent raises; its requester waits until it is answered.
type prompt interface {
	surface
	resolved() <-chan struct{}          // closes once answered elsewhere; nil when nothing else can answer it
	session() string                    // the session that asked, which takes the prompt with it when stopped
	chain() string                      // the session whose event stream it rode in on; "" when out of band
	answerKey(msg tea.KeyPressMsg) bool // a key that answers, which the key grace holds back
	cancel()                            // runs when it goes with its session, undecided
}

// promptsWaitingMsg tells the prompt on screen how many queue behind it.
type promptsWaitingMsg struct{ n int }

func waitingLine(n int) string {
	if n == 0 {
		return ""
	}
	return dimStyle.Render(fmt.Sprintf("(%d more request(s) waiting)", n)) + "\n"
}

// promptShownMsg tells a prompt which session's window it appeared in.
type promptShownMsg struct{ viewed string }

// confirmKeyGrace keeps a keystroke already in flight from answering a prompt that just appeared.
var confirmKeyGrace = 350 * time.Millisecond

// graceNow is the clock the key grace reads, so a test moves time instead of a prompt's stamp.
var graceNow = time.Now

func inKeyGrace(shownAt time.Time) bool { return graceNow().Sub(shownAt) < confirmKeyGrace }

// surfaceHost holds the open surfaces and the prompt queue, and decides which one owns the footer.
type surfaceHost struct {
	stack   []surface // replaced, never edited in place: FSModel copies share the array
	prompts []prompt  // first in, first out; replaced like stack
	shownAt time.Time // when the head prompt appeared; zero while it waits
}

// owner is the top surface, else the prompt on screen: a prompt waits behind an open surface.
func (h surfaceHost) owner() surface {
	if len(h.stack) > 0 {
		return h.stack[len(h.stack)-1]
	}
	if p := h.shownPrompt(); p != nil {
		return p
	}
	return nil
}

func (h surfaceHost) userSurface() surface {
	if len(h.stack) == 0 {
		return nil
	}
	return h.stack[len(h.stack)-1]
}

func (h surfaceHost) shownPrompt() prompt {
	if len(h.prompts) == 0 || h.shownAt.IsZero() {
		return nil
	}
	return h.prompts[0]
}

func (h surfaceHost) waitingBehind() int {
	if h.userSurface() == nil {
		return 0
	}
	return len(h.prompts)
}

func (h surfaceHost) prompting() bool { return len(h.prompts) > 0 }

func (h surfaceHost) waitingPrompt() prompt {
	if len(h.prompts) == 0 || !h.shownAt.IsZero() {
		return nil
	}
	return h.prompts[0]
}

func (h *surfaceHost) enqueue(p prompt) {
	h.prompts = append(slices.Clip(h.prompts), p)
	h.tellWaiting()
}

func (h *surfaceHost) show(now time.Time) {
	h.shownAt = now
	h.tellWaiting()
}

// dismiss removes the prompt done resolves, and reports whether it was on screen.
func (h *surfaceHost) dismiss(done <-chan struct{}) (p prompt, shown bool) {
	if done == nil {
		return nil, false
	}
	i := slices.IndexFunc(h.prompts, func(p prompt) bool { return p.resolved() == done })
	if i < 0 {
		return nil, false
	}
	p, shown = h.prompts[i], i == 0 && !h.shownAt.IsZero()
	h.removePrompt(i)
	return p, shown
}

// dismissWhere removes the prompts drop picks, in queue order.
func (h *surfaceHost) dismissWhere(drop func(prompt) bool) []prompt {
	// Swept on every update, so the common case of nothing to drop allocates nothing.
	if !slices.ContainsFunc(h.prompts, drop) {
		return nil
	}
	shown := h.shownPrompt() != nil && drop(h.prompts[0])
	var gone []prompt
	kept := make([]prompt, 0, len(h.prompts))
	for _, p := range h.prompts {
		if drop(p) {
			gone = append(gone, p)
			continue
		}
		kept = append(kept, p)
	}
	h.prompts = kept
	if shown {
		h.shownAt = time.Time{}
	}
	h.tellWaiting()
	return gone
}

func (h *surfaceHost) removePrompt(i int) {
	h.prompts = slices.Delete(slices.Clone(h.prompts), i, i+1)
	if i == 0 {
		h.shownAt = time.Time{}
	}
	h.tellWaiting()
}

func (h *surfaceHost) tellWaiting() {
	if len(h.prompts) > 0 {
		h.prompts[0].update(promptsWaitingMsg{n: len(h.prompts) - 1})
	}
}

func (h surfaceHost) inGrace() bool {
	return !h.shownAt.IsZero() && inKeyGrace(h.shownAt)
}

func (h *surfaceHost) open(s surface) {
	stack := slices.Clone(h.stack)
	if i := slices.IndexFunc(stack, func(o surface) bool { return sameID(o, s) }); i >= 0 {
		s = stack[i]
		stack = slices.Delete(stack, i, i+1)
	}
	h.stack = append(stack, s)
}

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

func (h surfaceHost) opened(id string) bool {
	return slices.ContainsFunc(h.stack, func(s surface) bool {
		i, ok := s.(identified)
		return ok && i.id() == id
	})
}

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

// budget leaves room above a surface, but only one line above prompts and the worktree exit dialog.
func (h surfaceHost) budget(height int) int {
	switch h.owner().(type) {
	case prompt, *worktreeExitSurface:
		return max(3, height-2)
	}
	return max(3, height-7)
}

func (h *surfaceHost) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	s := h.owner()
	if p, ok := s.(prompt); ok && h.inGrace() {
		if k, ok := msg.(tea.KeyPressMsg); ok && p.answerKey(k) {
			return surfaceResult{}, nil
		}
	}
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
	// A click or hover aimed at what the prompt just covered would answer it, or move the row Enter takes.
	if _, wheel := msg.(tea.MouseWheelMsg); !wheel && h.inGrace() {
		if _, ok := s.(prompt); ok {
			return surfaceResult{}, nil, true
		}
	}
	res, cmd, took := c.mouse(msg, row)
	h.apply(s, res)
	return res, cmd, took
}

// paste gives a paste to an owner that takes text, and reports whether one did.
func (h *surfaceHost) paste(text string) (surfaceResult, tea.Cmd, bool) {
	s := h.owner()
	p, ok := s.(paster)
	if !ok {
		return surfaceResult{}, nil, false
	}
	res, cmd := p.paste(text)
	h.apply(s, res)
	return res, cmd, true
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
	for _, p := range h.prompts {
		res, cmd := p.update(msg)
		h.apply(p, res)
		cmds = append(cmds, cmd)
	}
	return tea.Batch(cmds...)
}

func (h *surfaceHost) apply(s surface, res surfaceResult) {
	if res.close {
		if i := slices.IndexFunc(h.prompts, func(p prompt) bool { return p == s }); i >= 0 {
			h.removePrompt(i)
		} else {
			h.stack = slices.DeleteFunc(slices.Clone(h.stack), func(o surface) bool { return o == s })
			notifyClosed(s)
		}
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
