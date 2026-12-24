package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	parallelworks "github.com/parallelworks/sdk/go/v8"

	"github.com/parallelworks/piko/internal/chatcontent"
)

// TodoWriteTool holds no state: every call replaces the whole list, and the TUI
// owns the display.
type TodoWriteTool struct{}

type todoWriteArgs struct {
	Todos []todoInput `json:"todos"`
}

// ActiveForm is camelCase, not snake_case: it is the wire contract models are trained against.
type todoInput struct {
	Content    string `json:"content"`
	Status     string `json:"status"`
	ActiveForm string `json:"activeForm"`
}

func (t *TodoWriteTool) Name() string { return "TodoWrite" }

func (t *TodoWriteTool) Description() string {
	return `Create and update the task list for the current session. The list is shown to the user as your working plan.

- Send the full list every call; it replaces the previous one. Drop items that are no longer relevant.
- Each todo needs content (imperative, e.g. "Run tests"), status, and activeForm (present continuous, e.g. "Running tests"). The activeForm is what the user sees while the task runs.
- Keep exactly one task in_progress at a time, and mark it completed the moment it is done rather than batching completions.
- Only mark a task completed when it fully succeeded. If tests fail, work is partial, or you hit an unresolved error, leave it in_progress and add a task for the blocker.
- Use this proactively for any work spanning three or more steps, or when the user lists multiple requirements. Skip it for a single straightforward task.`
}

func (t *TodoWriteTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"todos": map[string]any{
				"type":        "array",
				"description": "The complete todo list, replacing the previous one",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"content": map[string]any{
							"type":        "string",
							"description": "Imperative description of the task",
						},
						"status": map[string]any{
							"type":        "string",
							"description": "Status: pending, in_progress, or completed",
							"enum":        []string{"pending", "in_progress", "completed"},
						},
						"activeForm": map[string]any{
							"type":        "string",
							"description": "Present continuous form, shown while the task is in progress",
						},
					},
					"required": []string{"content", "status", "activeForm"},
				},
			},
		},
		"required": []string{"todos"},
	}
}

const todoWriteAck = "Todo list saved. Keep using it to track your progress, and go on with the current tasks if there are any."

func (t *TodoWriteTool) Execute(_ context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[todoWriteArgs](rawArgs)
	if err != nil {
		return "", err
	}

	inProgress := 0
	for _, todo := range args.Todos {
		switch todo.Status {
		case "pending", "completed":
		case "in_progress":
			inProgress++
		default:
			return "", fmt.Errorf("todo %q has invalid status %q: use pending, in_progress, or completed", todo.Content, todo.Status)
		}
		if todo.Content == "" || todo.ActiveForm == "" {
			return "", errors.New("every todo needs both content (imperative) and activeForm (present continuous)")
		}
	}
	if inProgress > 1 {
		return "", fmt.Errorf("%d todos are in_progress: keep exactly one in_progress at a time", inProgress)
	}

	return todoWriteAck, nil
}

// Counted in reply texts and tool calls, each call in a batch apart, both since the last TodoWrite and since the last reminder.
const todoReminderInterval = 10

const todoReminderProperty = "todo_reminder"

const todoReminderNudge = "TodoWrite has not been called for a while. If the work you are doing would be easier to follow with a tracked list, use TodoWrite to keep track of it, and if the list has gone stale and no longer fits what you are doing, consider tidying it up. Use it only when it fits the work at hand. This is only a nudge; ignore it if it doesn't apply.\n"

// todoReminder is the nudge due before the next request, or "" when none is. pending are messages that come after the conversation's but it doesn't hold yet.
func (a *Agent) todoReminder(pending ...parallelworks.ChatMessage) string {
	if a.ToolsEffectivelyDisabled() || a.currentTools().tool("TodoWrite") == nil {
		return ""
	}
	return todoReminderFor(append(a.snapshotMessages(), pending...))
}

func todoReminderFor(messages []parallelworks.ChatMessage) string {
	sinceWrite, sinceReminder := 0, 0
	var todos []todoInput
	wrote, reminded := false, false
	for i := len(messages) - 1; i >= 0 && (!wrote || !reminded); i-- {
		m := messages[i]
		switch {
		case m.Role == "assistant":
			blocks := len(m.ToolCalls)
			if chatcontent.Text(m.Content) != "" {
				blocks++
			}
			if !wrote {
				var after int
				todos, after, wrote = lastTodoWrite(m)
				if wrote {
					sinceWrite += after
				} else {
					sinceWrite += blocks
				}
			}
			if !reminded {
				sinceReminder += blocks
			}
		case m.AdditionalProperties[todoReminderProperty] == true:
			reminded = true
		}
	}
	if sinceWrite < todoReminderInterval || sinceReminder < todoReminderInterval {
		return ""
	}
	// A finished list is cleared from the panel, so the model hears of none.
	if !slices.ContainsFunc(todos, func(todo todoInput) bool { return todo.Status != "completed" }) {
		return todoReminderNudge
	}
	items := make([]string, len(todos))
	for i, todo := range todos {
		items[i] = fmt.Sprintf("%d. [%s] %s", i+1, todo.Status, todo.Content)
	}
	return todoReminderNudge + "\nYour todo list currently reads:\n[" + strings.Join(items, "\n") + "]"
}

func lastTodoWrite(m parallelworks.ChatMessage) (todos []todoInput, callsAfter int, found bool) {
	for i, call := range slices.Backward(m.ToolCalls) {
		if call.Function.Name != "TodoWrite" {
			continue
		}
		var args todoWriteArgs
		_ = json.Unmarshal([]byte(call.Function.Arguments), &args)
		return args.Todos, len(m.ToolCalls) - 1 - i, true
	}
	return nil, 0, false
}

func todoReminderMessage(reminder string) parallelworks.ChatMessage {
	m := parallelworks.ChatMessage{Role: "user", Content: systemReminder(reminder)}
	setMessageProperty(&m, todoReminderProperty, true)
	return m
}

const todoOpenAtStopProperty = "todo_open_at_stop"

const todoOpenAtStopNudge = "You are ending your turn, but your todo list still shows unfinished items:\n%s\nIf any of them are done, call TodoWrite now to mark them completed. Leave an item unfinished only if it truly is. Do not repeat or summarize your previous reply: after updating the list, end your turn with no further text."

// nudgeOpenTodos asks the model, once per plan, to settle the items its final reply left open; true means the turn continues.
func (a *Agent) nudgeOpenTodos() bool {
	// A subagent's final reply is its result, which an empty follow-up would replace.
	if a.parentRoot != nil || a.ToolsEffectivelyDisabled() || a.currentTools().tool("TodoWrite") == nil {
		return false
	}
	reminder := todoOpenAtStopFor(a.snapshotMessages())
	if reminder == "" {
		return false
	}
	m := parallelworks.ChatMessage{Role: "user", Content: systemReminder(reminder)}
	setMessageProperty(&m, todoOpenAtStopProperty, true)
	a.appendMessage(m)
	return true
}

func todoOpenAtStopFor(messages []parallelworks.ChatMessage) string {
	for i, m := range slices.Backward(messages) {
		if m.AdditionalProperties[todoOpenAtStopProperty] == true {
			return ""
		}
		if m.Role != "assistant" {
			continue
		}
		todos, _, wrote := lastTodoWrite(m)
		if !wrote {
			continue
		}
		// The list written in answer to a nudge is the model's final word on it.
		if answersOpenTodoNudge(messages[:i]) {
			return ""
		}
		var open []string
		for _, todo := range todos {
			if todo.Status != "completed" {
				open = append(open, fmt.Sprintf("- [%s] %s", todo.Status, todo.Content))
			}
		}
		if len(open) == 0 {
			return ""
		}
		return fmt.Sprintf(todoOpenAtStopNudge, strings.Join(open, "\n"))
	}
	return ""
}

func answersOpenTodoNudge(messages []parallelworks.ChatMessage) bool {
	for _, m := range slices.Backward(messages) {
		if m.AdditionalProperties[todoOpenAtStopProperty] == true {
			return true
		}
		if isUserPrompt(m) {
			return false
		}
	}
	return false
}
