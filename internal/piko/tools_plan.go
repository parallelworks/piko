package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/turnstop"
)

// PlanDecision answers a plan review: Mode is where approval leaves plan mode for, Clear restarts from the plan alone, and Plan may carry ctrl+g's edit.
type PlanDecision struct {
	Approved bool
	Mode     string
	Clear    bool
	Feedback string
	Plan     string
}

// PlanApprovalFunc presents a finished plan and returns what the user chose.
// It honors ctx so a cancelled turn unblocks a pending prompt.
type PlanApprovalFunc = func(ctx context.Context, plan, path string) (PlanDecision, error)

// ExitPlanModeTool presents the finished plan for approval and, when the user
// approves, leaves plan mode into the mode they picked.
type ExitPlanModeTool struct {
	engine   *permissions.Engine
	approve  PlanApprovalFunc
	savePlan func(plan string) (string, error)
}

type exitPlanModeArgs struct {
	Plan string `json:"plan"`
}

func (t *ExitPlanModeTool) Name() string { return "ExitPlanMode" }

func (t *ExitPlanModeTool) Description() string {
	return "Present a finished implementation plan to the user and ask whether to build it. Call this only in plan mode, once the plan is complete and grounded in the repository. The user decides whether to start implementing, so do not implement anything until this returns their approval; if they reject the plan, revise it and call again."
}

func (t *ExitPlanModeTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"plan": map[string]any{
				"type":        "string",
				"description": "The complete plan, as markdown. This is what the user reviews and what gets saved to the plan file.",
			},
		},
		"required": []string{"plan"},
	}
}

func (t *ExitPlanModeTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[exitPlanModeArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.Plan == "" {
		return "", errors.New("plan is required")
	}
	if t.engine != nil && t.engine.Mode() != permissions.ModePlan {
		return "Error: not in plan mode, so there is nothing to exit. Implement the work directly.", nil
	}
	if t.approve == nil {
		return "Error: leaving plan mode needs the user's approval, which this session cannot ask for. Deliver the plan in your reply instead.", nil
	}

	path, err := t.savePlan(args.Plan)
	if err != nil {
		return fmt.Sprintf("Error saving the plan file: %s", err.Error()), nil
	}

	decision, err := t.approve(ctx, args.Plan, path)
	if err != nil {
		if ctx.Err() != nil {
			text := "The user interrupted before deciding on the plan. It is saved at " + path + "."
			if reason, ok := turnstop.Because(ctx); ok {
				text = turnstop.Interrupted(reason) + " The plan is saved at " + path + "."
			}
			//nolint:nilerr // Interruption is represented in the tool result, not as a tool failure.
			return text, nil
		}
		//nolint:nilerr // Prompt failures are serialized into the tool result for the model.
		return fmt.Sprintf("Error presenting the plan: %s", err.Error()), nil
	}
	return planDecisionResult(decision, args.Plan, path), nil
}

func planDecisionResult(d PlanDecision, submitted, path string) string {
	edited := planEditNotice(d, submitted)
	switch {
	case !d.Approved && d.Feedback != "":
		return fmt.Sprintf("The user did not approve the plan. Their feedback:\n%s\n\nRevise the plan and call ExitPlanMode again once it addresses this.", d.Feedback) + edited
	case !d.Approved:
		return "The user did not approve the plan; you are still in plan mode. The plan is saved at " + path + ". Wait for their direction before changing it." + edited
	case d.Clear:
		// The fresh turn is seeded with the decision's plan, edits and all.
		return "The user approved the plan and is restarting the conversation from it. End your turn now without calling any more tools; the plan arrives as the next request."
	case d.Feedback != "":
		return fmt.Sprintf("The user approved the plan with one change, and the session is now in %s mode. Apply this before you start:\n%s\n\nThen implement the plan, and keep %s current as the work changes it.", d.Mode, d.Feedback, path) + edited
	default:
		return fmt.Sprintf("The user approved the plan and the session is now in %s mode. Start implementing it, and keep %s current as the work changes it.", d.Mode, path) + edited
	}
}

// planEditNotice hands back a plan the user rewrote by hand (ctrl+g). Without it
// the model works from the copy it submitted, so a revision silently drops the
// edit — and the next save writes that revision over it.
func planEditNotice(d PlanDecision, submitted string) string {
	if d.Plan == "" || strings.TrimSpace(d.Plan) == strings.TrimSpace(submitted) {
		return ""
	}
	return "\n\nThe user also edited the plan themselves. Theirs is the plan of record — work from this version, not the one you submitted:\n\n" + d.Plan
}
