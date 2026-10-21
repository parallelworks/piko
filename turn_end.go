package code

import (
	"maps"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// turnTiming measures the main conversation's turns for the line each one ends with.
type turnTiming struct {
	// pausedSince is set while one of the main conversation's own approvals waits; paused sums this turn's waits before it.
	pausedSince time.Time
	paused      time.Duration
	// waitingSince is when the first turn that left background agents pending began.
	waitingSince time.Time
	// lastPending is how many agents the previous line waited on.
	lastPending int
}

// begin starts a turn's clock; with no agent pending, an earlier wait ended without a turn, as when the user stopped the last agent.
func (t *turnTiming) begin(now time.Time, pending int, wake bool) {
	t.paused = 0
	if !t.pausedSince.IsZero() {
		t.pausedSince = now
	}
	if pending == 0 {
		t.waitingSince = time.Time{}
	}
	// Only a wake that delivered a background result leaves out a line repeating the wait; a prompted turn ends on its own.
	if pending == 0 || !wake {
		t.lastPending = 0
	}
}

func (t *turnTiming) approvalsWaiting(waiting bool, now time.Time) {
	switch {
	case waiting && t.pausedSince.IsZero():
		t.pausedSince = now
	case !waiting && !t.pausedSince.IsZero():
		t.paused += now.Sub(t.pausedSince)
		t.pausedSince = time.Time{}
	}
}

// end returns the line for a turn that began at started, or nil when it would repeat the wait the previous line showed.
func (t *turnTiming) end(started, now time.Time, pending int) *serverapi.TurnEnd {
	paused := t.paused
	if !t.pausedSince.IsZero() {
		paused += now.Sub(t.pausedSince)
	}
	if pending > 0 {
		if pending == t.lastPending {
			return nil
		}
		t.lastPending = pending
		if t.waitingSince.IsZero() {
			t.waitingSince = started
		}
		return &serverapi.TurnEnd{DurationMs: max(now.Sub(started)-paused, 0).Milliseconds(), EndedAt: now, PendingAgents: pending}
	}
	t.lastPending = 0
	if !t.waitingSince.IsZero() {
		started, paused = t.waitingSince, 0
		t.waitingSince = time.Time{}
	}
	return &serverapi.TurnEnd{DurationMs: max(now.Sub(started)-paused, 0).Milliseconds(), EndedAt: now}
}

const turnEndProperty = "pw_turn_end"

// withTurnEnd puts the turn's line on the event that ends it, recorded before the turn lets go, so nothing written after the turn can take it.
func (a *Agent) withTurnEnd(end AgentStreamEvent) AgentStreamEvent {
	if a.onTurnEnd != nil {
		end.TurnEnd = a.onTurnEnd(end)
	}
	return end
}

// recordTurnEnd keeps a turn's line with its last message for a resume or reseed; a turn that kept no message, such as a refused prompt, has nowhere to.
func (a *Agent) recordTurnEnd(te serverapi.TurnEnd) bool {
	if a.promptDropped {
		return false
	}
	a.messagesMu.Lock()
	last := len(a.messages) - 1
	if last < 0 || a.messages[last].Role == "system" || messageTurnEnd(a.messages[last]) != nil {
		a.messagesMu.Unlock()
		return false
	}
	markTurnEnd(&a.messages[last], te)
	a.messagesMu.Unlock()
	if a.sessionId != "" {
		_ = appendTurnEnd(a.sessionId, te)
	}
	return true
}

func markTurnEnd(m *parallelworks.ChatMessage, te serverapi.TurnEnd) {
	properties := maps.Clone(m.AdditionalProperties)
	if properties == nil {
		properties = map[string]any{}
	}
	properties[turnEndProperty] = te
	m.AdditionalProperties = properties
}

func messageTurnEnd(m parallelworks.ChatMessage) *serverapi.TurnEnd {
	te, ok := m.AdditionalProperties[turnEndProperty].(serverapi.TurnEnd)
	if !ok {
		return nil
	}
	return &te
}
