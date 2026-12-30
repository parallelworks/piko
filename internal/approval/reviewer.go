package approval

import (
	"context"
	"encoding/json"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
)

// Request is a call the reviewer settles in place of a person.
type Request struct {
	Tool   string
	Args   json.RawMessage
	Reason string
}

// Verdict is the reviewer's answer; a denial carries what the model and the user see.
type Verdict struct {
	Allowed bool
	Text    string
	Warning string
	// Stop ends the turn after the denial.
	Stop bool
	// Decision is what the review settled on, for the record; empty when nothing was settled.
	Decision serverapi.ToolDecision
}

// ReviewFunc judges a request, as the session's auto reviewer does.
type ReviewFunc func(ctx context.Context, req Request) Verdict

// Reviewer answers confirmations in auto mode.
type Reviewer struct {
	Engine *permissions.Engine
	Review ReviewFunc
	Record func(context.Context, serverapi.ToolDecision)
}

// Applies reports whether the reviewer, not a person, answers a confirmation.
func (a *Reviewer) Applies() bool {
	return a != nil && a.Review != nil && a.Engine != nil && a.Engine.AutoReview()
}

// Settle asks the reviewer; nil approves the call and a *Rejection denies it.
func (a *Reviewer) Settle(ctx context.Context, tool string, args json.RawMessage, reason string) error {
	action := ReviewAction(tool, args)
	a.note(ctx, serverapi.ToolDecision{Status: serverapi.DecisionReviewing}, action)
	v := a.Review(ctx, Request{Tool: tool, Args: args, Reason: reason})
	if v.Decision.Status != "" {
		a.note(ctx, v.Decision, action)
	}
	if v.Allowed {
		return nil
	}
	return &Rejection{Review: &v}
}

func (a *Reviewer) note(ctx context.Context, dec serverapi.ToolDecision, action string) {
	if a.Record != nil {
		dec.By, dec.Action = serverapi.DecisionByAutoReviewer, action
		a.Record(ctx, dec)
	}
}
