package tui

import (
	"context"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

const (
	// A recap is written this long after the main conversation's last turn, or this long after the terminal loses focus when that comes later.
	recapAfterTurn = 2 * time.Minute
	recapAfterBlur = 2 * time.Second
	// The first recaps a window draws say how to turn them off.
	recapHinted = 3
	recapHint   = " (disable recaps in /settings)"
)

// awayRecap has the session recapped while the terminal is out of focus, so the recap is waiting when the user comes back.
type awayRecap struct {
	// enabled is the setting; focus is reported only while it's on.
	enabled   bool
	blurred   bool
	blurredAt time.Time
	// turnEndedAt is when the last main turn this window saw ended; none yet means nothing to recap.
	turnEndedAt time.Time
	// gen invalidates an armed timer once a later blur or turn arms another.
	gen int
	// Recaps are asked for in requests, which turning recaps off ends and coming back doesn't: one being written is already paid for, so it still lands.
	requests context.Context
	stop     context.CancelFunc
	drawn    int
}

type recapDueMsg struct{ gen int }

func (r *awayRecap) turnEnded(now time.Time) tea.Cmd {
	r.turnEndedAt = now
	return r.arm(now)
}

func (r *awayRecap) blur(now time.Time) tea.Cmd {
	r.blurred, r.blurredAt = true, now
	return r.arm(now)
}

func (r *awayRecap) back() {
	r.blurred = false
}

func (r *awayRecap) arm(now time.Time) tea.Cmd {
	r.gen++
	if !r.enabled || !r.blurred || r.turnEndedAt.IsZero() {
		return nil
	}
	gen := r.gen
	return tea.Tick(recapWait(r.turnEndedAt, r.blurredAt, now), func(time.Time) tea.Msg { return recapDueMsg{gen: gen} })
}

func recapWait(turnEndedAt, blurredAt, now time.Time) time.Duration {
	return max(turnEndedAt.Add(recapAfterTurn).Sub(now), blurredAt.Add(recapAfterBlur).Sub(now))
}

// setEnabled off stops a recap being written and any timer armed for one, as the terminal stops reporting focus.
func (r *awayRecap) setEnabled(on bool) {
	if !on {
		r.back()
		if r.stop != nil {
			r.stop()
			r.stop = nil
		}
	}
	r.enabled = on
}

// start opens the request for a timer still standing; the daemon declines it while an earlier one is still being written.
func (r *awayRecap) start(parent context.Context, msg recapDueMsg) (context.Context, bool) {
	if msg.gen != r.gen || !r.blurred {
		return nil, false
	}
	if r.stop == nil {
		r.requests, r.stop = context.WithCancel(parent)
	}
	return r.requests, true
}

func (r *awayRecap) item(text string) *recapItem {
	if r.drawn < recapHinted {
		text += recapHint
	}
	r.drawn++
	return &recapItem{text: text}
}

// recapAfter counts the recap's wait from a main turn that ended with its line; a stopped turn has none, and neither does a blocked one.
func (m *FSModel) recapAfter(session string, te *serverapi.TurnEnd) tea.Cmd {
	if session != rootSessionID || te == nil {
		return nil
	}
	return m.recap.turnEnded(time.Now())
}

// startRecap checks what only this window knows, a turn under way or a draft typed, when the recap would start.
func (m FSModel) startRecap(msg recapDueMsg) (tea.Model, tea.Cmd) {
	root := m.session(rootSessionID)
	// A session's stowed draft is stale while it's viewed: the input holds the live one.
	if root.phase() != phaseIdle || m.composer.value() != "" || !m.isActive(rootSessionID) && root.draft != "" {
		return m, nil
	}
	ctx, ok := m.recap.start(m.ctx, msg)
	if !ok {
		return m, nil
	}
	agent := root.agent
	return m, func() tea.Msg {
		agent.RequestRecap(ctx)
		return nil
	}
}
