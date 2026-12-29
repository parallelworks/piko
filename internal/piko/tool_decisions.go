package piko

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
)

// toolDecisions is who answered each approval in this session, by tool call.
type toolDecisions struct {
	mu     sync.Mutex
	byCall map[string]serverapi.ToolDecision
}

func (d *toolDecisions) set(dec serverapi.ToolDecision) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.byCall == nil {
		d.byCall = map[string]serverapi.ToolDecision{}
	}
	d.byCall[dec.CallId] = dec
}

func (d *toolDecisions) snapshot() map[string]serverapi.ToolDecision {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.byCall)
}

func (d *toolDecisions) replace(byCall map[string]serverapi.ToolDecision) {
	d.mu.Lock()
	d.byCall = byCall
	d.mu.Unlock()
}

// recordDecision keeps who answered a tool call's approval in the agent's session file, a subagent's in its own, and
// tells every window; a review starting is only told.
func (a *Agent) recordDecision(ctx context.Context, dec serverapi.ToolDecision) {
	if dec.CallId = approval.ToolCallID(ctx); dec.CallId == "" {
		return
	}
	dec.At = time.Now()
	// The tool call keeps the whole input; a prompt's preview of a write or a heredoc needn't be stored twice.
	dec.Action = textutil.Clip(dec.Action, approval.MaxActionRunes)
	if dec.By == serverapi.DecisionByUser && dec.Username == "" {
		dec.Username = a.Username()
	}
	if dec.Status != serverapi.DecisionReviewing && dec.Status != serverapi.DecisionAborted {
		a.decisions.set(dec)
		if a.sessionId != "" {
			a.ensureSessionHeader()
			_ = AppendDecision(a.sessionId, dec)
		}
	}
	if send := a.decisionSink.Load(); send != nil {
		(*send)(dec)
		return
	}
	// A delegated task's turn has no stream of its own; the main session carries its events, as it does the task's progress.
	if a.parentRoot != nil {
		a.parentRoot.emitSubagent(AgentStreamEvent{Type: "subagent_decision", ID: a.taskId, Decision: &dec})
	}
}

// restoreDecisions adopts what a loaded session file recorded.
func (a *Agent) restoreDecisions(session *Session) {
	a.decisions.replace(maps.Clone(session.decisions))
}
