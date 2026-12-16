package piko

import (
	"context"
	"encoding/json"
	"maps"
	"sync"
	"time"

	"github.com/parallelworks/piko/permissions"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/textutil"
)

type toolCallKey struct{}

const decisionActionRunes = 1000

// withToolCall marks ctx as running one tool call, so whoever approves it is recorded against that call.
func withToolCall(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, toolCallKey{}, id)
}

func toolCallID(ctx context.Context) string {
	id, _ := ctx.Value(toolCallKey{}).(string)
	return id
}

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
	if dec.CallId = toolCallID(ctx); dec.CallId == "" {
		return
	}
	dec.At = time.Now()
	// The tool call keeps the whole input; a prompt's preview of a write or a heredoc needn't be stored twice.
	dec.Action = textutil.Clip(dec.Action, decisionActionRunes)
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

// personDecision is a person's answer to a confirmation prompt; rulesSaved is whether the rules it carried were.
func personDecision(command string, r ConfirmResult, rulesSaved bool) serverapi.ToolDecision {
	dec := serverapi.ToolDecision{By: serverapi.DecisionByUser, Username: r.AnsweredBy, Status: serverapi.DecisionDenied, Action: command}
	if r.Allowed {
		dec.Status = serverapi.DecisionApproved
		switch {
		case r.AllowDir:
			dec.Note = "directory whitelisted for session"
		case r.AllowSite:
			dec.Note = "all actions on the site allowed for session"
		case rulesSaved:
			dec.Note = "rules saved for this repository"
		}
	}
	return dec
}

// stoppedDecision is a person's prompt a stop took down before anyone answered it, which settled nothing.
func stoppedDecision(command string) serverapi.ToolDecision {
	return serverapi.ToolDecision{By: serverapi.DecisionByUser, Status: serverapi.DecisionAborted, Action: command}
}

// reviewAction is what the reviewer judged, as a person's prompt would name it.
func reviewAction(tool string, args json.RawMessage) string {
	var target struct {
		Command      string `json:"command"`
		FilePath     string `json:"file_path"`
		Path         string `json:"path"`
		NotebookPath string `json:"notebook_path"`
	}
	_ = json.Unmarshal(args, &target)
	if permissions.CapabilityFor(tool) == permissions.CapBash || tool == "Monitor" {
		return target.Command
	}
	if tool == "NotebookEdit" {
		if target.NotebookPath == "" {
			return tool
		}
		return tool + " " + target.NotebookPath
	}
	for _, path := range []string{target.FilePath, target.NotebookPath, target.Path} {
		if path != "" {
			return tool + " " + path
		}
	}
	return tool
}
