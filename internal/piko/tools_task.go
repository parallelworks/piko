package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
)

// TaskTool delegates an independent sub-task to a subagent that runs its own
// agent loop in isolation and returns a summary. Multiple Task calls issued in
// one turn run concurrently.
type TaskTool struct {
	spawn  SpawnSubagentFunc
	agents *agentCatalog
	// types and pending are the list when the registry was built, so the description holds for the turn.
	types   map[string]agentdef.Def
	pending []string
	// nestable reports whether children spawned by this agent receive the Task
	// tool themselves (subagentDepth allows another level below them).
	nestable bool
}

type taskArgs struct {
	Description  string `json:"description"`
	Prompt       string `json:"prompt"`
	SubagentType string `json:"subagent_type"`
	Model        string `json:"model"`
	// Background defaults to true (absent = detach); explicit false blocks for
	// an inline result.
	Background *bool  `json:"background"`
	TaskID     string `json:"task_id"`
}

var subagentSeq atomic.Int64

// The task-id scheme lives in these three helpers only; mint, parse, and sort
// must agree or a resumed session can reissue a live child's id.
func mintSubagentId() string { return fmt.Sprintf("task-%d", subagentSeq.Add(1)) }

func parseSubagentSeq(id string) (int64, bool) {
	n, ok := strings.CutPrefix(id, "task-")
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseInt(n, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func compareTaskIds(x, y string) int {
	if len(x) != len(y) {
		return len(x) - len(y)
	}
	return strings.Compare(x, y)
}

// bumpSubagentSeq raises the id counter to at least the revived task's number,
// so a session resumed in a fresh process never reissues a persisted child's id
// to a new spawn.
func bumpSubagentSeq(taskId string) {
	v, ok := parseSubagentSeq(taskId)
	if !ok {
		return
	}
	for {
		cur := subagentSeq.Load()
		if v <= cur || subagentSeq.CompareAndSwap(cur, v) {
			return
		}
	}
}

// taskToolLabel renders a Task call for a one-line non-interactive display:
// "<type>(description)", falling back to the clipped prompt, so a spawn isn't
// shown as a bare "Task".
func taskToolLabel(argsJSON string) string {
	var a taskArgs
	_ = json.Unmarshal([]byte(argsJSON), &a)
	return taskLabel(a.SubagentType, a.Description, a.Prompt)
}

// taskLabel is taskToolLabel from a Task call's fields.
func taskLabel(agentType, description, prompt string) string {
	name := "Task"
	// The built-in "default" type is the same agent an untyped spawn runs, so
	// it keeps the plain Task title instead of reading as an agent name.
	if agentType != "" && agentType != "default" {
		name = agentType
	}
	label := description
	if label == "" {
		label = textutil.Clip(prompt, 40)
	}
	if label == "" {
		return name
	}
	return name + "(" + label + ")"
}

func (t *TaskTool) Name() string { return "Task" }

func (t *TaskTool) Description() string {
	tree := "The subagent shares your working tree (no filesystem isolation) and your MCP tools, but sees none of this conversation, so the prompt must be self-contained."
	if t.anyIsolated() {
		tree = "The subagent shares your working tree and your MCP tools — except types marked isolated below, whose changes land in a separate git worktree, not your tree — but sees none of this conversation, so the prompt must be self-contained."
	}
	nest := "it cannot ask the user questions or spawn nested subagents"
	if t.nestable {
		nest = "it cannot ask the user questions, though it can delegate further with its own Task tool"
	}
	desc := "Delegate an independent sub-task to a subagent that runs its own agent loop. By default it runs in the background: the call returns immediately and the result reaches you as a completion notice in a later turn — when you have nothing left to do, end your turn and the completion will continue the conversation; never wait or poll. Pass background:false to block for an inline result when a later step in the SAME turn depends on it. Issue several Task calls in one response to run them in parallel. " + tree + " Permission-gated commands it runs prompt the user for approval (and fail in non-interactive runs); " + nest + ". A running subagent may surface interim findings to you as [Message from subagent …] notices; reply with direction by calling Task with its task_id. Use it for independent sub-tasks, not for trivial single-step work or steps that depend on an earlier step's output."
	lines := []string{"- fork: a copy of THIS conversation — it starts with the full history above, for side-work that needs everything discussed so far. Forks cannot fork again."}
	for _, name := range slices.Sorted(maps.Keys(t.types)) {
		d := t.types[name]
		line := "- " + name
		if d.Description != "" {
			line += ": " + d.Description
		}
		if d.Isolation == "worktree" {
			line += " (isolated: runs in its own git worktree)"
		}
		if len(d.Skills) > 0 {
			line += " (preloaded skills: " + strings.Join(d.Skills, ", ") + ")"
		}
		if names := agentdef.MCPServerNames(d); len(names) > 0 {
			line += " (mcp servers: " + strings.Join(names, ", ") + ")"
		}
		line += " (" + agentScopeSummary(d) + ")"
		lines = append(lines, line)
	}
	for _, name := range t.pending {
		lines = append(lines, "- "+promptLine(name)+": added or changed in this repository since this session started; it needs approval before it runs")
	}
	desc += "\nAvailable subagent_type values:\n" + strings.Join(lines, "\n")
	return desc
}

// agentScopeSummary renders a type's tool and permission scope, so a caller
// can rule out types that cannot answer the question before delegating to one.
func agentScopeSummary(d agentdef.Def) string {
	scope := "Tools: *"
	switch {
	case len(d.Tools) > 0 && len(d.Disallowed) > 0:
		scope = "Tools: " + strings.Join(d.Tools, ", ") + ", minus " + strings.Join(d.Disallowed, ", ")
	case len(d.Tools) > 0:
		scope = "Tools: " + strings.Join(d.Tools, ", ") + " only"
	case len(d.Disallowed) > 0:
		scope = "Tools: all except " + strings.Join(d.Disallowed, ", ")
	}
	if d.PermissionMode != "" {
		scope += "; permission mode: " + d.PermissionMode
	}
	return scope
}

func (t *TaskTool) anyIsolated() bool {
	for _, d := range t.types {
		if d.Isolation == "worktree" {
			return true
		}
	}
	return false
}

func (t *TaskTool) Parameters() map[string]any {
	props := map[string]any{
		"description": map[string]any{
			"type":        "string",
			"description": "A short label (3-5 words) describing the sub-task.",
		},
		"prompt": map[string]any{
			"type":        "string",
			"description": "The full instructions for the subagent to carry out on its own.",
		},
		"background": map[string]any{
			"type":        "boolean",
			"description": "Defaults to true: the call detaches and the result is delivered to you in a later turn. Pass false to block until the result returns inline — use it when the current turn needs the result to continue. One-shot runs and nested subagents always block regardless.",
		},
		"task_id": map[string]any{
			"type":        "string",
			"description": "Resume an existing subagent by id (from a previous Task result) with follow-up work in its retained context, instead of spawning a new one. Follow-ups detach by default like spawns; if the subagent is still mid-task, your prompt is delivered immediately as course correction instead. subagent_type is ignored when task_id is set.",
		},
		"model": map[string]any{
			"type":        "string",
			"description": "Optional model id for this subagent (e.g. cheaper/faster for mechanical work). Wins over the agent type's model and the session model, and sticks across task_id resumes. Omit to inherit.",
		},
	}
	props["subagent_type"] = map[string]any{
		"type":        "string",
		"description": "Optional agent type from the tool description's list, or \"fork\" to continue a copy of this conversation with its full history. Omit for a general-purpose subagent with a fresh context.",
	}
	return map[string]any{
		"type":       "object",
		"properties": props,
		"required":   []string{"description", "prompt"},
	}
}

// canMoveToBackground: a foreground task moves where its spawner can; runSubagent decides.
func (t *TaskTool) canMoveToBackground() bool { return t.spawn != nil }

func (t *TaskTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[taskArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.Prompt == "" {
		return "", errors.New("prompt is required")
	}
	if args.Description == "" {
		args.Description = textutil.Clip(args.Prompt, 40)
	}
	if t.spawn == nil {
		return "Error: subagents not available in this mode", nil
	}
	background := args.Background == nil || *args.Background
	if args.TaskID != "" {
		out, _, err := t.spawn(ctx, SubagentRequest{ID: args.TaskID, Description: args.Description, Prompt: args.Prompt, Model: args.Model, Background: background, Resume: true})
		return out, err
	}
	if args.SubagentType != "" && args.SubagentType != "fork" {
		if e, ok := t.agents.lookup(args.SubagentType); ok {
			background = background || e.def.Background
		}
	}
	id := mintSubagentId()
	out, backgrounded, err := t.spawn(ctx, SubagentRequest{ID: id, Description: args.Description, Prompt: args.Prompt, Type: args.SubagentType, Model: args.Model, Background: background})
	if err != nil || backgrounded {
		return out, err
	}
	return out + subagentFollowUpNote(id), nil
}

func subagentFollowUpNote(id string) string {
	return fmt.Sprintf("\n\n(subagent_id: %s — pass it as task_id for follow-up work in the same context)", id)
}

type TaskStopTool struct {
	stop func(id string) string
}

type taskStopArgs struct {
	TaskID string `json:"task_id"`
}

func (t *TaskStopTool) Name() string { return "TaskStop" }

func (t *TaskStopTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "TaskStop", Arg: "task_id"}
}

func (t *TaskStopTool) Description() string {
	return "Stop a background subagent started with Task while it is still running. A stopped subagent delivers no result. To stop several, issue one TaskStop call per task_id in the same response."
}

func (t *TaskStopTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task_id": map[string]any{
				"type":        "string",
				"description": "The id of the running subagent to stop (e.g. task-1), from the Task call that started it",
			},
		},
		"required": []string{"task_id"},
	}
}

func (t *TaskStopTool) Execute(_ context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[taskStopArgs](rawArgs)
	if err != nil {
		return "", err
	}
	return t.stop(args.TaskID), nil
}
