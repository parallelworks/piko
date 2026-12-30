// Package approval settles calls that need approval: it holds what asks a person, or the auto reviewer in their place, and the decision to record.
package approval

import (
	"context"

	"github.com/parallelworks/piko/internal/textutil"
)

// ConfirmFunc asks a person to approve a call to tool; command is what the prompt shows.
type ConfirmFunc func(ctx context.Context, tool, command, reason string) Answer

// Answer is how a permission prompt ended: with the user's decision, or with none.
type Answer struct {
	Allowed     bool
	AllowDir    bool // true = whitelist this directory for the session
	AllowRules  []string
	DenyMessage string
	// AnsweredBy is the remote user who answered; empty when the session's owner did.
	AnsweredBy string
	// Unattended is a denial nobody made: the session has no one to answer prompts.
	Unattended bool
	// Withdrawn is the daemon's own answer to a prompt it took down unanswered, which no person decided.
	Withdrawn bool
	// Stopped is why a turn no person stopped took the prompt down.
	Stopped string
}

// Rejection is a gated call that was declined, by the user, the auto reviewer, or automatically when nobody could answer; the tool registry words it for the model.
type Rejection struct {
	Feedback string
	// Review is the auto reviewer's verdict; nil unless the reviewer declined the call.
	Review     *Verdict
	Unattended bool
	What       string // what required approval, for an unattended denial
	Stopped    string
}

func (r *Rejection) Error() string { return "tool use rejected" }

// Refusal is the rejection a confirm answer makes, or nil when it allowed the call. Check it for nil before returning it as an error: a nil *Rejection in an error isn't nil.
func Refusal(r Answer, command, reason string) *Rejection {
	if r.Allowed {
		return nil
	}
	// The call already holds its whole input; a write or a heredoc needn't reach the model twice.
	return &Rejection{Feedback: r.DenyMessage, Unattended: r.Unattended, Stopped: r.Stopped, What: textutil.Clip(command, MaxActionRunes) + " (" + reason + ")"}
}
