package piko

import (
	"context"
	"encoding/json"
	"errors"
)

// goalHost is the session goal /goal also drives, so both act on the same goal.
type goalHost interface {
	CreateGoal(condition string) error
	PauseGoalForModel() (string, error)
	goalStatusForModel() string
}

const (
	getGoalToolName    = "get_goal"
	createGoalToolName = "create_goal"
	updateGoalToolName = "update_goal"
)

type GetGoalTool struct{ host goalHost }

func (t *GetGoalTool) Name() string { return getGoalToolName }

func (t *GetGoalTool) Description() string {
	return "Read this session's goal: its condition and status, the time and tokens it has used, how many turns were checked, and the reason the latest check gave."
}

func (t *GetGoalTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func (t *GetGoalTool) Execute(context.Context, json.RawMessage) (string, error) {
	return t.host.goalStatusForModel(), nil
}

type CreateGoalTool struct{ host goalHost }

type createGoalArgs struct {
	Condition string `json:"condition"`
}

func (t *CreateGoalTool) Name() string { return createGoalToolName }

func (t *CreateGoalTool) Description() string {
	return `Set a goal for this session, but only if the user or the system/developer instructions explicitly ask you to; never set one just because a task came in.
While a goal stands the session carries on by itself: each time one of your turns ends, a separate check reads the conversation, decides whether the condition holds, and starts another turn if it doesn't. That check can't run commands or open files, so word the condition as something the output you show will prove.
Put any limit on turns or time the user gave into the condition, e.g. "go test ./... passes, or stop after 20 turns".
Returns an error while a goal is still unfinished; replacing, editing or clearing a goal is left to the user, through /goal.`
}

func (t *CreateGoalTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"condition": map[string]any{
				"type":        "string",
				"description": "Required. What must be true for the goal to be done, which you then work toward. It becomes the active goal if the session has none, or takes the place of one already achieved or cleared.",
			},
		},
		"required": []string{"condition"},
	}
}

func (t *CreateGoalTool) Execute(_ context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[createGoalArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if err := t.host.CreateGoal(args.Condition); err != nil {
		return "", err
	}
	return "Goal set. Begin on it now, and show the evidence for every part of the condition. A check reads the condition when this turn ends, and new turns start until it holds.", nil
}

type UpdateGoalTool struct{ host goalHost }

type updateGoalArgs struct {
	Status string `json:"status"`
}

func (t *UpdateGoalTool) Name() string { return updateGoalToolName }

func (t *UpdateGoalTool) Description() string {
	return `Change the session's current goal.
Pass status "paused" only if the user explicitly tells you to pause or stop the goal; don't decide to pause it yourself, and if you can't tell what the user wants, ask. Resuming is up to the user, with /goal resume. Once it is paused, report the status this returns and do no more work toward the goal.
This tool can't finish, resume, edit or clear a goal: whether the goal is achieved is the per-turn check's call, and everything else belongs to the user, through /goal.`
}

func (t *UpdateGoalTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"status": map[string]any{
				"type":        "string",
				"enum":        []string{"paused"},
				"description": `Required. Use "paused" only when the user has explicitly asked for it.`,
			},
		},
		"required": []string{"status"},
	}
}

func (t *UpdateGoalTool) Execute(_ context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[updateGoalArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.Status != "paused" {
		return "", errors.New(`update_goal only pauses a goal, and only if the user explicitly said to; the check that runs after each turn decides when the goal is achieved, and the user resumes, edits or clears it with /goal`)
	}
	return t.host.PauseGoalForModel()
}
